package feishu

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	larkcallback "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	"github.com/larksuite/oapi-sdk-go/v3/ws"

	"github.com/idealisan/opencode-lark-go/internal/types"
)

type CardHandler func(map[string]any) map[string]any

type WSEvent struct {
	Type   string
	Body   map[string]any
	Header map[string]any
}

type wsClientConfig struct {
	PingInterval      int `json:"PingInterval"`
	ReconnectCount    int `json:"ReconnectCount"`
	ReconnectInterval int `json:"ReconnectInterval"`
	ReconnectNonce    int `json:"ReconnectNonce"`
}
type wsEndpointResp struct {
	Code int `json:"code"`
	Data struct {
		URL          string         `json:"URL"`
		ClientConfig wsClientConfig `json:"ClientConfig"`
	} `json:"data"`
}

// WSClient owns the raw WebSocket connection. The official Go SDK's ws client
// only dispatches `type=event` frames and silently drops `type=card` frames,
// so we handle the wire protocol ourselves (using its exported pbbp2.Frame)
// and route both event and card frames.
type WSClient struct {
	client      *Client
	events      chan WSEvent
	cardHandler CardHandler
	dispatcher  *dispatcher.EventDispatcher

	mu        sync.Mutex
	writeMu   sync.Mutex
	stopOnce  sync.Once
	serviceID int32
	fragments map[string]*fragment
	pingEvery time.Duration
	stop      chan struct{}
}

type fragment struct {
	sum   int
	parts [][]byte
	born  time.Time
}

func NewWSClient(c *Client) *WSClient {
	return &WSClient{
		client: c, events: make(chan WSEvent, 64),
		fragments: map[string]*fragment{}, pingEvery: 120 * time.Second,
		stop: make(chan struct{}),
	}
}

func (w *WSClient) Events() <-chan WSEvent       { return w.events }
func (w *WSClient) SetCardHandler(h CardHandler) { w.cardHandler = h }
func (w *WSClient) Close() {
	w.stopOnce.Do(func() { close(w.stop) })
}

// clampPingInterval converts a server-supplied ping interval (in seconds)
// into a safe time.Duration. A non-positive value falls back to the default;
// positive values are bounded to [5s, 300s] so time.NewTicker can never be
// handed a non-positive duration (which would panic).
func clampPingInterval(seconds int) time.Duration {
	const (
		defaultSec = 120
		minSec     = 5
		maxSec     = 300
	)
	if seconds <= 0 {
		seconds = defaultSec
	}
	if seconds < minSec {
		seconds = minSec
	} else if seconds > maxSec {
		seconds = maxSec
	}
	return time.Duration(seconds) * time.Second
}

// buildDispatcher wires the SDK dispatcher for message events, plus no-op
// handlers for subscribed-but-unused events (avoids "not found handler").
func (w *WSClient) buildDispatcher() {
	eh := dispatcher.NewEventDispatcher("", "")
	eh.OnP2MessageReactionCreatedV1(func(ctx context.Context, e *larkim.P2MessageReactionCreatedV1) error { return nil })
	eh.OnP2MessageReactionDeletedV1(func(ctx context.Context, e *larkim.P2MessageReactionDeletedV1) error { return nil })
	eh.OnP2MessageReceiveV1(func(ctx context.Context, event *larkim.P2MessageReceiveV1) error {
		if event == nil {
			return nil
		}
		body := map[string]any{}
		header := map[string]any{}
		if event.EventV2Base != nil && event.EventV2Base.Header != nil {
			h := event.EventV2Base.Header
			header["event_id"] = h.EventID
			header["event_type"] = h.EventType
			body["event_id"] = h.EventID
		}
		if event.Event != nil {
			if m := event.Event.Message; m != nil {
				mb := map[string]any{}
				setStr(mb, "message_id", m.MessageId)
				setStr(mb, "root_id", m.RootId)
				setStr(mb, "parent_id", m.ParentId)
				setStr(mb, "chat_id", m.ChatId)
				setStr(mb, "chat_type", m.ChatType)
				setStr(mb, "message_type", m.MessageType)
				setStr(mb, "content", m.Content)
				if len(m.Mentions) > 0 {
					mentions := make([]any, 0, len(m.Mentions))
					for _, mm := range m.Mentions {
						if mm == nil {
							continue
						}
						item := map[string]any{}
						setStr(item, "key", mm.Key)
						setStr(item, "name", mm.Name)
						if mm.Id != nil {
							id := map[string]any{}
							setStr(id, "open_id", mm.Id.OpenId)
							item["id"] = id
						}
						mentions = append(mentions, item)
					}
					mb["mentions"] = mentions
				}
				body["message"] = mb
			}
			if s := event.Event.Sender; s != nil {
				sb := map[string]any{}
				setStr(sb, "sender_type", s.SenderType)
				setStr(sb, "tenant_key", s.TenantKey)
				if s.SenderId != nil {
					id := map[string]any{}
					setStr(id, "open_id", s.SenderId.OpenId)
					setStr(id, "user_id", s.SenderId.UserId)
					sb["sender_id"] = id
				}
				body["sender"] = sb
			}
		}
		select {
		case w.events <- WSEvent{Type: "im.message.receive_v1", Body: body, Header: header}:
		case <-ctx.Done():
		}
		return nil
	})
	eh.OnP2CardActionTrigger(func(ctx context.Context, event *larkcallback.CardActionTriggerEvent) (*larkcallback.CardActionTriggerResponse, error) {
		response := &larkcallback.CardActionTriggerResponse{}
		if event == nil || event.Event == nil || w.cardHandler == nil {
			return response, nil
		}
		w.client.debug("received Feishu card action via event frame")
		raw, err := json.Marshal(event.Event)
		if err != nil {
			return response, err
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			return response, err
		}
		// Carry the event id so the bridge can dedup Feishu redeliveries.
		if event.EventV2Base != nil && event.EventV2Base.Header != nil {
			body["event_id"] = event.EventV2Base.Header.EventID
		}
		result := w.cardHandler(body)
		if len(result) == 0 {
			return response, nil
		}
		encoded, err := json.Marshal(result)
		if err != nil {
			return response, err
		}
		if err := json.Unmarshal(encoded, response); err != nil {
			return response, err
		}
		return response, nil
	})
	w.dispatcher = eh
}

func setStr(m map[string]any, key string, v *string) {
	if v != nil {
		m[key] = *v
	}
}

func (w *WSClient) endpoint(ctx context.Context) (string, wsClientConfig, error) {
	root := strings.TrimSuffix(w.client.base, "/open-apis")
	body, _ := json.Marshal(map[string]string{"AppID": w.client.appID, "AppSecret": w.client.appSecret})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, root+"/callback/ws/endpoint", strings.NewReader(string(body)))
	if err != nil {
		return "", wsClientConfig{}, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("locale", "zh")
	resp, err := w.client.client.Do(req)
	if err != nil {
		return "", wsClientConfig{}, err
	}
	defer resp.Body.Close()
	var out wsEndpointResp
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", wsClientConfig{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", wsClientConfig{}, fmt.Errorf("ws endpoint: HTTP %d code=%d", resp.StatusCode, out.Code)
	}
	if out.Code != 0 || out.Data.URL == "" {
		return "", wsClientConfig{}, fmt.Errorf("ws endpoint: code=%d", out.Code)
	}
	u := out.Data.URL
	if uq, err := urlParse(u); err == nil && uq.Query().Get("service_id") != "" {
		sid, _ := strconv.Atoi(uq.Query().Get("service_id"))
		w.mu.Lock()
		w.serviceID = int32(sid)
		w.mu.Unlock()
	}
	return u, out.Data.ClientConfig, nil
}

func urlParse(u string) (*url.URL, error) { return url.Parse(u) }

func headerVal(headers []ws.Header, key string) string {
	for _, h := range headers {
		if h.Key == key {
			return h.Value
		}
	}
	return ""
}

func (w *WSClient) pingFrame() []byte {
	w.mu.Lock()
	service := w.serviceID
	w.mu.Unlock()
	f := &ws.Frame{Service: service, Method: 0, Headers: []ws.Header{{Key: "type", Value: "ping"}}}
	b, _ := f.Marshal()
	return b
}

func (w *WSClient) Run(ctx context.Context) error {
	w.buildDispatcher()
	backoff := 2 * time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}
		u, cfg, err := w.endpoint(ctx)
		if err != nil {
			w.client.warn("feishu websocket endpoint: %v", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(backoff):
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		if cfg.PingInterval > 0 {
			w.mu.Lock()
			w.pingEvery = clampPingInterval(cfg.PingInterval)
			w.mu.Unlock()
		}
		conn, _, err := websocket.DefaultDialer.DialContext(ctx, u, nil)
		if err != nil {
			w.client.warn("feishu websocket dial: %v", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(backoff):
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		w.client.debug("Feishu websocket connected")
		if err := w.readLoop(ctx, conn); err != nil && ctx.Err() == nil {
			w.client.warn("feishu websocket disconnected: %v", err)
		}
		conn.Close()
		if ctx.Err() != nil {
			return nil
		}
		backoff = 2 * time.Second
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
	}
}

func (w *WSClient) readLoop(ctx context.Context, conn *websocket.Conn) error {
	done := make(chan struct{})
	go func() {
		var ticker *time.Ticker
		w.mu.Lock()
		every := w.pingEvery
		w.mu.Unlock()
		// Defensive fallback: never hand a non-positive duration to NewTicker.
		if every <= 0 {
			every = 120 * time.Second
		}
		ticker = time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-w.stop:
				return
			case <-done:
				return
			case <-ticker.C:
				if err := w.writeBinary(conn, w.pingFrame()); err != nil {
					return
				}
			}
		}
	}()
	defer close(done)

	// The Feishu gateway starts pushing events only after a ping handshake.
	// The official SDK sends one immediately on connect; our hand-rolled
	// transport must do the same or the socket stays open but silent.
	if err := w.writeBinary(conn, w.pingFrame()); err != nil {
		return err
	}
	w.client.debug("Feishu websocket initial ping sent")

	for {
		// Refresh the read deadline on every iteration so a half-open socket
		// is detected instead of hanging forever (SDK uses 2*interval + 5s).
		w.mu.Lock()
		readTimeout := 2*w.pingEvery + 5*time.Second
		w.mu.Unlock()
		_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
		_, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		var frame ws.Frame
		if err := frame.Unmarshal(data); err != nil {
			w.client.warn("Feishu websocket frame decode failed: bytes=%d err=%v", len(data), err)
			continue
		}
		typ := headerVal(frame.Headers, "type")
		w.client.debug("Feishu websocket frame type=%s bytes=%d payload=%d seq=%d service=%d method=%d",
			typ, len(data), len(frame.Payload), frame.SeqID, frame.Service, frame.Method)
		switch typ {
		case "pong":
			var cfg wsClientConfig
			if json.Unmarshal(frame.Payload, &cfg) == nil && cfg.PingInterval > 0 {
				w.mu.Lock()
				w.pingEvery = clampPingInterval(cfg.PingInterval)
				w.mu.Unlock()
			}
			continue
		case "ping", "control":
			continue
		}
		// Reassemble fragmented frames.
		payload, complete := w.reassemble(&frame)
		if payload == nil {
			continue
		}
		var result map[string]any
		switch typ {
		case "card":
			result = w.handleCard(payload)
		case "event":
			w.client.debug("Feishu event raw headers=%+v payload=%s", frame.Headers, string(payload))
			response, err := w.dispatcher.Do(ctx, payload)
			if err != nil {
				w.client.warn("Feishu event dispatch failed: %v", err)
			} else {
				w.client.debug("received Feishu event frame")
				// Card button clicks sometimes arrive as event frames. The
				// dispatcher's reply (toast + updated card) must ride back in
				// the ack, otherwise the action runs but the button looks dead.
				if response != nil {
					encoded, mErr := json.Marshal(response)
					if mErr != nil {
						w.client.warn("encode Feishu event response: %v", mErr)
					} else {
						_ = json.Unmarshal(encoded, &result)
					}
				}
			}
		}
		if complete {
			w.ack(conn, &frame, result)
		}
	}
}

func (w *WSClient) reassemble(frame *ws.Frame) ([]byte, bool) {
	msgID := headerVal(frame.Headers, "message_id")
	sum, _ := strconv.Atoi(headerVal(frame.Headers, "sum"))
	seq, _ := strconv.Atoi(headerVal(frame.Headers, "seq"))
	if msgID == "" || sum <= 1 {
		return frame.Payload, true
	}
	w.mu.Lock()
	for id, f := range w.fragments {
		if time.Since(f.born) > 10*time.Second {
			delete(w.fragments, id)
		}
	}
	f := w.fragments[msgID]
	if f == nil || f.sum != sum {
		f = &fragment{sum: sum, parts: make([][]byte, sum), born: time.Now()}
		w.fragments[msgID] = f
	}
	if seq >= 0 && seq < sum {
		f.parts[seq] = append([]byte(nil), frame.Payload...)
	}
	complete := true
	var joined []byte
	for i := 0; i < sum; i++ {
		if len(f.parts[i]) == 0 {
			complete = false
			break
		}
		joined = append(joined, f.parts[i]...)
	}
	if complete {
		delete(w.fragments, msgID)
	}
	w.mu.Unlock()
	if complete {
		return joined, true
	}
	return nil, false
}

func (w *WSClient) ack(conn *websocket.Conn, frame *ws.Frame, result map[string]any) {
	headers := append([]ws.Header(nil), frame.Headers...)
	headers = append(headers, ws.Header{Key: "biz_rt", Value: "0"})
	respPayload := map[string]any{"code": 200}
	if len(result) > 0 {
		b, _ := json.Marshal(result)
		respPayload["data"] = b64encode(b)
	}
	data, _ := json.Marshal(respPayload)
	resp := &ws.Frame{
		SeqID: frame.SeqID, LogID: frame.LogID, Service: frame.Service, Method: frame.Method,
		Headers: headers, PayloadEncoding: frame.PayloadEncoding, PayloadType: frame.PayloadType,
		Payload: data, LogIDNew: frame.LogIDNew,
	}
	b, _ := resp.Marshal()
	_ = w.writeBinary(conn, b)
}

func b64encode(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func (w *WSClient) writeBinary(conn *websocket.Conn, data []byte) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return conn.WriteMessage(websocket.BinaryMessage, data)
}

func (w *WSClient) handleCard(payload []byte) map[string]any {
	var envelope struct {
		Header   map[string]any `json:"header"`
		Event    map[string]any `json:"event"`
		Action   map[string]any `json:"action"`
		Operator map[string]any `json:"operator"`
		Context  map[string]any `json:"context"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil || w.cardHandler == nil {
		return nil
	}
	w.client.debug("received Feishu card action via card frame")
	source := map[string]any{
		"action": envelope.Action, "operator": envelope.Operator, "context": envelope.Context,
	}
	if envelope.Event != nil {
		source = envelope.Event
	}
	body := map[string]any{}
	if action, ok := source["action"].(map[string]any); ok {
		body["action"] = action
	}
	if operator, ok := source["operator"].(map[string]any); ok {
		body["operator"] = operator
	}
	if cardContext, ok := source["context"].(map[string]any); ok {
		body["context"] = cardContext
	}
	if id, _ := envelope.Header["event_id"].(string); id != "" {
		body["event_id"] = id
	} else if id, _ := source["event_id"].(string); id != "" {
		body["event_id"] = id
	}
	return w.cardHandler(body)
}

// NormalizeMessage converts a flattened SDK event body into our message type.
func NormalizeMessage(body map[string]any) *types.FeishuMessageEvent {
	msg, _ := body["message"].(map[string]any)
	sender, _ := body["sender"].(map[string]any)
	if msg == nil {
		return nil
	}
	sid, _ := sender["sender_id"].(map[string]any)
	eventID := stringValue(body["event_id"])
	if eventID == "" {
		eventID = "ws_" + fmt.Sprint(time.Now().UnixMilli())
	}
	var mentions []types.FeishuMention
	if raw, ok := msg["mentions"].([]any); ok {
		for _, item := range raw {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			id, _ := m["id"].(map[string]any)
			mentions = append(mentions, types.FeishuMention{
				ID:   types.FeishuMentionID{OpenID: stringValue(id["open_id"])},
				Name: stringValue(m["name"]), Key: stringValue(m["key"]),
			})
		}
	}
	return &types.FeishuMessageEvent{
		EventID: eventID, EventType: "im.message.receive_v1",
		ChatID: stringValue(msg["chat_id"]), ChatType: stringValue(msg["chat_type"]),
		MessageID: stringValue(msg["message_id"]), RootID: stringValue(msg["root_id"]), ParentID: stringValue(msg["parent_id"]),
		Sender: types.FeishuSender{
			SenderID:   types.FeishuSenderID{OpenID: stringValue(sid["open_id"]), UserID: stringValue(sid["user_id"])},
			SenderType: stringValue(sender["sender_type"]), TenantKey: stringValue(sender["tenant_key"]),
		},
		Message:  types.FeishuMessage{MessageType: stringValue(msg["message_type"]), Content: stringValue(msg["content"])},
		Mentions: mentions,
	}
}

func stringValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

var _ larkcore.LogLevel
