package opencode

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// Event is a raw SSE event from /api/event. The server puts the payload under
// `data`; older versions used `properties`.
type Event struct {
	Type       string          `json:"type"`
	ID         string          `json:"id,omitempty"`
	Data       json.RawMessage `json:"data,omitempty"`
	Properties json.RawMessage `json:"properties,omitempty"`
}

// Payload extracts the business payload, preferring `data` over `properties`.
func (e Event) Payload() map[string]any {
	raw := e.Data
	if len(raw) == 0 || string(raw) == "null" {
		raw = e.Properties
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil
	}
	return obj
}

// SubscribeEvents streams raw SSE events. It reconnects with Last-Event-ID.
// The returned channel is closed when ctx is cancelled or a fatal error occurs.
func (g *Gateway) SubscribeEvents(ctx context.Context, lastEventID *string) <-chan Event {
	out := make(chan Event, 32)
	go func() {
		defer close(out)
		backoff := 3 * time.Second
		for {
			if ctx.Err() != nil {
				return
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.baseURL+"/api/event", nil)
			if err != nil {
				return
			}
			req.Header.Set("Authorization", g.authHeader)
			req.Header.Set("Accept", "text/event-stream")
			if lastEventID != nil && *lastEventID != "" {
				req.Header.Set("Last-Event-ID", *lastEventID)
			}
			resp, err := g.client.Do(req)
			if err != nil {
				if !sleepCtx(ctx, backoff) {
					return
				}
				if backoff < 30*time.Second {
					backoff *= 2
				}
				continue
			}
			if resp.StatusCode >= 400 {
				resp.Body.Close()
				if !sleepCtx(ctx, backoff) {
					return
				}
				if backoff < 30*time.Second {
					backoff *= 2
				}
				continue
			}
			backoff = 3 * time.Second
			scanner := bufio.NewScanner(resp.Body)
			scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
			var dataLines []string
			var eventID string
			for scanner.Scan() {
				line := strings.TrimRight(scanner.Text(), "\r")
				if line == "" {
					if len(dataLines) > 0 {
						payload := strings.Join(dataLines, "\n")
						var ev Event
						if json.Unmarshal([]byte(payload), &ev) == nil && ev.Type != "" {
							if ev.ID != "" {
								eventID = ev.ID
								if lastEventID != nil {
									*lastEventID = ev.ID
								}
							}
							select {
							case out <- ev:
							case <-ctx.Done():
								resp.Body.Close()
								return
							}
						}
					}
					dataLines = nil
					continue
				}
				if strings.HasPrefix(line, "data:") {
					dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
				} else if strings.HasPrefix(line, "id:") {
					eventID = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
					if lastEventID != nil && eventID != "" {
						*lastEventID = eventID
					}
				}
			}
			resp.Body.Close()
			if ctx.Err() != nil {
				return
			}
			if !sleepCtx(ctx, backoff) {
				return
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
		}
	}()
	return out
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
