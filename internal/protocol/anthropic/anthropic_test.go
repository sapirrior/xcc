package anthropic

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"xcc/internal/ir"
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

func TestDecodeRequestWithSafeguards(t *testing.T) {
	body := `{
		"model": "claude-sonnet-4-5",
		"safeguards": {"categories": ["jailbreak"]},
		"messages": [
			{"role": "user", "content": "Hello"}
		]
	}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))

	c := New()
	got, err := c.DecodeRequest(req, []byte(body))
	if err != nil {
		t.Fatalf("DecodeRequest failed: %v", err)
	}
	if string(got.Safeguards) != `{"categories": ["jailbreak"]}` {
		t.Fatalf("expected safeguards passed through, got %s", got.Safeguards)
	}
}

func TestEncodeResponseWithSafeguardResults(t *testing.T) {
	c := New()
	b, status, err := c.EncodeResponse(&ir.Response{
		Model:   "test-model",
		Content: []ir.ContentBlock{{Type: ir.BlockText, Text: "hi"}},
		SafeguardResults: json.RawMessage(`{"verdict": "allow"}`),
	})
	if err != nil || status != http.StatusOK {
		t.Fatalf("EncodeResponse failed: %v (status %d)", err, status)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	sr, ok := m["safeguard_results"]
	if !ok {
		t.Fatal("expected safeguard_results in response")
	}
	srMap, ok := sr.(map[string]interface{})
	if !ok {
		t.Fatalf("safeguard_results is not a map: %T", sr)
	}
	if srMap["verdict"] != "allow" {
		t.Fatalf("unexpected safeguard_results verdict: %v", srMap["verdict"])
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
	if m["id"] != "msg_xcc" || m["stop_reason"] != "end_turn" {
		t.Fatalf("unexpected defaults: id=%v stop_reason=%v", m["id"], m["stop_reason"])
	}
}

func TestDecodeRequestEmptyToolResultContent(t *testing.T) {
	body := `{
		"model": "claude-sonnet-4-5",
		"messages": [
			{
				"role": "user",
				"content": [
					{"type": "tool_result", "tool_use_id": "call_1", "content": ""}
				]
			}
		]
	}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	c := New()
	got, err := c.DecodeRequest(req, []byte(body))
	if err != nil {
		t.Fatalf("DecodeRequest failed: %v", err)
	}
	if len(got.Messages) != 1 || len(got.Messages[0].Content) != 1 {
		t.Fatalf("unexpected messages: %+v", got.Messages)
	}
	if got.Messages[0].Content[0].Content != "" {
		t.Fatalf("expected empty string tool_result content, got %q", got.Messages[0].Content[0].Content)
	}
}
