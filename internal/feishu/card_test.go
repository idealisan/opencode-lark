package feishu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/idealisan/opencode-lark-go/internal/types"
)

func TestStreamingCardSyncDoesNotDeadlock(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/im/v1/messages" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{"message_id": "om_test"},
		})
	}))
	defer server.Close()

	client := &Client{
		base:      server.URL,
		client:    server.Client(),
		token:     "token",
		expiresAt: time.Now().Add(time.Hour),
	}
	card := &StreamingCard{
		client: client, chatID: "oc_test", fullText: "hello",
		done: make(chan struct{}), queue: make(chan struct{}, 1),
	}
	card.queue <- struct{}{}

	done := make(chan struct{})
	go func() {
		card.sync(true)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("streaming card sync deadlocked")
	}
	if got := card.MessageID(); got != "om_test" {
		t.Fatalf("message id = %q, want om_test", got)
	}
}

func TestClientReturnsFeishuBusinessError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 1000040351,
			"msg":  "Incorrect domain name",
		})
	}))
	defer server.Close()

	client := &Client{
		base:      server.URL,
		client:    server.Client(),
		token:     "token",
		expiresAt: time.Now().Add(time.Hour),
	}
	if _, err := client.SendMessage(context.Background(), "oc_test", "text", `{"text":"hello"}`); err == nil {
		t.Fatal("expected Feishu business error")
	}
}

func TestInteractiveCallbackResponseUsesRawCardObject(t *testing.T) {
	action := &types.FeishuCardAction{}
	action.Action.Value = map[string]string{
		"action": "permission_reply",
		"reply":  "once",
	}
	response := BuildInteractiveCallbackResponse(action)
	card := response["card"].(map[string]any)
	if _, ok := card["data"].(map[string]any); !ok {
		t.Fatalf("raw card data must be an object, got %T", card["data"])
	}
}
