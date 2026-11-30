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
func (w *WSClient) Close()                       { close(w.stop) }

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
			w.pingEvery = time.Duration(cfg.PingInterval) * time.Second
			w.mu.Unlock()
		}
		conn, _, err := websocket.DefaultDialer.DialContext(ctx, u, nil)
		if err != nil {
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
		_ = w.readLoop(ctx, conn)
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
		ticker = time.NewTicker(w.pingEvery)
		w.mu.Unlock()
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
				if err := conn.WriteMessage(websocket.BinaryMessage, w.pingFrame()); err != nil {
					return
				}
			}
		}
	}()
	defer close(done)

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		var frame ws.Frame
		if err := frame.Unmarshal(data); err != nil {
			continue
		}
		typ := headerVal(frame.Headers, "type")
		switch typ {
		case "pong":
			var cfg wsClientConfig
			if json.Unmarshal(frame.Payload, &cfg) == nil && cfg.PingInterval > 0 {
				w.mu.Lock()
				w.pingEvery = time.Duration(cfg.PingInterval) * time.Second
				w.mu.Unlock()
			}
			continue
		case "ping", "control":
			continue
		}
		// Reassemble fragmented frames.
		payload, complete := w.reassemble(&frame)
		if payload == nil {
			w.ack(conn, &frame, nil)
			continue
		}
		var result map[string]any
		// Log every non-event frame so we can see whether card callbacks arrive.
		if typ != "event" {
			fmt.Printf("[ws] frame type=%s headers=%v payload=%s\n", typ, frame.Headers, string(payload))
		}
		if typ == "card" {
			result = w.handleCard(payload)
		}
		if complete {
			w.ack(conn, &frame, result)
		}
		if typ == "event" {
			if _, err := w.dispatcher.Do(ctx, payload); err != nil {
				// dispatcher logs internally; keep the connection alive
				_ = err
			}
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
	_ = conn.WriteMessage(websocket.BinaryMessage, b)
}

func b64encode(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func (w *WSClient) handleCard(payload []byte) map[string]any {
	var ev struct {
		Action   map[string]any `json:"action"`
		Operator map[string]any `json:"operator"`
		Context  map[string]any `json:"context"`
	}
	if err := json.Unmarshal(payload, &ev); err != nil || w.cardHandler == nil {
		return nil
	}
	body := map[string]any{}
	if ev.Action != nil {
		body["action"] = ev.Action
	}
	if ev.Operator != nil {
		body["operator"] = ev.Operator
	}
	if ev.Context != nil {
		body["context"] = ev.Context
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
