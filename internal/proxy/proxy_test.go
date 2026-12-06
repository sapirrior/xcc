package proxy

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"xcc/internal/config"
	"xcc/internal/ir"
	"xcc/internal/protocol/anthropic"
	"xcc/internal/protocol/openai"
)

func testConfig() *config.Config {
	return &config.Config{
		Bind:              "127.0.0.1",
		Port:              "3000",
		UpstreamBaseURL:   "http://127.0.0.1:1",
		Model:             "default-model",
		FallbackModels:    []string{"fallback-1", "fallback-2"},
		AuthToken:         "secret-token",
		ReasoningOverride: "from-client",
	}
}

func TestSelectModelAlwaysReturnsConfiguredModel(t *testing.T) {
	cfg := testConfig()
	cases := []struct {
		req  string
		want string
	}{
		{"claude-fable-4-5", "default-model"},
		{"claude-opus-4-6", "default-model"},
		{"claude-sonnet-4-5", "default-model"},
		{"claude-haiku-3-5", "default-model"},
		{"unknown-model", "default-model"},
		{"", "default-model"},
	}
	for _, c := range cases {
		got := selectModel(c.req, cfg)
		if got != c.want {
			t.Errorf("selectModel(%q) = %q, want %q", c.req, got, c.want)
		}
	}
}

func TestSelectModelNoOverridePassthroughsRequestModel(t *testing.T) {
	cfg := testConfig()
	cfg.Model = "" // no default model
	if got := selectModel("some-random-model", cfg); got != "some-random-model" {
		t.Errorf("selectModel with no default = %q, want %q", got, "some-random-model")
	}
}

func TestApplyReasoningOverrideOff(t *testing.T) {
	reqIR := &ir.Request{
		Model:    "m",
		Thinking: &ir.ThinkingConfig{Level: ir.ThinkingHigh, BudgetTokens: 8000},
	}
	applyReasoningOverride(reqIR, "off")
	if reqIR.Thinking.Level != ir.ThinkingNone {
		t.Errorf("override off: level = %v, want %v", reqIR.Thinking.Level, ir.ThinkingNone)
	}
	if reqIR.Thinking.BudgetTokens != 0 {
		t.Errorf("override off: budget = %d, want 0", reqIR.Thinking.BudgetTokens)
	}
}

func TestApplyReasoningOverrideForce(t *testing.T) {
	reqIR := &ir.Request{Model: "m"}
	applyReasoningOverride(reqIR, "low")
	if reqIR.Thinking.Level != ir.ThinkingLow {
		t.Errorf("override low: level = %v, want %v", reqIR.Thinking.Level, ir.ThinkingLow)
	}

	reqIR2 := &ir.Request{Model: "m"}
	applyReasoningOverride(reqIR2, "xhigh")
	if reqIR2.Thinking.Level != ir.ThinkingXHigh {
		t.Errorf("override xhigh: level = %v, want %v", reqIR2.Thinking.Level, ir.ThinkingXHigh)
	}
}

func TestApplyReasoningOverrideFromClientLeavesUntouched(t *testing.T) {
	reqIR := &ir.Request{
		Model:    "m",
		Thinking: &ir.ThinkingConfig{Level: ir.ThinkingMedium, BudgetTokens: 4096},
	}
	applyReasoningOverride(reqIR, "from-client")
	if reqIR.Thinking.Level != ir.ThinkingMedium {
		t.Errorf("from-client should leave level untouched, got %v", reqIR.Thinking.Level)
	}
	if reqIR.Thinking.BudgetTokens != 4096 {
		t.Errorf("from-client should leave budget untouched, got %d", reqIR.Thinking.BudgetTokens)
	}
}

func TestCheckAuthNoTokenConfigured(t *testing.T) {
	s := &Server{cfg: &config.Config{}}
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	if err := s.checkAuth(r); err != nil {
		t.Errorf("checkAuth with no token configured should pass, got %v", err)
	}
}

func TestCheckAuthValid(t *testing.T) {
	s := &Server{cfg: &config.Config{AuthToken: "secret-token"}}
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	r.Header.Set("Authorization", "Bearer secret-token")
	if err := s.checkAuth(r); err != nil {
		t.Errorf("checkAuth valid bearer should pass, got %v", err)
	}
}

func TestCheckAuthValidXApiKey(t *testing.T) {
	s := &Server{cfg: &config.Config{AuthToken: "secret-token"}}
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	r.Header.Set("X-Api-Key", "secret-token")
	if err := s.checkAuth(r); err != nil {
		t.Errorf("checkAuth valid x-api-key should pass, got %v", err)
	}
}

func TestCheckAuthMissing(t *testing.T) {
	s := &Server{cfg: &config.Config{AuthToken: "secret-token"}}
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	if err := s.checkAuth(r); err == nil {
		t.Error("checkAuth missing token should fail")
	}
}

func TestForwardOnceStripsAnthropicSpecificFields(t *testing.T) {
	// Mock upstream server that captures the request it receives.
	var capturedHeader http.Header
	var capturedBody []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedHeader = r.Header.Clone()
		capturedBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","model":"m","choices":[{"message":{"content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()

	cfg := &config.Config{
		UpstreamBaseURL:   upstream.URL,
		UpstreamAPIKey:    "test-key",
		AuthToken:         "secret-token",
		ReasoningOverride: "from-client",
	}
	s := New(cfg, anthropic.New(), openai.New())

	// Build a client request with anthropic-beta header and safeguards body.
	body := `{"model":"claude-sonnet-4-5","safeguards":{"categories":["jailbreak"]},"messages":[{"role":"user","content":"hello"}]}`
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("anthropic-beta", "interleaved-thinking-2025-05-14")
	r.Header.Set("Authorization", "Bearer secret-token")

	w := httptest.NewRecorder()
	s.handleMessages(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	// anthropic-beta should NOT be forwarded to OpenAI upstream.
	if capturedHeader.Get("anthropic-beta") != "" {
		t.Fatalf("expected anthropic-beta NOT forwarded upstream, got %q", capturedHeader.Get("anthropic-beta"))
	}
	// safeguards should NOT be in the upstream body.
	if strings.Contains(string(capturedBody), `"safeguards"`) {
		t.Fatalf("expected safeguards NOT in upstream body, got %s", capturedBody)
	}
}

func TestCheckAuthInvalid(t *testing.T) {
	s := &Server{cfg: &config.Config{AuthToken: "secret-token"}}
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	r.Header.Set("Authorization", "Bearer wrong-token")
	if err := s.checkAuth(r); err == nil {
		t.Error("checkAuth invalid token should fail")
	}
}

func TestStreamPostFinishTimeoutWithoutDone(t *testing.T) {
	// Upstream sends a tool_calls chunk with finish_reason="tool_calls" and keeps
	// the connection open without sending [DONE]. The proxy should finalize
	// cleanly after postFinishTimeout instead of hanging.
	release := make(chan struct{})
	defer close(release)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"id\":\"c1\",\"model\":\"m1\",\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"Bash\",\"arguments\":\"{}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
		fl.Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()

	cfg := &config.Config{
		UpstreamBaseURL:   upstream.URL,
		ReasoningOverride: "from-client",
	}
	s := New(cfg, anthropic.New(), openai.New())
	s.streamIdleTimeout = 500 * time.Millisecond
	s.postFinishTimeout = 50 * time.Millisecond

	body := `{"model":"claude-sonnet-4-5","stream":true,"messages":[{"role":"user","content":"run ls"}]}`
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		s.handleMessages(w, r)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handleMessages hung waiting for [DONE]")
	}

	out := w.Body.String()
	if !strings.Contains(out, `"stop_reason":"tool_use"`) {
		t.Fatalf("expected stop_reason tool_use in SSE output, got:\n%s", out)
	}
	if !strings.Contains(out, `"type":"message_stop"`) {
		t.Fatalf("expected message_stop in SSE output, got:\n%s", out)
	}
}

func TestStreamLargeSSELineOver1MiB(t *testing.T) {
	// Upstream emits a single SSE data line > 1 MiB (e.g. a huge tool call chunk).
	bigArg := strings.Repeat("a", 1200*1024)
	var capturedHeader http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedHeader = r.Header.Clone()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "data: {\"id\":\"c1\",\"model\":\"m1\",\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_big\",\"function\":{\"name\":\"Write\",\"arguments\":\"{\\\"content\\\":\\\"%s\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n", bigArg)
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	cfg := &config.Config{
		UpstreamBaseURL:   upstream.URL,
		ReasoningOverride: "from-client",
	}
	s := New(cfg, anthropic.New(), openai.New())

	body := `{"model":"claude-sonnet-4-5","stream":true,"messages":[{"role":"user","content":"write"}]}`
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	s.handleMessages(w, r)

	if capturedHeader.Get("Accept") != "text/event-stream" {
		t.Fatalf("expected Accept=text/event-stream, got %q", capturedHeader.Get("Accept"))
	}
	if capturedHeader.Get("Accept-Encoding") != "identity" {
		t.Fatalf("expected Accept-Encoding=identity, got %q", capturedHeader.Get("Accept-Encoding"))
	}

	out := w.Body.String()
	if strings.Contains(out, "token too long") {
		t.Fatalf("SSE reader failed on >1MiB line: %s", out)
	}
	if !strings.Contains(out, bigArg) {
		t.Fatal("expected >1MiB tool argument payload to be streamed intact")
	}
	if !strings.Contains(out, `"type":"message_stop"`) {
		t.Fatal("expected message_stop at end of stream")
	}
}
