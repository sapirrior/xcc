package anthropic

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"xcc/internal/ir"
	"xcc/internal/protocol"
)

// Codec implements protocol.InboundCodec for Anthropic Messages API (/v1/messages).
type Codec struct{}

func New() *Codec { return &Codec{} }

func (c *Codec) Name() string { return "anthropic-messages" }

type apiRequest struct {
	Model         string          `json:"model"`
	System        json.RawMessage `json:"system,omitempty"`
	Messages      []apiMessage    `json:"messages"`
	MaxTokens     int             `json:"max_tokens,omitempty"`
	Temperature   *float64        `json:"temperature,omitempty"`
	TopP          *float64        `json:"top_p,omitempty"`
	StopSequences []string        `json:"stop_sequences,omitempty"`
	Stream        bool            `json:"stream,omitempty"`
	Tools         []apiTool       `json:"tools,omitempty"`
	ToolChoice    json.RawMessage `json:"tool_choice,omitempty"`
	Thinking      *apiThinking    `json:"thinking,omitempty"`
	Safeguards    json.RawMessage `json:"safeguards,omitempty"`
}

type apiThinking struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens,omitempty"`
}

type apiMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type apiContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Thinking  string          `json:"thinking,omitempty"`
	Signature string          `json:"signature,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
	Source    *apiImageSource `json:"source,omitempty"`
}

type apiImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
}

type apiTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

func (c *Codec) DecodeRequest(r *http.Request, body []byte) (*ir.Request, error) {
	var req apiRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, fmt.Errorf("invalid anthropic request: %w", err)
	}

	out := &ir.Request{
		Model:         req.Model,
		System:        parseSystem(req.System),
		MaxTokens:     req.MaxTokens,
		Temperature:   req.Temperature,
		TopP:          req.TopP,
		StopSequences: req.StopSequences,
		Stream:        req.Stream,
		ToolChoice:    req.ToolChoice,
		Safeguards:    req.Safeguards,
	}

	if beta := r.Header.Get("anthropic-beta"); beta != "" {
		out.EnsureProviderOptions("anthropic")["beta"] = beta
	}

	if req.Thinking != nil {
		tc := &ir.ThinkingConfig{BudgetTokens: req.Thinking.BudgetTokens}
		switch req.Thinking.Type {
		case "disabled":
			tc.Level = ir.ThinkingNone
		case "enabled":
			switch {
			case req.Thinking.BudgetTokens >= 16384:
				tc.Level = ir.ThinkingHigh
			case req.Thinking.BudgetTokens >= 4096:
				tc.Level = ir.ThinkingMedium
			case req.Thinking.BudgetTokens > 0:
				tc.Level = ir.ThinkingLow
			default:
				tc.Level = ir.ThinkingMedium
			}
		default:
			tc.Level = ir.ThinkingMedium
		}
		out.Thinking = tc
	}

	for _, t := range req.Tools {
		out.Tools = append(out.Tools, ir.Tool{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: t.InputSchema,
		})
	}

	for _, m := range req.Messages {
		blocks, err := parseContentBlocks(m.Content)
		if err != nil {
			return nil, err
		}
		out.Messages = append(out.Messages, ir.Message{
			Role:    m.Role,
			Content: blocks,
		})
	}

	return out, nil
}

func parseSystem(raw json.RawMessage) string {
	s, _ := parseTextOrBlocks(raw)
	return s
}

func parseTextOrBlocks(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, true
	}
	var blocks []apiContentBlock
	if err := json.Unmarshal(raw, &blocks); err == nil {
		var parts []string
		for _, b := range blocks {
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		return strings.Join(parts, "\n"), true
	}
	return "", false
}

func parseContentBlocks(raw json.RawMessage) ([]ir.ContentBlock, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return []ir.ContentBlock{{Type: ir.BlockText, Text: s}}, nil
	}
	var blocks []apiContentBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, fmt.Errorf("invalid message content: %w", err)
	}
	var out []ir.ContentBlock
	for _, b := range blocks {
		cb := ir.ContentBlock{
			Type:      ir.ContentBlockType(b.Type),
			Text:      b.Text,
			Thinking:  b.Thinking,
			Signature: b.Signature,
			ID:        b.ID,
			Name:      b.Name,
			Input:     b.Input,
			ToolUseID: b.ToolUseID,
			IsError:   b.IsError,
		}
		if b.Type == string(ir.BlockToolResult) && len(b.Content) > 0 {
			if text, ok := parseTextOrBlocks(b.Content); ok {
				cb.Content = text
			} else {
				cb.Content = string(b.Content)
			}
		}
		if b.Source != nil {
			cb.MediaType = b.Source.MediaType
			if b.Source.Type == "url" {
				cb.Data = b.Source.URL
				cb.IsURL = true
			} else {
				cb.Data = b.Source.Data
			}
		}
		out = append(out, cb)
	}
	return out, nil
}

func (c *Codec) EncodeResponse(resp *ir.Response) ([]byte, int, error) {
	var content []apiContentBlock
	for _, b := range resp.Content {
		switch b.Type {
		case ir.BlockText:
			content = append(content, apiContentBlock{Type: "text", Text: b.Text})
		case ir.BlockThinking:
			content = append(content, apiContentBlock{Type: "thinking", Thinking: b.Thinking, Signature: b.Signature})
		case ir.BlockToolUse:
			input := b.Input
			if len(input) == 0 {
				input = json.RawMessage(`{}`)
			}
			content = append(content, apiContentBlock{Type: "tool_use", ID: b.ID, Name: b.Name, Input: input})
		}
	}
	if content == nil {
		content = []apiContentBlock{}
	}
	id := resp.ID
	if id == "" {
		id = "msg_xcc"
	}
	stopReason := resp.StopReason
	if stopReason == "" {
		stopReason = "end_turn"
	}

	payload := map[string]interface{}{
		"id":            id,
		"type":          "message",
		"role":          "assistant",
		"model":         resp.Model,
		"content":       content,
		"stop_reason":   stopReason,
		"stop_sequence": nil,
		"usage": map[string]int{
			"input_tokens":  resp.Usage.InputTokens,
			"output_tokens": resp.Usage.OutputTokens,
		},
	}
	if len(resp.SafeguardResults) > 0 {
		payload["safeguard_results"] = resp.SafeguardResults
	}
	data, err := json.Marshal(payload)
	return data, http.StatusOK, err
}

func (c *Codec) EncodeStreamEvent(ev *ir.StreamEvent) [][]byte {
	var out [][]byte
	emit := func(name string, payload interface{}) {
		b, err := json.Marshal(payload)
		if err != nil {
			return
		}
		frame := fmt.Sprintf("event: %s\ndata: %s\n\n", name, string(b))
		out = append(out, []byte(frame))
	}

	switch ev.Type {
	case ir.EventMessageStart:
		id := ev.MessageID
		if id == "" {
			id = "msg_xcc"
		}
		emit("message_start", map[string]interface{}{
			"type": "message_start",
			"message": map[string]interface{}{
				"id":            id,
				"type":          "message",
				"role":          "assistant",
				"content":       []interface{}{},
				"model":         ev.Model,
				"stop_reason":   nil,
				"stop_sequence": nil,
				"usage":         map[string]int{"input_tokens": 0, "output_tokens": 0},
			},
		})
	case ir.EventContentBlockStart:
		var cb interface{}
		if ev.Block != nil {
			switch ev.Block.Type {
			case ir.BlockThinking:
				cb = map[string]interface{}{"type": "thinking", "thinking": ""}
			case ir.BlockToolUse:
				cb = map[string]interface{}{"type": "tool_use", "id": ev.Block.ID, "name": ev.Block.Name, "input": map[string]interface{}{}}
			default:
				cb = map[string]interface{}{"type": "text", "text": ""}
			}
		}
		emit("content_block_start", map[string]interface{}{
			"type":          "content_block_start",
			"index":         ev.Index,
			"content_block": cb,
		})
	case ir.EventContentBlockDelta:
		var delta interface{}
		switch {
		case ev.DeltaThink != "":
			delta = map[string]interface{}{"type": "thinking_delta", "thinking": ev.DeltaThink}
		case ev.DeltaJSON != "":
			delta = map[string]interface{}{"type": "input_json_delta", "partial_json": ev.DeltaJSON}
		default:
			delta = map[string]interface{}{"type": "text_delta", "text": ev.DeltaText}
		}
		emit("content_block_delta", map[string]interface{}{
			"type":  "content_block_delta",
			"index": ev.Index,
			"delta": delta,
		})
	case ir.EventContentBlockStop:
		emit("content_block_stop", map[string]interface{}{
			"type":  "content_block_stop",
			"index": ev.Index,
		})
	case ir.EventMessageDelta:
		usage := map[string]int{"output_tokens": 0}
		if ev.Usage != nil {
			usage["output_tokens"] = ev.Usage.OutputTokens
		}
		var sr interface{}
		if ev.StopReason != "" {
			sr = ev.StopReason
		}
		delta := map[string]interface{}{"stop_reason": sr, "stop_sequence": nil}
		if len(ev.SafeguardResults) > 0 {
			delta["safeguard_results"] = ev.SafeguardResults
		}
		emit("message_delta", map[string]interface{}{
			"type":  "message_delta",
			"delta": delta,
			"usage": usage,
		})
	case ir.EventMessageStop:
		emit("message_stop", map[string]interface{}{"type": "message_stop"})
	case ir.EventError:
		emit("error", map[string]interface{}{
			"type":  "error",
			"error": map[string]string{"type": "api_error", "message": ev.ErrorMessage},
		})
	}
	return out
}

func (c *Codec) EncodeError(status int, message string) []byte {
	b, _ := json.Marshal(map[string]interface{}{
		"type": "error",
		"error": map[string]interface{}{
			"type":    "api_error",
			"message": message,
		},
	})
	return b
}

func (c *Codec) EncodeModelsList(models []protocol.ModelInfo) ([]byte, error) {
	type antModel struct {
		Type        string `json:"type"`
		ID          string `json:"id"`
		DisplayName string `json:"display_name"`
	}
	data := make([]antModel, 0, len(models))
	for _, m := range models {
		name := m.DisplayName
		if name == "" {
			name = m.ID
		}
		data = append(data, antModel{Type: "model", ID: m.ID, DisplayName: name})
	}
	resp := map[string]interface{}{
		"data":     data,
		"has_more": false,
	}
	if len(data) > 0 {
		resp["first_id"] = data[0].ID
		resp["last_id"] = data[len(data)-1].ID
	}
	return json.Marshal(resp)
}
