package opencode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCreateSessionUsesConfiguredDirectory(t *testing.T) {
	directory := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Title    string `json:"title"`
			Location struct {
				Directory string `json:"directory"`
			} `json:"location"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body.Location.Directory != directory {
			t.Fatalf("directory = %q, want %q", body.Location.Directory, directory)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"id": "ses_test", "title": body.Title},
		})
	}))
	defer server.Close()

	gateway := NewGateway(server.URL, "opencode", "secret", directory)
	session, err := gateway.CreateSession(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	if session.ID != "ses_test" {
		t.Fatalf("session id = %q", session.ID)
	}
}
