package feishu

import (
	"encoding/json"
	"testing"

	"github.com/larksuite/oapi-sdk-go/v3/ws"
)

// Verify that a raw card frame (as sent by Lark) round-trips through the SDK's
// protobuf codec and that our handleCard extracts the action value.
func TestCardFrameRoundTrip(t *testing.T) {
	payload := map[string]any{
		"action": map[string]any{
			"tag":   "button",
			"value": map[string]any{"action": "command_execute", "command": "/new", "menu": "help"},
		},
		"operator": map[string]any{"open_id": "ou_1"},
		"context":  map[string]any{"open_chat_id": "oc_1", "open_message_id": "om_1"},
	}
	data, _ := json.Marshal(payload)
	frame := &ws.Frame{
		SeqID: 7, LogID: 3, Service: 123, Method: 1,
		Headers: []ws.Header{{Key: "type", Value: "card"}, {Key: "message_id", Value: "m1"}},
		Payload: data,
	}
	raw, err := frame.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	var decoded ws.Frame
	if err := decoded.Unmarshal(raw); err != nil {
		t.Fatal(err)
	}
	if headerVal(decoded.Headers, "type") != "card" {
		t.Fatalf("type header lost: %+v", decoded.Headers)
	}
	if decoded.SeqID != 7 || decoded.Service != 123 || decoded.Method != 1 {
		t.Fatalf("fields lost: seq=%d svc=%d method=%d", decoded.SeqID, decoded.Service, decoded.Method)
	}

	// handleCard extracts action/operator/context.
	w := &WSClient{cardHandler: func(body map[string]any) map[string]any {
		action := body["action"].(map[string]any)
		value := action["value"].(map[string]any)
		if value["command"] != "/new" || value["menu"] != "help" {
			t.Fatalf("bad value: %+v", value)
		}
		return map[string]any{"toast": map[string]any{"type": "success", "content": "ok"}}
	}}
	result := w.handleCard(decoded.Payload)
	toast := result["toast"].(map[string]any)
	if toast["type"] != "success" {
		t.Fatalf("bad toast: %+v", toast)
	}
}
