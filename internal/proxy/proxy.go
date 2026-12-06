package proxy

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"xcc/internal/config"
	"xcc/internal/ir"
	"xcc/internal/protocol"
)

const (
	maxRequestBodyBytes        = 32 << 20 // 32 MiB
	defaultResponseHdrTimeout  = 5 * time.Minute
	defaultStreamIdleTimeout   = 90 * time.Second
	defaultPostFinishTimeout   = 2 * time.Second
)

// Server is the protocol-agnostic HTTP/SSE proxy engine.
type Server struct {
	cfg               *config.Config
	in                protocol.InboundCodec
	out               protocol.OutboundCodec
	client            *http.Client
	streamIdleTimeout time.Duration
	postFinishTimeout time.Duration
}

func New(cfg *config.Config, in protocol.InboundCodec, out protocol.OutboundCodec) *Server {
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   20,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: defaultResponseHdrTimeout,
	}
	return &Server{
		cfg:               cfg,
		in:                in,
		out:               out,
		client:            &http.Client{Transport: transport},
		streamIdleTimeout: defaultStreamIdleTimeout,
		postFinishTimeout: defaultPostFinishTimeout,
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/messages", s.handleMessages)
	mux.HandleFunc("/v1/models", s.handleModels)
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	return mux
}

func (s *Server) checkAuth(r *http.Request) error {
	if s.cfg.AuthToken == "" {
		return nil
	}
	// Clients authenticate via Authorization: Bearer <token> or x-api-key: <token>.
	provided := r.Header.Get("Authorization")
	if provided == "" {
		provided = r.Header.Get("X-Api-Key")
	}
	if provided == "" {
		return fmt.Errorf("missing authentication")
	}
	token := strings.TrimPrefix(provided, "Bearer ")
	if token != s.cfg.AuthToken {
		return fmt.Errorf("invalid authentication token")
	}
	return nil
}

// selectModel returns the configured upstream model. xcc uses a single model
// for all Claude Code tiers; tier-specific routing is left to Claude Code
// itself via ANTHROPIC_MODEL_* environment variables.
func selectModel(reqModel string, cfg *config.Config) string {
	if cfg.Model != "" {
		return cfg.Model
	}
	return reqModel
}

// applyReasoningOverride forces a reasoning level on the request when the
// operator has configured an override (off/low/medium/high/xhigh/max).
// "from-client" (default) leaves the client's thinking untouched.
func applyReasoningOverride(reqIR *ir.Request, override string) {
	switch strings.ToLower(override) {
	case "from-client", "inherit", "":
		return
	case "off":
		reqIR.Thinking = &ir.ThinkingConfig{Level: ir.ThinkingNone, BudgetTokens: 0}
	default:
		if reqIR.Thinking == nil {
			reqIR.Thinking = &ir.ThinkingConfig{}
		}
		reqIR.Thinking.Level = ir.ThinkingLevel(override)
	}
}

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if err := s.checkAuth(r); err != nil {
		s.writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBodyBytes+1))
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	if len(body) > maxRequestBodyBytes {
		s.writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}

	reqIR, err := s.in.DecodeRequest(r, body)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Apply tier-based model routing and reasoning override.
	reqIR.Model = selectModel(reqIR.Model, s.cfg)
	applyReasoningOverride(reqIR, s.cfg.ReasoningOverride)

	// Try the routed model, then each fallback in order until one succeeds.
	modelsToTry := append([]string{reqIR.Model}, s.cfg.FallbackModels...)
	var lastErr error
	for _, m := range modelsToTry {
		if r.Context().Err() != nil {
			return
		}
		reqIR.Model = m
		if err := s.forwardOnce(w, r, reqIR); err != nil {
			lastErr = err
			if s.cfg.Debug {
				slog.Debug("model attempt failed", "model", m, "err", err)
			}
			continue
		}
		return // success
	}
	s.writeError(w, http.StatusBadGateway, fmt.Sprintf("all upstream models failed: %v", lastErr))
}

// forwardOnce performs a single upstream attempt for the given model. It
// returns nil on success, or an error that signals the caller should try the
// next fallback model.
func (s *Server) forwardOnce(w http.ResponseWriter, r *http.Request, reqIR *ir.Request) error {
	upBody, err := s.out.EncodeRequest(reqIR)
	if err != nil {
		return fmt.Errorf("encode request: %w", err)
	}

	upURL := s.out.EndpointPath(s.cfg.UpstreamBaseURL, reqIR)
	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, upURL, bytes.NewReader(upBody))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	upReq.Header.Set("Content-Type", "application/json")
	if reqIR.Stream {
		upReq.Header.Set("Accept", "text/event-stream")
		upReq.Header.Set("Accept-Encoding", "identity")
		upReq.Header.Set("Cache-Control", "no-cache")
	}
	s.out.ApplyAuth(upReq.Header, s.cfg.UpstreamAPIKey, reqIR)

	if s.cfg.Debug {
		slog.Debug("forwarding request", "url", upURL, "model", reqIR.Model, "stream", reqIR.Stream)
	}

	upResp, err := s.client.Do(upReq)
	if err != nil {
		return fmt.Errorf("upstream error: %w", err)
	}
	defer upResp.Body.Close()

	if upResp.StatusCode < 200 || upResp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(upResp.Body)
		return fmt.Errorf("upstream %d: %s", upResp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	if reqIR.Stream {
		if err := s.handleStream(w, upResp.Body, reqIR.Model); err != nil {
			return err
		}
		return nil
	}

	respBody, err := io.ReadAll(upResp.Body)
	if err != nil {
		return fmt.Errorf("failed to read upstream response: %w", err)
	}
	respIR, err := s.out.DecodeResponse(respBody, reqIR.Model)
	if err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	outBytes, status, err := s.in.EncodeResponse(respIR)
	if err != nil {
		return fmt.Errorf("encode response: %w", err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(outBytes)
	return nil
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	modelsURL := s.out.ModelsPath(s.cfg.UpstreamBaseURL)
	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, modelsURL, nil)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.out.ApplyAuth(upReq.Header, s.cfg.UpstreamAPIKey, nil)
	upResp, err := s.client.Do(upReq)
	if err != nil {
		s.writeError(w, http.StatusBadGateway, fmt.Sprintf("upstream error: %v", err))
		return
	}
	defer upResp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(upResp.Body, maxRequestBodyBytes))
	if upResp.StatusCode < 200 || upResp.StatusCode >= 300 {
		s.writeError(w, upResp.StatusCode, fmt.Sprintf("upstream %d: %s", upResp.StatusCode, strings.TrimSpace(string(body))))
		return
	}

	models, err := s.out.DecodeModelsList(body)
	if err != nil {
		s.writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	outBytes, err := s.in.EncodeModelsList(models)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(outBytes)
}

func (s *Server) handleStream(w http.ResponseWriter, body io.Reader, fallbackModel string) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return fmt.Errorf("streaming unsupported")
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	decoder := s.out.NewStreamDecoder(fallbackModel)
	reader := bufio.NewReaderSize(body, 64*1024)

	emit := func(events []*ir.StreamEvent) {
		for _, ev := range events {
			for _, frame := range s.in.EncodeStreamEvent(ev) {
				_, _ = w.Write(frame)
			}
		}
		flusher.Flush()
	}

	lines := make(chan string, 16)
	scanErr := make(chan error, 1)
	doneCh := make(chan struct{})
	defer close(doneCh)

	go func() {
		defer close(lines)
		for {
			line, err := reader.ReadString('\n')
			if len(line) > 0 {
				line = strings.TrimRight(line, "\r\n")
				select {
				case lines <- line:
				case <-doneCh:
					return
				}
			}
			if err != nil {
				if err != io.EOF {
					select {
					case scanErr <- err:
					default:
					}
				}
				return
			}
		}
	}()

	idleTimeout := s.streamIdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = defaultStreamIdleTimeout
	}
	postFinishTimeout := s.postFinishTimeout
	if postFinishTimeout <= 0 {
		postFinishTimeout = defaultPostFinishTimeout
	}
	finishChecker, hasFinishChecker := decoder.(interface{ Finished() bool })

	timer := time.NewTimer(idleTimeout)
	defer timer.Stop()

	resetTimer := func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		d := idleTimeout
		if hasFinishChecker && finishChecker.Finished() {
			d = postFinishTimeout
		}
		timer.Reset(d)
	}

	for {
		select {
		case line, ok := <-lines:
			if !ok {
				select {
				case err := <-scanErr:
					if s.cfg.Debug {
						slog.Debug("stream read error", "err", err)
					}
					emit([]*ir.StreamEvent{{Type: ir.EventError, ErrorMessage: err.Error()}})
					return nil
				default:
					emit(decoder.Done())
					return nil
				}
			}
			resetTimer()
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data == "" {
				continue
			}
			if data == "[DONE]" {
				emit(decoder.Done())
				return nil
			}
			events, err := decoder.Feed(data)
			if err != nil {
				if s.cfg.Debug {
					slog.Debug("stream decode error", "err", err)
				}
				continue
			}
			emit(events)
			if hasFinishChecker && finishChecker.Finished() {
				resetTimer()
			}
		case <-timer.C:
			if hasFinishChecker && finishChecker.Finished() {
				if s.cfg.Debug {
					slog.Debug("stream post-finish timeout waiting for [DONE], finalizing")
				}
				emit(decoder.Done())
				return nil
			}
			if s.cfg.Debug {
				slog.Debug("stream idle timeout")
			}
			emit([]*ir.StreamEvent{{Type: ir.EventError, ErrorMessage: "upstream stream idle timeout"}})
			return nil
		}
	}
}

func (s *Server) writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(s.in.EncodeError(status, msg))
}
