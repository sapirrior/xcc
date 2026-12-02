package openai

import (
	"encoding/json"
	"testing"

	"duet/internal/ir"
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
