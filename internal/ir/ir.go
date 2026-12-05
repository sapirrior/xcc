package ir

import "encoding/json"

// ThinkingLevel represents normalized reasoning effort across providers.
type ThinkingLevel string

const (
	ThinkingNone    ThinkingLevel = "none"
	ThinkingMinimal ThinkingLevel = "minimal"
	ThinkingLow     ThinkingLevel = "low"
	ThinkingMedium  ThinkingLevel = "medium"
	ThinkingHigh    ThinkingLevel = "high"
	ThinkingXHigh   ThinkingLevel = "xhigh"
	ThinkingMax     ThinkingLevel = "max"
)

// ThinkingConfig holds normalized reasoning settings.
type ThinkingConfig struct {
	Level        ThinkingLevel `json:"level,omitempty"`
	BudgetTokens int           `json:"budget_tokens,omitempty"`
}

// ContentBlockType identifies a typed content part in a message.
type ContentBlockType string

const (
	BlockText       ContentBlockType = "text"
	BlockThinking   ContentBlockType = "thinking"
	BlockToolUse    ContentBlockType = "tool_use"
	BlockToolResult ContentBlockType = "tool_result"
	BlockImage      ContentBlockType = "image"
)

// ContentBlock is an Anthropic-style typed content part.
type ContentBlock struct {
	Type ContentBlockType `json:"type"`

	// Text block
	Text string `json:"text,omitempty"`

	// Thinking block
	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"signature,omitempty"`

	// ToolUse block
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`

	// ToolResult block
	ToolUseID string `json:"tool_use_id,omitempty"`
	ToolName  string `json:"tool_name,omitempty"`
	Content   string `json:"content,omitempty"`
	IsError   bool   `json:"is_error,omitempty"`

	// Image block
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"` // base64 or URL
	IsURL     bool   `json:"is_url,omitempty"`
}

// Message represents a single conversation turn.
type Message struct {
	Role    string         `json:"role"` // "user", "assistant"
	Content []ContentBlock `json:"content"`
}

// Tool defines a callable function/tool.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

// Request is the canonical intermediate representation of an LLM request.
type Request struct {
	Model           string                            `json:"model"`
	System          string                            `json:"system,omitempty"`
	Messages        []Message                         `json:"messages"`
	MaxTokens       int                               `json:"max_tokens,omitempty"`
	Temperature     *float64                          `json:"temperature,omitempty"`
	TopP            *float64                          `json:"top_p,omitempty"`
	TopK            *int                              `json:"top_k,omitempty"`
	StopSequences   []string                          `json:"stop_sequences,omitempty"`
	Stream          bool                              `json:"stream,omitempty"`
	Tools           []Tool                            `json:"tools,omitempty"`
	ToolChoice      json.RawMessage                   `json:"tool_choice,omitempty"`
	Thinking        *ThinkingConfig                   `json:"thinking,omitempty"`
	Safeguards      json.RawMessage                   `json:"safeguards,omitempty"`
	ProviderOptions map[string]map[string]interface{} `json:"provider_options,omitempty"`
}

// EnsureProviderOptions initializes the provider namespace map if needed.
func (r *Request) EnsureProviderOptions(provider string) map[string]interface{} {
	if r.ProviderOptions == nil {
		r.ProviderOptions = make(map[string]map[string]interface{})
	}
	if r.ProviderOptions[provider] == nil {
		r.ProviderOptions[provider] = make(map[string]interface{})
	}
	return r.ProviderOptions[provider]
}

// Usage tracks token consumption.
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

// Response is the canonical intermediate representation of a non-streaming LLM response.
type Response struct {
	ID             string         `json:"id"`
	Model          string         `json:"model"`
	Content        []ContentBlock `json:"content"`
	StopReason     string         `json:"stop_reason,omitempty"` // "end_turn", "max_tokens", "tool_use", "stop_sequence"
	SafeguardResults json.RawMessage `json:"safeguard_results,omitempty"`
	Usage          Usage          `json:"usage"`
}

// StreamEventType identifies canonical streaming events.
type StreamEventType string

const (
	EventMessageStart      StreamEventType = "message_start"
	EventContentBlockStart StreamEventType = "content_block_start"
	EventContentBlockDelta StreamEventType = "content_block_delta"
	EventContentBlockStop  StreamEventType = "content_block_stop"
	EventMessageDelta      StreamEventType = "message_delta"
	EventMessageStop       StreamEventType = "message_stop"
	EventError             StreamEventType = "error"
)

// StreamEvent is a canonical streaming event emitted by outbound codecs and consumed by inbound codecs.
type StreamEvent struct {
	Type            StreamEventType `json:"type"`
	Index           int             `json:"index,omitempty"`
	MessageID       string          `json:"message_id,omitempty"`
	Model           string          `json:"model,omitempty"`
	Block           *ContentBlock   `json:"block,omitempty"`
	DeltaText       string          `json:"delta_text,omitempty"`
	DeltaThink      string          `json:"delta_think,omitempty"`
	DeltaJSON       string          `json:"delta_json,omitempty"`
	StopReason      string          `json:"stop_reason,omitempty"`
	SafeguardResults json.RawMessage `json:"safeguard_results,omitempty"`
	Usage           *Usage          `json:"usage,omitempty"`
	ErrorMessage    string          `json:"error_message,omitempty"`
}
