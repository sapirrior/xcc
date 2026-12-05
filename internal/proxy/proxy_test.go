package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"xcc/internal/config"
	"xcc/internal/ir"
	"xcc/internal/protocol/anthropic"
	"xcc/internal/protocol/openai"
)

func testConfig() *config.Config {
	return &config.Config{
		Bind:               "127.0.0.1",
		Port:               "3000",
		UpstreamBaseURL:    "http://127.0.0.1:1",
		Model:              "default-model",
		ModelFable:         "fable-model",
		ModelOpus:          "opus-model",
		ModelSonnet:        "sonnet-model",
		ModelHaiku:         "haiku-model",
		FallbackModels:     []string{"fallback-1", "fallback-2"},
		AuthToken:          "secret-token",
		ReasoningOverride:  "from-client",
	}
}

func TestSelectModelTierRouting(t *testing.T) {
	cfg := testConfig()
	cases := []struct {
		req   string
		want  string
	}{
		{"claude-fable-4-5", "fable-model"},
		{"claude-opus-4-6", "opus-model"},
		{"claude-sonnet-4-5", "sonnet-model"},
		{"claude-haiku-3-5", "haiku-model"},
		{"unknown-model", "default-model"},   // no override -> default model
		{"", "default-model"},                 // empty -> default model
	}
	for _, c := range cases {
		got := selectModel(c.req, cfg)
		if got != c.want {
			t.Errorf("selectModel(%q) = %q, want %q", c.req, got, c.want)
		}
	}
}

func TestSelectModelNoOverrideFallsBackToRequestModel(t *testing.T) {
	cfg := testConfig()
	cfg.Model = "" // no default model
	if got := selectModel("some-random-model", cfg); got != "some-random-model" {
		t.Errorf("selectModel with no default = %q, want %q", got, "some-random-model")
	}
}

func TestApplyReasoningOverrideOff(t *testing.T) {
	reqIR := &ir.Request{
		Model:   "m",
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
		Model:   "m",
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
		UpstreamBaseURL: upstream.URL,
		UpstreamAPIKey:  "test-key",
		AuthToken:       "secret-token",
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
