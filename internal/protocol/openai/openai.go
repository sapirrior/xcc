package openai

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"xcc/internal/ir"
	"xcc/internal/protocol"
)

const maxSchemaCacheEntries = 512

// Codec implements protocol.OutboundCodec for OpenAI Chat Completions API.
type Codec struct {
	schemaMu    sync.RWMutex
	schemaCache map[string]json.RawMessage
}

func New() *Codec {
	return &Codec{
		schemaCache: make(map[string]json.RawMessage),
	}
}

func (c *Codec) Name() string { return "openai-completions" }

func (c *Codec) EndpointPath(baseURL string, _ *ir.Request) string {
	base := strings.TrimRight(baseURL, "/")
	if strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	if strings.HasSuffix(base, "/v1") || strings.HasSuffix(base, "/v2") {
		return base + "/chat/completions"
	}
	return base + "/v1/chat/completions"
}

func (c *Codec) ModelsPath(baseURL string) string {
	base := strings.TrimRight(baseURL, "/")
	if strings.HasSuffix(base, "/v1") || strings.HasSuffix(base, "/v2") {
		return base + "/models"
	}
	return base + "/v1/models"
}

func (c *Codec) DecodeModelsList(body []byte) ([]protocol.ModelInfo, error) {
	var oai struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &oai); err != nil {
		return nil, fmt.Errorf("invalid openai models response: %w", err)
	}
	out := make([]protocol.ModelInfo, 0, len(oai.Data))
	for _, m := range oai.Data {
		out = append(out, protocol.ModelInfo{ID: m.ID, DisplayName: m.ID})
	}
	return out, nil
}

func (c *Codec) ApplyAuth(h http.Header, apiKey string, _ *ir.Request) {
	if apiKey != "" {
		h.Set("Authorization", "Bearer "+apiKey)
	}
}

type chatMessage struct {
	Role       string      `json:"role"`
	Content    interface{} `json:"content,omitempty"`
	ToolCalls  []toolCall  `json:"tool_calls,omitempty"`
	ToolCallID string      `json:"tool_call_id,omitempty"`
}

type toolCall struct {
	Index    int          `json:"index,omitempty"`
	ID       string       `json:"id,omitempty"`
	Type     string       `json:"type,omitempty"`
	Function functionCall `json:"function"`
}

type functionCall struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

type chatTool struct {
	Type     string      `json:"type"`
	Function chatToolDef `json:"function"`
}

type chatToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
}

func (c *Codec) EncodeRequest(req *ir.Request) ([]byte, error) {
	var msgs []chatMessage
	if req.System != "" {
		msgs = append(msgs, chatMessage{Role: "system", Content: req.System})
	}

	for _, m := range req.Messages {
		msgs = append(msgs, translateMessage(m)...)
	}

	payload := map[string]interface{}{
		"model":    req.Model,
		"messages": msgs,
		"stream":   req.Stream,
	}
	if req.Stream {
		payload["stream_options"] = map[string]bool{"include_usage": true}
	}
	if req.MaxTokens > 0 {
		payload["max_tokens"] = req.MaxTokens
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		payload["top_p"] = *req.TopP
	}
	if len(req.StopSequences) > 0 {
		payload["stop"] = req.StopSequences
	}
	if len(req.Tools) > 0 {
		var tools []chatTool
		for _, t := range req.Tools {
			params := c.normalizeSchema(t.InputSchema)
			tools = append(tools, chatTool{
				Type: "function",
				Function: chatToolDef{
					Name:        t.Name,
					Description: t.Description,
					Parameters:  params,
				},
			})
		}
		payload["tools"] = tools
	}
	if tc := translateToolChoice(req.ToolChoice); tc != nil {
		payload["tool_choice"] = tc
	}
	if req.Thinking != nil {
		if effort := mapThinkingLevel(req.Thinking.Level); effort != "" {
			payload["reasoning_effort"] = effort
		}
	}
	if opts, ok := req.ProviderOptions["openai"]; ok {
		if raw, ok := opts["reasoning_effort"]; ok {
			payload["reasoning_effort"] = raw
		}
	}

	// safeguards is an Anthropic-specific auto-mode field. OpenAI-compatible
	// upstreams do not understand it and will reject the request with 400.
	// It is intentionally NOT forwarded to the upstream.

	return json.Marshal(payload)
}

func (c *Codec) normalizeSchema(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	key := string(raw)
	c.schemaMu.RLock()
	if cached, ok := c.schemaCache[key]; ok {
		c.schemaMu.RUnlock()
		return cached
	}
	c.schemaMu.RUnlock()

	normalized := protocol.NormalizeSchema(raw, false)

	c.schemaMu.Lock()
	if c.schemaCache == nil {
		c.schemaCache = make(map[string]json.RawMessage)
	}
	if len(c.schemaCache) < maxSchemaCacheEntries {
		c.schemaCache[key] = normalized
	}
	c.schemaMu.Unlock()
	return normalized
}

func translateToolChoice(raw json.RawMessage) interface{} {
	if len(raw) == 0 {
		return nil
	}
	var tc struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &tc); err != nil {
		return nil
	}
	switch tc.Type {
	case "auto":
		return "auto"
	case "any":
		return "required"
	case "none":
		return "none"
	case "tool":
		if tc.Name != "" {
			return map[string]interface{}{
				"type":     "function",
				"function": map[string]string{"name": tc.Name},
			}
		}
	}
	return nil
}

func mapThinkingLevel(level ir.ThinkingLevel) string {
	switch level {
	case ir.ThinkingMinimal:
		return "minimal"
	case ir.ThinkingLow:
		return "low"
	case ir.ThinkingMedium:
		return "medium"
	case ir.ThinkingHigh, ir.ThinkingXHigh:
		return "high"
	default:
		return ""
	}
}

func translateMessage(m ir.Message) []chatMessage {
	var out []chatMessage
	if m.Role == "user" {
		var parts []interface{}
		flushParts := func() {
			if len(parts) == 0 {
				return
			}
			// Collapse to plain string if all parts are text.
			allText := true
			var texts []string
			for _, p := range parts {
				pm, ok := p.(map[string]interface{})
				if !ok || pm["type"] != "text" {
					allText = false
					break
				}
				texts = append(texts, pm["text"].(string))
			}
			if allText {
				out = append(out, chatMessage{Role: "user", Content: strings.Join(texts, "\n")})
			} else {
				out = append(out, chatMessage{Role: "user", Content: parts})
			}
			parts = nil
		}

		for _, b := range m.Content {
			switch b.Type {
			case ir.BlockText:
				if b.Text != "" {
					parts = append(parts, map[string]interface{}{"type": "text", "text": b.Text})
				}
			case ir.BlockImage:
				url := b.Data
				if !b.IsURL && b.MediaType != "" {
					url = fmt.Sprintf("data:%s;base64,%s", b.MediaType, b.Data)
				}
				if url != "" {
					parts = append(parts, map[string]interface{}{
						"type":      "image_url",
						"image_url": map[string]string{"url": url},
					})
				}
			case ir.BlockToolResult:
				flushParts()
				var content interface{} = b.Content
				if b.Content == "" {
					// Preserve `"content": ""` instead of omitting it via omitempty.
					content = json.RawMessage(`""`)
				}
				out = append(out, chatMessage{
					Role:       "tool",
					ToolCallID: b.ToolUseID,
					Content:    content,
				})
			}
		}
		flushParts()
		return out
	}

	// assistant
	var textParts []string
	var tcs []toolCall
	for _, b := range m.Content {
		switch b.Type {
		case ir.BlockText:
			if b.Text != "" {
				textParts = append(textParts, b.Text)
			}
		case ir.BlockToolUse:
			args := "{}"
			if len(b.Input) > 0 {
				args = string(b.Input)
			}
			tcs = append(tcs, toolCall{
				ID:   b.ID,
				Type: "function",
				Function: functionCall{
					Name:      b.Name,
					Arguments: args,
				},
			})
		}
	}
	msg := chatMessage{Role: "assistant"}
	if len(textParts) > 0 {
		msg.Content = strings.Join(textParts, "\n")
	}
	if len(tcs) > 0 {
		msg.ToolCalls = tcs
	}
	if msg.Content == nil && len(msg.ToolCalls) == 0 {
		// Preserve assistant turn (e.g. thinking-only turn) so role alternation holds.
		msg.Content = json.RawMessage(`""`)
	}
	out = append(out, msg)
	return out
}

type chatResponse struct {
	ID               string          `json:"id"`
	Model            string          `json:"model"`
	SafeguardResults json.RawMessage `json:"safeguard_results,omitempty"`
	Choices          []struct {
		Message struct {
			Content          string     `json:"content"`
			ReasoningContent string     `json:"reasoning_content"`
			ToolCalls        []toolCall `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
}

func (c *Codec) DecodeResponse(body []byte, fallbackModel string) (*ir.Response, error) {
	var resp chatResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("invalid openai response: %w", err)
	}
	model := resp.Model
	if model == "" {
		model = fallbackModel
	}
	out := &ir.Response{
		ID:               resp.ID,
		Model:            model,
		SafeguardResults: resp.SafeguardResults,
		Usage: ir.Usage{
			InputTokens:  resp.Usage.PromptTokens,
			OutputTokens: resp.Usage.CompletionTokens,
		},
	}
	if len(resp.Choices) > 0 {
		ch := resp.Choices[0]
		if ch.Message.ReasoningContent != "" {
			out.Content = append(out.Content, ir.ContentBlock{
				Type:     ir.BlockThinking,
				Thinking: ch.Message.ReasoningContent,
			})
		}
		if ch.Message.Content != "" {
			out.Content = append(out.Content, ir.ContentBlock{
				Type: ir.BlockText,
				Text: ch.Message.Content,
			})
		}
		for _, tc := range ch.Message.ToolCalls {
			out.Content = append(out.Content, ir.ContentBlock{
				Type:  ir.BlockToolUse,
				ID:    tc.ID,
				Name:  tc.Function.Name,
				Input: json.RawMessage(tc.Function.Arguments),
			})
		}
		out.StopReason = mapStopReason(ch.FinishReason)
		if len(ch.Message.ToolCalls) > 0 && (out.StopReason == "" || out.StopReason == "end_turn") {
			out.StopReason = "tool_use"
		}
	}
	return out, nil
}

func mapStopReason(reason string) string {
	switch reason {
	case "stop":
		return "end_turn"
	case "length":
		return "max_tokens"
	case "tool_calls":
		return "tool_use"
	default:
		return reason
	}
}

func (c *Codec) NewStreamDecoder(fallbackModel string) protocol.StreamDecoder {
	return &streamDecoder{fallbackModel: fallbackModel}
}

type blockKind int

const (
	blockNone blockKind = iota
	blockThinking
	blockText
	blockTool
)

type openToolBlock struct {
	blockIndex    int
	id            string
	synthesizedID bool
	name          string
	closed        bool
}

type streamDecoder struct {
	fallbackModel    string
	messageStarted   bool
	activeBlock      blockKind
	activeIndex      int
	nextIndex        int
	hasToolCalls     bool
	openTools        map[int]*openToolBlock
	openToolList     []*openToolBlock
	stopReason       string
	usage            ir.Usage
	safeguardResults json.RawMessage
	safeguardSeen    bool
}

type streamChunk struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Choices []struct {
		Delta struct {
			Content          string     `json:"content"`
			ReasoningContent string     `json:"reasoning_content"`
			ToolCalls        []toolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	SafeguardResults json.RawMessage `json:"safeguard_results,omitempty"`
	Error            *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (s *streamDecoder) Feed(data string) ([]*ir.StreamEvent, error) {
	var chunk streamChunk
	if err := json.Unmarshal([]byte(data), &chunk); err != nil {
		return nil, err
	}
	if chunk.Error != nil {
		return []*ir.StreamEvent{{
			Type:         ir.EventError,
			ErrorMessage: chunk.Error.Message,
		}}, nil
	}

	var events []*ir.StreamEvent
	if !s.messageStarted {
		s.messageStarted = true
		model := chunk.Model
		if model == "" {
			model = s.fallbackModel
		}
		events = append(events, &ir.StreamEvent{
			Type:      ir.EventMessageStart,
			MessageID: chunk.ID,
			Model:     model,
		})
	}

	if chunk.Usage != nil {
		s.usage = ir.Usage{
			InputTokens:  chunk.Usage.PromptTokens,
			OutputTokens: chunk.Usage.CompletionTokens,
		}
	}
	if chunk.SafeguardResults != nil && !s.safeguardSeen {
		s.safeguardResults = chunk.SafeguardResults
		s.safeguardSeen = true
	}

	if len(chunk.Choices) == 0 {
		return events, nil
	}
	ch := chunk.Choices[0]
	if ch.FinishReason != "" {
		s.stopReason = mapStopReason(ch.FinishReason)
	}

	if ch.Delta.ReasoningContent != "" {
		events = append(events, s.ensureBlock(blockThinking, "", "")...)
		events = append(events, &ir.StreamEvent{
			Type:       ir.EventContentBlockDelta,
			Index:      s.activeIndex,
			DeltaThink: ch.Delta.ReasoningContent,
		})
	}

	if ch.Delta.Content != "" {
		events = append(events, s.ensureBlock(blockText, "", "")...)
		events = append(events, &ir.StreamEvent{
			Type:      ir.EventContentBlockDelta,
			Index:     s.activeIndex,
			DeltaText: ch.Delta.Content,
		})
	}

	for _, tc := range ch.Delta.ToolCalls {
		events = append(events, s.handleToolDelta(tc)...)
	}

	return events, nil
}

func (s *streamDecoder) handleToolDelta(tc toolCall) []*ir.StreamEvent {
	var events []*ir.StreamEvent
	// Close any active non-tool block (thinking/text) before emitting tool events.
	if s.activeBlock != blockNone && s.activeBlock != blockTool {
		events = append(events, &ir.StreamEvent{
			Type:  ir.EventContentBlockStop,
			Index: s.activeIndex,
		})
		s.activeBlock = blockNone
	}

	if s.openTools == nil {
		s.openTools = make(map[int]*openToolBlock)
	}

	ot, exists := s.openTools[tc.Index]
	if !exists || ot.closed {
		id := tc.ID
		synth := false
		if id == "" {
			id = fmt.Sprintf("call_%d", tc.Index)
			synth = true
		}
		ot = &openToolBlock{
			blockIndex:    s.nextIndex,
			id:            id,
			synthesizedID: synth,
			name:          tc.Function.Name,
		}
		s.nextIndex++
		s.openTools[tc.Index] = ot
		s.openToolList = append(s.openToolList, ot)
		s.hasToolCalls = true

		events = append(events, &ir.StreamEvent{
			Type:  ir.EventContentBlockStart,
			Index: ot.blockIndex,
			Block: &ir.ContentBlock{Type: ir.BlockToolUse, ID: ot.id, Name: ot.name},
		})
	} else if tc.ID != "" && tc.ID != ot.id {
		if ot.synthesizedID {
			// Real ID arrived on a subsequent chunk for the same tool call.
			ot.id = tc.ID
			ot.synthesizedID = false
		} else {
			// Sequential tool call reusing the same tc.Index: close old, start new.
			ot.closed = true
			events = append(events, &ir.StreamEvent{
				Type:  ir.EventContentBlockStop,
				Index: ot.blockIndex,
			})
			ot = &openToolBlock{
				blockIndex: s.nextIndex,
				id:         tc.ID,
				name:       tc.Function.Name,
			}
			s.nextIndex++
			s.openTools[tc.Index] = ot
			s.openToolList = append(s.openToolList, ot)
			s.hasToolCalls = true

			events = append(events, &ir.StreamEvent{
				Type:  ir.EventContentBlockStart,
				Index: ot.blockIndex,
				Block: &ir.ContentBlock{Type: ir.BlockToolUse, ID: ot.id, Name: ot.name},
			})
		}
	}

	if tc.Function.Arguments != "" {
		events = append(events, &ir.StreamEvent{
			Type:      ir.EventContentBlockDelta,
			Index:     ot.blockIndex,
			DeltaJSON: tc.Function.Arguments,
		})
	}
	return events
}

func (s *streamDecoder) ensureBlock(kind blockKind, toolID, toolName string) []*ir.StreamEvent {
	if s.activeBlock == kind {
		return nil
	}
	var events []*ir.StreamEvent
	if s.activeBlock != blockNone {
		events = append(events, &ir.StreamEvent{
			Type:  ir.EventContentBlockStop,
			Index: s.activeIndex,
		})
	}
	s.activeIndex = s.nextIndex
	s.nextIndex++
	s.activeBlock = kind

	var blk *ir.ContentBlock
	switch kind {
	case blockThinking:
		blk = &ir.ContentBlock{Type: ir.BlockThinking}
	case blockText:
		blk = &ir.ContentBlock{Type: ir.BlockText}
	}
	events = append(events, &ir.StreamEvent{
		Type:  ir.EventContentBlockStart,
		Index: s.activeIndex,
		Block: blk,
	})
	return events
}

func (s *streamDecoder) Finished() bool {
	return s.stopReason != ""
}

func (s *streamDecoder) Done() []*ir.StreamEvent {
	var events []*ir.StreamEvent
	if s.activeBlock != blockNone {
		events = append(events, &ir.StreamEvent{
			Type:  ir.EventContentBlockStop,
			Index: s.activeIndex,
		})
		s.activeBlock = blockNone
	}
	for _, ot := range s.openToolList {
		if !ot.closed {
			ot.closed = true
			events = append(events, &ir.StreamEvent{
				Type:  ir.EventContentBlockStop,
				Index: ot.blockIndex,
			})
		}
	}
	s.openTools = nil
	s.openToolList = nil

	if s.messageStarted {
		sr := s.stopReason
		if sr == "" {
			sr = "end_turn"
		}
		if s.hasToolCalls && sr == "end_turn" {
			sr = "tool_use"
		}
		events = append(events, &ir.StreamEvent{
			Type:             ir.EventMessageDelta,
			StopReason:       sr,
			Usage:            &s.usage,
			SafeguardResults: s.safeguardResults,
		})
		events = append(events, &ir.StreamEvent{
			Type: ir.EventMessageStop,
		})
	}
	return events
}
