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

	"duet/internal/config"
	"duet/internal/ir"
	"duet/internal/protocol"
)

const maxRequestBodyBytes = 32 << 20 // 32 MiB

// Server is the protocol-agnostic HTTP/SSE proxy engine.
type Server struct {
	cfg    *config.Config
	in     protocol.InboundCodec
	out    protocol.OutboundCodec
	client *http.Client
}

func New(cfg *config.Config, in protocol.InboundCodec, out protocol.OutboundCodec) *Server {
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   20,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
	}
	return &Server{
		cfg:    cfg,
		in:     in,
		out:    out,
		client: &http.Client{Transport: transport},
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

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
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

	upBody, err := s.out.EncodeRequest(reqIR)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	upURL := s.out.EndpointPath(s.cfg.UpstreamBaseURL, reqIR)
	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, upURL, bytes.NewReader(upBody))
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	upReq.Header.Set("Content-Type", "application/json")
	s.out.ApplyAuth(upReq.Header, s.cfg.UpstreamAPIKey, reqIR)

	if s.cfg.Debug {
		slog.Debug("forwarding request", "url", upURL, "model", reqIR.Model, "stream", reqIR.Stream)
	}

	upResp, err := s.client.Do(upReq)
	if err != nil {
		s.writeError(w, http.StatusBadGateway, fmt.Sprintf("upstream error: %v", err))
		return
	}
	defer upResp.Body.Close()

	if upResp.StatusCode < 200 || upResp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(upResp.Body)
		s.writeError(w, upResp.StatusCode, fmt.Sprintf("upstream %d: %s", upResp.StatusCode, strings.TrimSpace(string(errBody))))
		return
	}

	if reqIR.Stream {
		s.handleStream(w, upResp.Body, reqIR.Model)
		return
	}

	respBody, err := io.ReadAll(upResp.Body)
	if err != nil {
		s.writeError(w, http.StatusBadGateway, "failed to read upstream response")
		return
	}
	respIR, err := s.out.DecodeResponse(respBody, reqIR.Model)
	if err != nil {
		s.writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	outBytes, status, err := s.in.EncodeResponse(respIR)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(outBytes)
}

func (s *Server) handleStream(w http.ResponseWriter, body io.Reader, fallbackModel string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		s.writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	decoder := s.out.NewStreamDecoder(fallbackModel)
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	emit := func(events []*ir.StreamEvent) {
		for _, ev := range events {
			for _, frame := range s.in.EncodeStreamEvent(ev) {
				_, _ = w.Write(frame)
			}
		}
		flusher.Flush()
	}

	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			emit(decoder.Done())
			return
		}
		events, err := decoder.Feed(data)
		if err != nil {
			if s.cfg.Debug {
				slog.Debug("stream decode error", "err", err)
			}
			continue
		}
		emit(events)
	}
	if err := scanner.Err(); err != nil {
		if s.cfg.Debug {
			slog.Debug("stream read error", "err", err)
		}
		emit([]*ir.StreamEvent{{Type: ir.EventError, ErrorMessage: err.Error()}})
		return
	}
	emit(decoder.Done())
}

func (s *Server) writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(s.in.EncodeError(status, msg))
}
