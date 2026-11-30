package feishu

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/idealisan/opencode-lark-go/internal/types"
)

type wsConfig struct {
	PingInterval      int `json:"PingInterval"`
	ReconnectCount    int `json:"ReconnectCount"`
	ReconnectInterval int `json:"ReconnectInterval"`
	ReconnectNonce    int `json:"ReconnectNonce"`
}

type wsEndpoint struct {
	Code int `json:"code"`
	Data struct {
		URL          string   `json:"URL"`
		ClientConfig wsConfig `json:"ClientConfig"`
	} `json:"data"`
}

// WSEvent is a normalized event delivered by the long connection.
type WSEvent struct {
	Type   string
	Body   map[string]any
	Header map[string]any
}

type fragment struct {
	sum   int
	parts [][]byte
	born  time.Time
}

// CardHandler handles card.action.trigger and returns the callback response
// that must be sent back within 3 seconds.
type CardHandler func(map[string]any) map[string]any

// WSClient maintains the Feishu long connection.
type WSClient struct {
	client      *Client
	events      chan WSEvent
	cardHandler CardHandler

	mu        sync.Mutex
	serviceID int32
	seqID     uint64
	fragments map[string]*fragment
	pingEvery time.Duration

	stop chan struct{}
}

func NewWSClient(c *Client) *WSClient {
	return &WSClient{
		client:    c,
		events:    make(chan WSEvent, 64),
		fragments: map[string]*fragment{},
		pingEvery: 120 * time.Second,
		stop:      make(chan struct{}),
	}
}

func (w *WSClient) Events() <-chan WSEvent { return w.events }

func (w *WSClient) SetCardHandler(h CardHandler) { w.cardHandler = h }

func (w *WSClient) Close() { close(w.stop) }

func (w *WSClient) endpoint(ctx context.Context) (string, wsConfig, error) {
	root := strings.TrimSuffix(w.client.base, "/open-apis")
	// The SDK sends AppID/AppSecret (capitalised) with a `locale: zh` header.
	// Lowercase app_id/app_secret makes the endpoint return 9499 Bad Request.
	body := map[string]string{"AppID": w.client.appID, "AppSecret": w.client.appSecret}
	data, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		root+"/callback/ws/endpoint", bytes.NewReader(data))
	if err != nil {
		return "", wsConfig{}, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("locale", "zh")
	resp, err := w.client.client.Do(req)
	if err != nil {
		return "", wsConfig{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out wsEndpoint
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", wsConfig{}, err
	}
	if out.Code != 0 || out.Data.URL == "" {
		return "", wsConfig{}, fmt.Errorf("ws endpoint: code=%d", out.Code)
	}
	// The SDK uses the returned URL verbatim as the WebSocket address:
	//   connectUrl = URL; new WebSocket(connectUrl)
	// It is a full wss:// URL, not a query string. Rebuilding it from the
	// REST host produces a bad handshake.
	wsURL := out.Data.URL
	if !strings.HasPrefix(wsURL, "ws://") && !strings.HasPrefix(wsURL, "wss://") {
		// Tolerate a bare query string just in case the endpoint returns one.
		q := strings.TrimPrefix(wsURL, "?")
		wsURL = "wss://" + strings.TrimPrefix(root, "https://") + "/callback/ws/endpoint?" + q
	}
	if sid := queryValue(wsURL, "service_id"); sid != "" {
		if n, err := strconv.Atoi(sid); err == nil {
			w.mu.Lock()
			w.serviceID = int32(n)
			w.mu.Unlock()
		}
	}
	return wsURL, out.Data.ClientConfig, nil
}

func queryValue(q, key string) string {
	for _, part := range strings.Split(q, "&") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) == 2 && kv[0] == key {
			return kv[1]
		}
	}
	return ""
}

func (w *WSClient) nextSeq() uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seqID++
	return w.seqID
}

func (w *WSClient) pingFrame() []byte {
	w.mu.Lock()
	service := w.serviceID
	w.mu.Unlock()
	return Frame{
		Service: service,
		Method:  0,
		Headers: []PBHeader{{Key: "type", Value: "ping"}},
	}.Marshal()
}

// Run connects and maintains the WebSocket until ctx is cancelled.
func (w *WSClient) Run(ctx context.Context) error {
	backoff := 2 * time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}
		wsURL, cfg, err := w.endpoint(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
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
		w.mu.Lock()
		ping := w.pingEvery
		w.mu.Unlock()

		conn, _, err := websocket.DefaultDialer.DialContext(ctx, wsURL, nil)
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
		_ = w.readLoop(ctx, conn, ping)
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

func (w *WSClient) readLoop(ctx context.Context, conn *websocket.Conn, ping time.Duration) error {
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(ping)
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
		frame, err := UnmarshalFrame(data)
		if err != nil {
			continue
		}
		typ := headerValue(frame.Headers, "type")
		if typ == "pong" {
			// SDK parses pong payload and refreshes the heartbeat config.
			var cfg wsConfig
			if json.Unmarshal(frame.Payload, &cfg) == nil && cfg.PingInterval > 0 {
				w.mu.Lock()
				w.pingEvery = time.Duration(cfg.PingInterval) * time.Second
				w.mu.Unlock()
			}
			continue
		}
		if typ == "ping" {
			continue
		}
		if typ != "event" {
			continue
		}
		payload, complete := w.reassemble(frame)
		if payload == nil {
			// ack immediately even for fragments
			w.ack(conn, frame, nil)
			continue
		}
		var result map[string]any
		if typ == "card.action.trigger" || bytes.Contains(payload, []byte(`"card.action.trigger"`)) {
			var env struct {
				Header map[string]any `json:"header"`
				Event  map[string]any `json:"event"`
			}
			if json.Unmarshal(payload, &env) == nil && w.cardHandler != nil {
				result = w.cardHandler(env.Event)
			}
		}
		if complete {
			w.ack(conn, frame, result)
		}
		w.dispatch(payload)
	}
}

func (w *WSClient) reassemble(frame Frame) ([]byte, bool) {
	msgID := headerValue(frame.Headers, "message_id")
	sum, _ := strconv.Atoi(headerValue(frame.Headers, "sum"))
	seq, _ := strconv.Atoi(headerValue(frame.Headers, "seq"))
	if msgID == "" || sum <= 0 {
		return frame.Payload, true
	}
	w.mu.Lock()
	// Expire stale fragments (SDK DataCache: 10s TTL).
	for id, frag := range w.fragments {
		if time.Since(frag.born) > 10*time.Second {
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

func (w *WSClient) ack(conn *websocket.Conn, frame Frame, result map[string]any) {
	// SDK: sendMessage({ ...data, headers: [...data.headers, biz_rt], payload })
	// i.e. reuse the whole incoming frame (including Method=1 for data frames)
	// and only change headers/payload. Changing Method to 0 makes the server
	// treat the ack as a control frame and stop delivering events.
	headers := append([]PBHeader(nil), frame.Headers...)
	headers = append(headers, PBHeader{Key: "biz_rt", Value: "0"})

	respPayload := map[string]any{"code": 200}
	if result != nil && len(result) > 0 {
		resultJSON, _ := json.Marshal(result)
		respPayload["data"] = base64.StdEncoding.EncodeToString(resultJSON)
	}
	payload, _ := json.Marshal(respPayload)

	resp := Frame{
		SeqID:           frame.SeqID,
		LogID:           frame.LogID,
		Service:         frame.Service,
		Method:          frame.Method,
		Headers:         headers,
		PayloadEncoding: frame.PayloadEncoding,
		PayloadType:     frame.PayloadType,
		Payload:         payload,
		LogIDNew:        frame.LogIDNew,
	}
	_ = conn.WriteMessage(websocket.BinaryMessage, resp.Marshal())
}

func (w *WSClient) dispatch(payload []byte) {
	var envelope struct {
		Header map[string]any `json:"header"`
		Event  map[string]any `json:"event"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return
	}
	typ, _ := envelope.Header["event_type"].(string)
	if typ == "" {
		return
	}
	// SDK EventDispatcher.parse flattens header and event into one object,
	// so handlers can read event_id directly from the body.
	body := make(map[string]any, len(envelope.Header)+len(envelope.Event))
	for k, v := range envelope.Header {
		body[k] = v
	}
	for k, v := range envelope.Event {
		body[k] = v
	}
	select {
	case w.events <- WSEvent{Type: typ, Body: body, Header: envelope.Header}:
	default:
	}
}

// NormalizeMessage converts an im.message.receive_v1 event body.
func NormalizeMessage(body map[string]any) *types.FeishuMessageEvent {
	msg, _ := body["message"].(map[string]any)
	sender, _ := body["sender"].(map[string]any)
	if msg == nil {
		return nil
	}
	sid, _ := sender["sender_id"].(map[string]any)
	eventID := stringValue(body["event_id"])
	if eventID == "" {
		if h, ok := body["header"].(map[string]any); ok {
			eventID = stringValue(h["event_id"])
		}
	}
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
				Name: stringValue(m["name"]),
				Key:  stringValue(m["key"]),
			})
		}
	}
	return &types.FeishuMessageEvent{
		EventID:   eventID,
		EventType: "im.message.receive_v1",
		ChatID:    stringValue(msg["chat_id"]),
		ChatType:  stringValue(msg["chat_type"]),
		MessageID: stringValue(msg["message_id"]),
		RootID:    stringValue(msg["root_id"]),
		ParentID:  stringValue(msg["parent_id"]),
		Sender: types.FeishuSender{
			SenderID:   types.FeishuSenderID{OpenID: stringValue(sid["open_id"]), UserID: stringValue(sid["user_id"])},
			SenderType: stringValue(sender["sender_type"]),
			TenantKey:  stringValue(sender["tenant_key"]),
		},
		Message: types.FeishuMessage{
			MessageType: stringValue(msg["message_type"]),
			Content:     stringValue(msg["content"]),
		},
		Mentions: mentions,
	}
}

func stringValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
