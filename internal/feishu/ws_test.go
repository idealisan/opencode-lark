package feishu

import (
	"context"
	"encoding/json"
	"strings"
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

func TestReassembleWaitsForAllFragments(t *testing.T) {
	w := NewWSClient(&Client{})
	first := &ws.Frame{
		Headers: []ws.Header{
			{Key: "message_id", Value: "m1"},
			{Key: "sum", Value: "2"},
			{Key: "seq", Value: "0"},
		},
		Payload: []byte("hello "),
	}
	if payload, complete := w.reassemble(first); payload != nil || complete {
		t.Fatalf("first fragment returned payload=%q complete=%v", payload, complete)
	}
	second := &ws.Frame{
		Headers: []ws.Header{
			{Key: "message_id", Value: "m1"},
			{Key: "sum", Value: "2"},
			{Key: "seq", Value: "1"},
		},
		Payload: []byte("world"),
	}
	payload, complete := w.reassemble(second)
	if !complete || string(payload) != "hello world" {
		t.Fatalf("reassembled payload=%q complete=%v", payload, complete)
	}
}

func TestHandleCardAcceptsEventEnvelope(t *testing.T) {
	payload := []byte(`{
		"event": {
			"action": {"tag": "button", "value": {"action": "form_submit"}},
			"operator": {"open_id": "ou_1"},
			"context": {"open_chat_id": "oc_1", "open_message_id": "om_1"}
		}
	}`)
	w := &WSClient{cardHandler: func(body map[string]any) map[string]any {
		action := body["action"].(map[string]any)
		value := action["value"].(map[string]any)
		if value["action"] != "form_submit" {
			t.Fatalf("unexpected action: %+v", value)
		}
		return map[string]any{"toast": map[string]any{"type": "info"}}
	}}
	if result := w.handleCard(payload); result["toast"] == nil {
		t.Fatalf("missing callback response: %+v", result)
	}
}

func TestDispatcherHandlesCardActionEvent(t *testing.T) {
	called := false
	w := NewWSClient(&Client{})
	w.SetCardHandler(func(body map[string]any) map[string]any {
		called = true
		action := body["action"].(map[string]any)
		value := action["value"].(map[string]any)
		if value["command"] != "/new" {
			t.Fatalf("unexpected action value: %+v", value)
		}
		return map[string]any{"toast": map[string]any{"type": "success", "content": "ok"}}
	})
	w.buildDispatcher()

	payload := []byte(`{
		"schema": "2.0",
		"header": {"event_id": "evt_1", "event_type": "card.action.trigger"},
		"event": {
			"action": {"tag": "button", "value": {"action": "command_execute", "command": "/new"}},
			"operator": {"open_id": "ou_1"},
			"context": {"open_chat_id": "oc_1", "open_message_id": "om_1"}
		}
	}`)
	response, err := w.dispatcher.Do(context.Background(), payload)
	if err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("card action handler was not called")
	}
	encoded, _ := json.Marshal(response)
	if !json.Valid(encoded) || !strings.Contains(string(encoded), `"content":"ok"`) {
		t.Fatalf("unexpected callback response: %s", encoded)
	}
}
