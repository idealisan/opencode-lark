package subagent

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestParseMessageSummaryV2(t *testing.T) {
	raw := json.RawMessage(`{"type":"assistant","content":[
		{"type":"text","text":"帮你查一下 "},
		{"type":"text","text":"结果"},
		{"type":"tool","name":"readFile"},
		{"type":"tool","tool":"bash"}
	]}`)
	got, ok := parseMessageSummary(raw)
	if !ok {
		t.Fatal("expected message to be included")
	}
	want := MessageSummary{
		Role:      "assistant",
		Text:      "帮你查一下 结果",
		ToolCalls: []string{"readFile", "bash"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestParseMessageSummaryLegacy(t *testing.T) {
	raw := json.RawMessage(`{"role":"assistant","text":"Hi","toolCalls":[{"name":"writeFile"}]}`)
	got, ok := parseMessageSummary(raw)
	if !ok || got.Role != "assistant" || got.Text != "Hi" ||
		!reflect.DeepEqual(got.ToolCalls, []string{"writeFile"}) {
		t.Fatalf("unexpected summary: %+v (ok=%v)", got, ok)
	}
}

func TestParseMessageSummaryPartsAndInfo(t *testing.T) {
	raw := json.RawMessage(`{"info":{"role":"assistant"},"parts":[{"type":"text","text":"from parts"}]}`)
	got, ok := parseMessageSummary(raw)
	if !ok || got.Role != "assistant" || got.Text != "from parts" {
		t.Fatalf("unexpected summary: %+v (ok=%v)", got, ok)
	}
}

func TestParseMessageSummaryEmptySkipped(t *testing.T) {
	raw := json.RawMessage(`{"type":"assistant","content":[]}`)
	if _, ok := parseMessageSummary(raw); ok {
		t.Fatal("empty message should be skipped")
	}
}
