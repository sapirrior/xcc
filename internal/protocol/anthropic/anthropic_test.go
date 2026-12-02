package anthropic

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"duet/internal/ir"
)

func TestDecodeRequest(t *testing.T) {
	body := `{
		"model": "claude-sonnet-4-5",
		"system": [{"type": "text", "text": "Be concise."}],
		"max_tokens": 1024,
		"thinking": {"type": "enabled", "budget_tokens": 8000},
		"tool_choice": {"type": "any"},
		"messages": [
			{"role": "user", "content": "Hello"}
		]
	}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("anthropic-beta", "interleaved-thinking-2025-05-14")

	c := New()
	got, err := c.DecodeRequest(req, []byte(body))
	if err != nil {
		t.Fatalf("DecodeRequest failed: %v", err)
	}
	if got.System != "Be concise." {
		t.Fatalf("unexpected system: %q", got.System)
	}
	if got.Thinking == nil || got.Thinking.Level != ir.ThinkingMedium {
		t.Fatalf("expected medium thinking, got %+v", got.Thinking)
	}
	if got.ProviderOptions["anthropic"]["beta"] != "interleaved-thinking-2025-05-14" {
		t.Fatalf("missing anthropic beta in provider options")
	}
}

func TestEncodeResponseDefaults(t *testing.T) {
	c := New()
	b, status, err := c.EncodeResponse(&ir.Response{
		Model:   "test-model",
		Content: []ir.ContentBlock{{Type: ir.BlockText, Text: "hi"}},
	})
	if err != nil || status != http.StatusOK {
		t.Fatalf("EncodeResponse failed: %v (status %d)", err, status)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if m["id"] != "msg_duet" || m["stop_reason"] != "end_turn" {
		t.Fatalf("unexpected defaults: id=%v stop_reason=%v", m["id"], m["stop_reason"])
	}
}
