package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	larkcallback "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	larkws "github.com/larksuite/oapi-sdk-go/v3/ws"

	"github.com/idealisan/opencode-lark-go/internal/types"
)

// CardHandler handles card.action.trigger and returns the callback response.
type CardHandler func(map[string]any) map[string]any

// WSEvent is a normalized event delivered by the official SDK long connection.
type WSEvent struct {
	Type   string
	Body   map[string]any
	Header map[string]any
}

// WSClient wraps the official SDK's WebSocket client while exposing the same
// small interface the bridge already uses.
type WSClient struct {
	client      *Client
	events      chan WSEvent
	cardHandler CardHandler
	cli         *larkws.Client
}

func NewWSClient(c *Client) *WSClient {
	return &WSClient{
		client: c,
		events: make(chan WSEvent, 64),
	}
}

func (w *WSClient) Events() <-chan WSEvent { return w.events }

func (w *WSClient) SetCardHandler(h CardHandler) { w.cardHandler = h }

func (w *WSClient) Close() {
	if w.cli != nil {
		w.cli.Close()
	}
}

// Run starts the official SDK long connection. All protobuf framing, ping,
// reconnect and event dispatch is handled by the SDK.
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

func (w *WSClient) Run(ctx context.Context) error {
	// The dispatcher flattens header + event before calling handlers, exactly
	// like the JS EventDispatcher, so our downstream code keeps working.
	eh := dispatcher.NewEventDispatcher("", "")

	// Register no-op handlers for events the app may be subscribed to but the
	// bridge doesn't act on. Without these the Go SDK logs "not found handler"
	// errors on every such event (the JS SDK silently ignores them).
	eh.OnP2MessageReactionCreatedV1(func(ctx context.Context, e *larkim.P2MessageReactionCreatedV1) error {
		return nil
	})
	eh.OnP2MessageReactionDeletedV1(func(ctx context.Context, e *larkim.P2MessageReactionDeletedV1) error {
		return nil
	})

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
			header["tenant_key"] = h.TenantKey
			header["create_time"] = h.CreateTime
			body["event_id"] = h.EventID
		}
		if event.Event != nil {
			if m := event.Event.Message; m != nil {
				mb := map[string]any{}
				if v := m.MessageId; v != nil {
					mb["message_id"] = *v
				}
				if v := m.RootId; v != nil {
					mb["root_id"] = *v
				}
				if v := m.ParentId; v != nil {
					mb["parent_id"] = *v
				}
				if v := m.ChatId; v != nil {
					mb["chat_id"] = *v
				}
				if v := m.ChatType; v != nil {
					mb["chat_type"] = *v
				}
				if v := m.MessageType; v != nil {
					mb["message_type"] = *v
				}
				if v := m.Content; v != nil {
					mb["content"] = *v
				}
				if len(m.Mentions) > 0 {
					mentions := make([]any, 0, len(m.Mentions))
					for _, mm := range m.Mentions {
						if mm == nil {
							continue
						}
						item := map[string]any{}
						if mm.Key != nil {
							item["key"] = *mm.Key
						}
						if mm.Name != nil {
							item["name"] = *mm.Name
						}
						if mm.Id != nil {
							id := map[string]any{}
							if mm.Id.OpenId != nil {
								id["open_id"] = *mm.Id.OpenId
							}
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
				if v := s.SenderType; v != nil {
					sb["sender_type"] = *v
				}
				if v := s.TenantKey; v != nil {
					sb["tenant_key"] = *v
				}
				if s.SenderId != nil {
					id := map[string]any{}
					if s.SenderId.OpenId != nil {
						id["open_id"] = *s.SenderId.OpenId
					}
					if s.SenderId.UserId != nil {
						id["user_id"] = *s.SenderId.UserId
					}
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

	eh.OnP2CardActionTrigger(func(ctx context.Context, e *larkcallback.CardActionTriggerEvent) (*larkcallback.CardActionTriggerResponse, error) {
		resp := &larkcallback.CardActionTriggerResponse{}
		if w.cardHandler == nil || e == nil {
			return resp, nil
		}
		action := map[string]any{}
		body := map[string]any{}
		// Best-effort conversion via JSON round-trip into our generic shape.
		b, _ := json.Marshal(e)
		_ = json.Unmarshal(b, &body)
		if a, ok := body["action"].(map[string]any); ok {
			action = a
		}
		act := map[string]any{"action": action}
		if v, ok := body["operator"]; ok {
			act["operator"] = v
		}
		if v, ok := body["context"]; ok {
			act["context"] = v
		}
		result := w.cardHandler(act)
		if toast, ok := result["toast"]; ok {
			if tm, ok := toast.(map[string]any); ok {
				resp.Toast = &larkcallback.Toast{}
				if v, ok := tm["content"].(string); ok {
					resp.Toast.Content = v
				}
			}
		}
		return resp, nil
	})

	// w.client.base is e.g. https://open.larksuite.com/open-apis
	domain := strings.TrimSuffix(w.client.base, "/open-apis")
	w.cli = larkws.NewClient(
		w.client.appID,
		w.client.appSecret,
		larkws.WithDomain(domain),
		larkws.WithEventHandler(eh),
		larkws.WithHttpClient(&http.Client{Timeout: 15 * time.Second}),
	)

	if err := w.cli.Start(ctx); err != nil {
		return fmt.Errorf("official ws client: %w", err)
	}
	return nil
}
