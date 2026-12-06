package openai

import (
	"encoding/json"
	"testing"

	"xcc/internal/ir"
)

func TestEncodeRequest(t *testing.T) {
	c := New()
	req := &ir.Request{
		Model:      "gpt-4.1",
		System:     "sys",
		Stream:     true,
		ToolChoice: json.RawMessage(`{"type":"tool","name":"get_weather"}`),
		Thinking:   &ir.ThinkingConfig{Level: ir.ThinkingHigh},
		Messages: []ir.Message{
			{
				Role: "user",
				Content: []ir.ContentBlock{
					{Type: ir.BlockText, Text: "check"},
					{Type: ir.BlockImage, MediaType: "image/png", Data: "AAAA"},
				},
			},
		},
	}

	b, err := c.EncodeRequest(req)
	if err != nil {
		t.Fatalf("EncodeRequest failed: %v", err)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if m["reasoning_effort"] != "high" {
		t.Fatalf("expected reasoning_effort=high, got %v", m["reasoning_effort"])
	}
	tc, ok := m["tool_choice"].(map[string]interface{})
	if !ok || tc["type"] != "function" {
		t.Fatalf("unexpected tool_choice: %v", m["tool_choice"])
	}
}

func TestEncodeRequestStripsSafeguards(t *testing.T) {
	// safeguards is Anthropic-specific. OpenAI-compatible upstreams reject it,
	// so it must NOT be forwarded in the upstream request.
	c := New()
	req := &ir.Request{
		Model:      "gpt-4.1",
		Safeguards: json.RawMessage(`{"categories": ["jailbreak"]}`),
		Messages: []ir.Message{
			{Role: "user", Content: []ir.ContentBlock{{Type: ir.BlockText, Text: "hi"}}},
		},
	}

	b, err := c.EncodeRequest(req)
	if err != nil {
		t.Fatalf("EncodeRequest failed: %v", err)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if _, ok := m["safeguards"]; ok {
		t.Fatal("expected safeguards NOT in upstream request")
	}
}

func TestDecodeResponseWithSafeguardResults(t *testing.T) {
	c := New()
	body := []byte(`{
		"id": "chatcmpl-123",
		"model": "gpt-4.1",
		"safeguard_results": {"verdict": "allow"},
		"choices": [
			{"message": {"content": "hello"}, "finish_reason": "stop"}
		]
	}`)
	resp, err := c.DecodeResponse(body, "fallback-model")
	if err != nil {
		t.Fatalf("DecodeResponse failed: %v", err)
	}
	if string(resp.SafeguardResults) != `{"verdict": "allow"}` {
		t.Fatalf("expected safeguard_results passed through, got %s", resp.SafeguardResults)
	}
}

func TestStreamDecoderTransitions(t *testing.T) {
	c := New()
	dec := c.NewStreamDecoder("fallback-model")

	chunks := []string{
		`{"id":"c1","model":"m1","choices":[{"delta":{"reasoning_content":"hmm"}}]}`,
		`{"id":"c1","model":"m1","choices":[{"delta":{"content":"hi"}}]}`,
		`{"id":"c1","model":"m1","choices":[{"delta":{"tool_calls":[{"id":"call_1","function":{"name":"read","arguments":"{\"a\":"}}]}}]}`,
		`{"id":"c1","model":"m1","choices":[{"delta":{"tool_calls":[{"function":{"arguments":"1}"}}]},"finish_reason":"tool_calls"}]}`,
	}

	var all []*ir.StreamEvent
	for _, ch := range chunks {
		evs, err := dec.Feed(ch)
		if err != nil {
			t.Fatalf("Feed failed: %v", err)
		}
		all = append(all, evs...)
	}
	all = append(all, dec.Done()...)

	// Verify balanced start/stop and message_stop at the end.
	starts, stops := 0, 0
	for _, ev := range all {
		if ev.Type == ir.EventContentBlockStart {
			starts++
		}
		if ev.Type == ir.EventContentBlockStop {
			stops++
		}
	}
	if starts != 3 || stops != 3 {
		t.Fatalf("expected 3 starts and 3 stops, got starts=%d stops=%d", starts, stops)
	}
	if all[len(all)-1].Type != ir.EventMessageStop {
		t.Fatalf("expected final EventMessageStop, got %s", all[len(all)-1].Type)
	}
}

func TestStreamDecoderToolCallWithoutIDAndStopReasonOverride(t *testing.T) {
	c := New()
	dec := c.NewStreamDecoder("fallback-model")

	chunks := []string{
		`{"id":"c1","model":"m1","choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"Bash","arguments":"{\"cmd\":"}}]}}]}`,
		`{"id":"c1","model":"m1","choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"ls\"}"}}]},"finish_reason":"stop"}]}`,
	}

	var all []*ir.StreamEvent
	for _, ch := range chunks {
		evs, err := dec.Feed(ch)
		if err != nil {
			t.Fatalf("Feed failed: %v", err)
		}
		all = append(all, evs...)
	}
	all = append(all, dec.Done()...)

	var gotToolStart bool
	var gotJSON string
	var gotStopReason string
	for _, ev := range all {
		if ev.Type == ir.EventContentBlockStart && ev.Block != nil && ev.Block.Type == ir.BlockToolUse {
			gotToolStart = true
			if ev.Block.ID == "" || ev.Block.Name != "Bash" {
				t.Fatalf("unexpected tool block start: %+v", ev.Block)
			}
		}
		if ev.Type == ir.EventContentBlockDelta {
			gotJSON += ev.DeltaJSON
		}
		if ev.Type == ir.EventMessageDelta {
			gotStopReason = ev.StopReason
		}
	}
	if !gotToolStart {
		t.Fatal("expected EventContentBlockStart for tool_use even when tc.ID is empty")
	}
	if gotJSON != `{"cmd":"ls"}` {
		t.Fatalf("expected %q, got %q", `{"cmd":"ls"}`, gotJSON)
	}
	if gotStopReason != "tool_use" {
		t.Fatalf("expected stop_reason=tool_use when tool_calls emitted, got %q", gotStopReason)
	}
}

func TestStreamDecoderParallelInterleavedToolCalls(t *testing.T) {
	c := New()
	dec := c.NewStreamDecoder("fallback-model")

	chunks := []string{
		`{"id":"c1","model":"m1","choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_0","function":{"name":"Read","arguments":"{\"path\":"}},{"index":1,"id":"call_1","function":{"name":"Glob","arguments":"{\"pattern\":"}}]}}]}`,
		`{"id":"c1","model":"m1","choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"a.go\"}"}},{"index":1,"function":{"arguments":"\"*.go\"}"}}]},"finish_reason":"tool_calls"}]}`,
	}

	var all []*ir.StreamEvent
	for _, ch := range chunks {
		evs, err := dec.Feed(ch)
		if err != nil {
			t.Fatalf("Feed failed: %v", err)
		}
		all = append(all, evs...)
	}
	all = append(all, dec.Done()...)

	argsByIdx := make(map[int]string)
	namesByIdx := make(map[int]string)
	starts, stops := 0, 0
	for _, ev := range all {
		switch ev.Type {
		case ir.EventContentBlockStart:
			starts++
			if ev.Block != nil {
				namesByIdx[ev.Index] = ev.Block.Name
			}
		case ir.EventContentBlockDelta:
			argsByIdx[ev.Index] += ev.DeltaJSON
		case ir.EventContentBlockStop:
			stops++
		}
	}
	if starts != 2 || stops != 2 {
		t.Fatalf("expected 2 starts and 2 stops, got starts=%d stops=%d", starts, stops)
	}
	if namesByIdx[0] != "Read" || argsByIdx[0] != `{"path":"a.go"}` {
		t.Fatalf("tool 0 corrupted: name=%q args=%q", namesByIdx[0], argsByIdx[0])
	}
	if namesByIdx[1] != "Glob" || argsByIdx[1] != `{"pattern":"*.go"}` {
		t.Fatalf("tool 1 corrupted: name=%q args=%q", namesByIdx[1], argsByIdx[1])
	}
}

func TestEncodeRequestPreservesEmptyToolResultContent(t *testing.T) {
	c := New()
	req := &ir.Request{
		Model: "gpt-4.1",
		Messages: []ir.Message{
			{
				Role: "user",
				Content: []ir.ContentBlock{
					{Type: ir.BlockToolResult, ToolUseID: "call_1", Content: ""},
				},
			},
		},
	}
	b, err := c.EncodeRequest(req)
	if err != nil {
		t.Fatalf("EncodeRequest failed: %v", err)
	}
	var m struct {
		Messages []map[string]interface{} `json:"messages"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if len(m.Messages) != 1 {
		t.Fatalf("expected 1 message, got %d", len(m.Messages))
	}
	val, ok := m.Messages[0]["content"]
	if !ok || val != "" {
		t.Fatalf("expected content=\"\" in tool message, got ok=%v val=%#v", ok, val)
	}
}
