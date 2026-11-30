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
	Type string
	Body map[string]any
}

type fragment struct {
	sum   int
	parts [][]byte
}

// WSClient maintains the Feishu long connection.
type WSClient struct {
	client *Client
	events chan WSEvent

	mu        sync.Mutex
	serviceID int32
	seqID     uint64
	fragments map[string]*fragment

	stop chan struct{}
}

func NewWSClient(c *Client) *WSClient {
	return &WSClient{
		client:    c,
		events:    make(chan WSEvent, 64),
		fragments: map[string]*fragment{},
		stop:      make(chan struct{}),
	}
}

func (w *WSClient) Events() <-chan WSEvent { return w.events }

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
	// URL is a query string such as "?device_id=...&service_id=...".
	u := out.Data.URL
	if !strings.HasPrefix(u, "?") {
		u = "?" + strings.TrimPrefix(u, "/")
	}
	q := strings.TrimPrefix(u, "?")
	wsURL := "wss://" + strings.TrimPrefix(root, "https://") + "/callback/ws/endpoint?" + q
	if sid := queryValue(q, "service_id"); sid != "" {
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
	ping := 120 * time.Second
	for {
		wsURL, cfg, err := w.endpoint(ctx)
		if err != nil {
			return err
		}
		if cfg.PingInterval > 0 {
			ping = time.Duration(cfg.PingInterval) * time.Second
		}
		conn, _, err := websocket.DefaultDialer.DialContext(ctx, wsURL, nil)
		if err != nil {
			return err
		}
		err = w.readLoop(ctx, conn, ping)
		conn.Close()
		if ctx.Err() != nil {
			return nil
		}
		_ = err
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(2 * time.Second):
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
		if typ == "pong" || typ == "ping" {
			continue
		}
		if typ != "event" {
			continue
		}
		payload, complete := w.reassemble(frame)
		if payload == nil {
			// ack immediately even for fragments
			w.ack(conn, frame, map[string]any{"code": 200})
			continue
		}
		if complete {
			w.ack(conn, frame, map[string]any{"code": 200, "data": ""})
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
	f := w.fragments[msgID]
	if f == nil || f.sum != sum {
		f = &fragment{sum: sum, parts: make([][]byte, sum)}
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
	headers := append([]PBHeader(nil), frame.Headers...)
	headers = append(headers, PBHeader{Key: "biz_rt", Value: "0"})
	resultJSON, _ := json.Marshal(result)
	payload, _ := json.Marshal(map[string]any{
		"code": 200,
		"data": base64.StdEncoding.EncodeToString(resultJSON),
	})
	resp := Frame{
		SeqID:   frame.SeqID,
		LogID:   frame.LogID,
		Service: frame.Service,
		Method:  0,
		Headers: headers,
		Payload: payload,
	}
	_ = conn.WriteMessage(websocket.BinaryMessage, resp.Marshal())
}

func (w *WSClient) dispatch(payload []byte) {
	var envelope struct {
		Header struct {
			EventType string `json:"event_type"`
			EventID   string `json:"event_id"`
		} `json:"header"`
		Event map[string]any `json:"event"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return
	}
	typ := envelope.Header.EventType
	if typ == "" {
		return
	}
	select {
	case w.events <- WSEvent{Type: typ, Body: envelope.Event}:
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
