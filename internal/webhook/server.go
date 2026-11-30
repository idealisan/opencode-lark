// Package webhook serves Feishu event/card callbacks over HTTP.
package webhook

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/idealisan/opencode-lark-go/internal/logging"
	"github.com/idealisan/opencode-lark-go/internal/types"
)

var log = logging.New("webhook")

type MessageHandler func(context.Context, *types.FeishuMessageEvent)
type CardHandler func(context.Context, *types.FeishuCardAction) map[string]any

type Server struct {
	token     string
	port      int
	onMessage MessageHandler
	onCard    CardHandler
	server    *http.Server
	mu        sync.Mutex
	seen      map[string]time.Time
	warnOnce  sync.Once
}

func New(token string, port int, onMessage MessageHandler, onCard CardHandler) *Server {
	if port <= 0 {
		port = 3001
	}
	return &Server{token: token, port: port, onMessage: onMessage, onCard: onCard, seen: map[string]time.Time{}}
}

func (s *Server) Start(ctx context.Context) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/feishu/webhook", s.handleWebhook)
	mux.HandleFunc("/feishu/card/action", s.handleCard)

	s.server = &http.Server{Addr: fmt.Sprintf(":%d", s.port), Handler: mux}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.server.Shutdown(shutdownCtx)
	}()
	return s.server.ListenAndServe()
}

// readBody consumes the request body once and restores it, so both verify()
// and the handler can read it without the second read hitting EOF.
func readBody(r *http.Request) ([]byte, error) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	return raw, nil
}

// verify checks the Feishu verification token from the header, query string or
// JSON body. It accepts both v1 (top-level "token") and v2 ("header.token")
// payloads. raw is the already-read body; verify never consumes r.Body.
func (s *Server) verify(r *http.Request, raw []byte) bool {
	if s.token == "" {
		s.warnOnce.Do(func() {
			log.Warn("FEISHU_VERIFICATION_TOKEN is not configured — webhook callbacks are unauthenticated (single-machine compatibility)")
		})
		return true
	}
	token := r.Header.Get("X-Feishu-Verification-Token")
	if token == "" {
		token = r.URL.Query().Get("token")
	}
	if token == "" && len(raw) > 0 {
		var body struct {
			Token  string `json:"token"`
			Header struct {
				Token string `json:"token"`
			} `json:"header"`
			Event struct {
				Header struct {
					Token string `json:"token"`
				} `json:"header"`
			} `json:"event"`
		}
		if err := json.Unmarshal(raw, &body); err == nil {
			token = body.Token
			if token == "" {
				token = body.Header.Token
			}
			if token == "" {
				token = body.Event.Header.Token
			}
		}
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(s.token)) == 1
}

func (s *Server) dedup(id string) bool {
	if id == "" {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if last, ok := s.seen[id]; ok && time.Since(last) < 5*time.Minute {
		return false
	}
	s.seen[id] = time.Now()
	if len(s.seen) > 2000 {
		for id, t := range s.seen {
			if time.Since(t) > 5*time.Minute {
				delete(s.seen, id)
			}
		}
	}
	return true
}

func (s *Server) handleWebhook(w http.ResponseWriter, r *http.Request) {
	raw, err := readBody(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var body struct {
		Schema string `json:"schema"`
		Header struct {
			EventID   string `json:"event_id"`
			EventType string `json:"event_type"`
		} `json:"header"`
		Event     map[string]any `json:"event"`
		Challenge string         `json:"challenge"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// URL verification: echo the challenge before any token check.
	if body.Challenge != "" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"challenge": body.Challenge})
		return
	}
	if !s.verify(r, raw) {
		http.Error(w, "invalid token", http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusOK)
	if body.Header.EventType != "im.message.receive_v1" || !s.dedup(body.Header.EventID) {
		return
	}
	if s.onMessage == nil {
		return
	}
	msg, ok := body.Event["message"].(map[string]any)
	if !ok || msg == nil {
		return
	}
	sender, _ := body.Event["sender"].(map[string]any)
	// Ignore messages sent by the app itself, otherwise the bot replies to itself.
	if senderType, _ := sender["sender_type"].(string); senderType == "app" {
		return
	}
	sid, _ := sender["sender_id"].(map[string]any)
	str := func(v any) string { x, _ := v.(string); return x }
	var mentions []types.FeishuMention
	if raw, ok := msg["mentions"].([]any); ok {
		for _, item := range raw {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			id, _ := m["id"].(map[string]any)
			mentions = append(mentions, types.FeishuMention{
				ID:   types.FeishuMentionID{OpenID: str(id["open_id"])},
				Name: str(m["name"]), Key: str(m["key"]),
			})
		}
	}
	ev := &types.FeishuMessageEvent{
		EventID: body.Header.EventID, EventType: body.Header.EventType,
		ChatID: str(msg["chat_id"]), ChatType: str(msg["chat_type"]),
		MessageID: str(msg["message_id"]), RootID: str(msg["root_id"]), ParentID: str(msg["parent_id"]),
		Sender: types.FeishuSender{
			SenderID:   types.FeishuSenderID{OpenID: str(sid["open_id"]), UserID: str(sid["user_id"])},
			SenderType: str(sender["sender_type"]), TenantKey: str(sender["tenant_key"]),
		},
		Message:  types.FeishuMessage{MessageType: str(msg["message_type"]), Content: str(msg["content"])},
		Mentions: mentions,
	}
	// r.Context() is cancelled as soon as this handler returns, but the
	// message pipeline outlives the request. Detach cancellation while keeping
	// request-scoped values (context.WithoutCancel requires Go 1.21+).
	ctx := context.WithoutCancel(r.Context())
	go s.onMessage(ctx, ev)
}

func (s *Server) handleCard(w http.ResponseWriter, r *http.Request) {
	raw, err := readBody(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !s.verify(r, raw) {
		http.Error(w, "invalid token", http.StatusUnauthorized)
		return
	}
	var body types.FeishuCardAction
	if err := json.Unmarshal(raw, &body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var result map[string]any
	if s.onCard != nil {
		// Feishu requires a response within 3 seconds.
		done := make(chan map[string]any, 1)
		ctx := context.WithoutCancel(r.Context())
		go func() { done <- s.onCard(ctx, &body) }()
		select {
		case result = <-done:
		case <-time.After(2500 * time.Millisecond):
			result = map[string]any{"toast": map[string]any{"content": "处理中…", "type": "info"}}
		}
	}
	if result == nil {
		result = map[string]any{"toast": map[string]any{"content": "收到", "type": "info"}}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
