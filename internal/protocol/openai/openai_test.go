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

func TestStreamDecoderFiveParallelToolsStreamLive(t *testing.T) {
	c := New()
	dec := c.NewStreamDecoder("fallback-model")

	// Chunk 1 starts 5 parallel tool calls at once.
	chunk1 := `{"id":"c1","model":"m1","choices":[{"delta":{"tool_calls":[` +
		`{"index":0,"id":"call_0","function":{"name":"Read","arguments":"{\"p\":"}},` +
		`{"index":1,"id":"call_1","function":{"name":"Read","arguments":"{\"p\":"}},` +
		`{"index":2,"id":"call_2","function":{"name":"Grep","arguments":"{\"q\":"}},` +
		`{"index":3,"id":"call_3","function":{"name":"Glob","arguments":"{\"g\":"}},` +
		`{"index":4,"id":"call_4","function":{"name":"Bash","arguments":"{\"c\":"}}` +
		`]}}]}`
	evs1, err := dec.Feed(chunk1)
	if err != nil {
		t.Fatalf("Feed chunk1 failed: %v", err)
	}
	// All 5 tool_use blocks must start and emit their first delta immediately (not buffered until Done).
	starts1, deltas1 := 0, 0
	for _, ev := range evs1 {
		if ev.Type == ir.EventContentBlockStart {
			starts1++
		}
		if ev.Type == ir.EventContentBlockDelta {
			deltas1++
		}
	}
	if starts1 != 5 || deltas1 != 5 {
		t.Fatalf("expected 5 live starts and 5 live deltas in chunk1, got starts=%d deltas=%d", starts1, deltas1)
	}

	// Chunk 2 finishes all 5 in interleaved order.
	chunk2 := `{"id":"c1","model":"m1","choices":[{"delta":{"tool_calls":[` +
		`{"index":4,"function":{"arguments":"\"ls\"}"}},` +
		`{"index":2,"function":{"arguments":"\"foo\"}"}},` +
		`{"index":0,"function":{"arguments":"\"a.go\"}"}},` +
		`{"index":3,"function":{"arguments":"\"*.go\"}"}},` +
		`{"index":1,"function":{"arguments":"\"b.go\"}"}}` +
		`]},"finish_reason":"tool_calls"}]}`
	evs2, err := dec.Feed(chunk2)
	if err != nil {
		t.Fatalf("Feed chunk2 failed: %v", err)
	}
	deltas2 := 0
	for _, ev := range evs2 {
		if ev.Type == ir.EventContentBlockDelta {
			deltas2++
		}
	}
	if deltas2 != 5 {
		t.Fatalf("expected 5 live deltas in chunk2, got %d", deltas2)
	}

	doneEvs := dec.Done()
	stops := 0
	for _, ev := range doneEvs {
		if ev.Type == ir.EventContentBlockStop {
			stops++
		}
	}
	if stops != 5 {
		t.Fatalf("expected 5 stops in Done(), got %d", stops)
	}

	all := append(append(evs1, evs2...), doneEvs...)
	argsByIdx := make(map[int]string)
	for _, ev := range all {
		if ev.Type == ir.EventContentBlockDelta {
			argsByIdx[ev.Index] += ev.DeltaJSON
		}
	}
	want := []string{`{"p":"a.go"}`, `{"p":"b.go"}`, `{"q":"foo"}`, `{"g":"*.go"}`, `{"c":"ls"}`}
	for i, w := range want {
		if argsByIdx[i] != w {
			t.Fatalf("tool %d args = %q, want %q", i, argsByIdx[i], w)
		}
	}
}

func TestStreamDecoderSynthesizedIDThenRealIDNotSplit(t *testing.T) {
	c := New()
	dec := c.NewStreamDecoder("fallback-model")

	chunks := []string{
		`{"id":"c1","model":"m1","choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"Bash","arguments":"{\"cmd\":"}}]}}]}`,
		`{"id":"c1","model":"m1","choices":[{"delta":{"tool_calls":[{"index":0,"id":"real_id_1","function":{"arguments":"\"pwd\"}"}}]},"finish_reason":"tool_calls"}]}`,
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

	starts, stops := 0, 0
	var args string
	for _, ev := range all {
		if ev.Type == ir.EventContentBlockStart {
			starts++
		}
		if ev.Type == ir.EventContentBlockStop {
			stops++
		}
		if ev.Type == ir.EventContentBlockDelta {
			args += ev.DeltaJSON
		}
	}
	if starts != 1 || stops != 1 {
		t.Fatalf("expected 1 start and 1 stop (not split), got starts=%d stops=%d", starts, stops)
	}
	if args != `{"cmd":"pwd"}` {
		t.Fatalf("expected %q, got %q", `{"cmd":"pwd"}`, args)
	}
}

func TestEncodeRequestRecursiveSchemaNormalizationAndCache(t *testing.T) {
	c := New()
	rawSchema := json.RawMessage(`{
		"$schema": "http://json-schema.org/draft-07/schema#",
		"type": "object",
		"properties": {
			"nested": {
				"$schema": "http://json-schema.org/draft-07/schema#",
				"type": "object"
			},
			"union": {
				"anyOf": [
					{"type": "object"},
					{"type": "string"}
				]
			}
		},
		"$defs": {
			"Sub": {"type": "object"}
		}
	}`)
	req := &ir.Request{
		Model: "gpt-4.1",
		Tools: []ir.Tool{{Name: "complex", InputSchema: rawSchema}},
		Messages: []ir.Message{
			{Role: "user", Content: []ir.ContentBlock{{Type: ir.BlockText, Text: "hi"}}},
		},
	}

	b1, err := c.EncodeRequest(req)
	if err != nil {
		t.Fatalf("EncodeRequest 1 failed: %v", err)
	}
	if s := string(b1); len(s) == 0 || (func() bool {
		var m map[string]interface{}
		_ = json.Unmarshal(b1, &m)
		tools := m["tools"].([]interface{})
		fn := tools[0].(map[string]interface{})["function"].(map[string]interface{})
		params := fn["parameters"].(map[string]interface{})
		if _, has := params["$schema"]; has {
			return true
		}
		props := params["properties"].(map[string]interface{})
		nested := props["nested"].(map[string]interface{})
		if _, has := nested["$schema"]; has {
			return true
		}
		if _, has := nested["properties"]; !has {
			return true
		}
		anyOf := props["union"].(map[string]interface{})["anyOf"].([]interface{})
		if _, has := anyOf[0].(map[string]interface{})["properties"]; !has {
			return true
		}
		defs := params["$defs"].(map[string]interface{})
		if _, has := defs["Sub"].(map[string]interface{})["properties"]; !has {
			return true
		}
		return false
	})() {
		t.Fatalf("recursive schema normalization failed: %s", b1)
	}

	// Second call should hit schemaCache and produce identical output.
	b2, err := c.EncodeRequest(req)
	if err != nil {
		t.Fatalf("EncodeRequest 2 failed: %v", err)
	}
	if string(b1) != string(b2) {
		t.Fatalf("cached EncodeRequest output mismatch")
	}
}

func TestEncodeRequestPreservesThinkingOnlyAssistantTurn(t *testing.T) {
	c := New()
	req := &ir.Request{
		Model: "gpt-4.1",
		Messages: []ir.Message{
			{Role: "user", Content: []ir.ContentBlock{{Type: ir.BlockText, Text: "q1"}}},
			{Role: "assistant", Content: []ir.ContentBlock{{Type: ir.BlockThinking, Thinking: "hmm"}}},
			{Role: "user", Content: []ir.ContentBlock{{Type: ir.BlockText, Text: "q2"}}},
		},
	}
	b, err := c.EncodeRequest(req)
	if err != nil {
		t.Fatalf("EncodeRequest failed: %v", err)
	}
	var m struct {
		Messages []struct {
			Role string `json:"role"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if len(m.Messages) != 3 || m.Messages[1].Role != "assistant" {
		t.Fatalf("expected 3 messages with assistant turn preserved, got %+v", m.Messages)
	}
}
