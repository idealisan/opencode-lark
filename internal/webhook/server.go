// Package webhook serves Feishu event/card callbacks over HTTP.
package webhook

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/idealisan/opencode-lark-go/internal/types"
)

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

func (s *Server) verify(r *http.Request) bool {
	if s.token == "" {
		return true
	}
	token := r.Header.Get("X-Feishu-Verification-Token")
	if token == "" {
		token = r.URL.Query().Get("token")
	}
	if token == "" {
		var body struct {
			Token string `json:"token"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		token = body.Token
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(s.token)) == 1
}

func (s *Server) dedup(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if last, ok := s.seen[id]; ok && time.Since(last) < 60*time.Second {
		return false
	}
	s.seen[id] = time.Now()
	return true
}

func (s *Server) handleWebhook(w http.ResponseWriter, r *http.Request) {
	if !s.verify(r) {
		http.Error(w, "invalid token", http.StatusUnauthorized)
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
		Token     string         `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if body.Challenge != "" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"challenge": body.Challenge})
		return
	}
	w.WriteHeader(http.StatusOK)
	if body.Header.EventType != "im.message.receive_v1" || !s.dedup(body.Header.EventID) {
		return
	}
	if s.onMessage == nil {
		return
	}
	msg := body.Event["message"].(map[string]any)
	sender, _ := body.Event["sender"].(map[string]any)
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
	go s.onMessage(r.Context(), ev)
}

func (s *Server) handleCard(w http.ResponseWriter, r *http.Request) {
	if !s.verify(r) {
		http.Error(w, "invalid token", http.StatusUnauthorized)
		return
	}
	var body types.FeishuCardAction
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var result map[string]any
	if s.onCard != nil {
		// Feishu requires a response within 3 seconds.
		done := make(chan map[string]any, 1)
		go func() { done <- s.onCard(r.Context(), &body) }()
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

var _ = strings.TrimSpace
