package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"duet/internal/config"
	"duet/internal/protocol"
	"duet/internal/protocol/anthropic"
	"duet/internal/protocol/openai"
	"duet/internal/proxy"
)

func main() {
	var configPath string
	flag.StringVar(&configPath, "config", "", "path to duet config JSON (default ~/.duet.json)")

	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "duet: config error: %v\n", err)
		os.Exit(1)
	}

	flag.StringVar(&cfg.InProtocol, "in", cfg.InProtocol, "inbound protocol (anthropic-messages)")
	flag.StringVar(&cfg.OutProtocol, "out", cfg.OutProtocol, "outbound protocol (openai-completions)")
	flag.StringVar(&cfg.Port, "port", cfg.Port, "listen port (0 for ephemeral)")
	flag.BoolVar(&cfg.Foreground, "no-launch", false, "run proxy only without launching claude")
	flag.BoolVar(&cfg.Debug, "debug", cfg.Debug, "enable debug logging")
	flag.Parse()

	if cfg.Debug {
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug})))
	}

	if cfg.UpstreamBaseURL == "" {
		fmt.Fprintln(os.Stderr, "duet: UPSTREAM_BASE_URL is required (set in ~/.duet.json or env)")
		os.Exit(1)
	}

	inCodec, err := resolveInbound(cfg.InProtocol)
	if err != nil {
		fmt.Fprintf(os.Stderr, "duet: %v\n", err)
		os.Exit(1)
	}
	outCodec, err := resolveOutbound(cfg.OutProtocol)
	if err != nil {
		fmt.Fprintf(os.Stderr, "duet: %v\n", err)
		os.Exit(1)
	}

	ln, err := net.Listen("tcp", net.JoinHostPort(cfg.Bind, cfg.Port))
	if err != nil {
		fmt.Fprintf(os.Stderr, "duet: listen error: %v\n", err)
		os.Exit(1)
	}

	srv := &http.Server{
		Handler:           proxy.New(cfg, inCodec, outCodec).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("proxy server error", "err", err)
		}
	}()

	proxyURL := fmt.Sprintf("http://%s", ln.Addr().String())
	if cfg.Foreground {
		fmt.Fprintf(os.Stderr, "duet listening on %s (%s -> %s)\n", proxyURL, inCodec.Name(), outCodec.Name())
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh
		shutdown(srv)
		return
	}

	// Launch claude with ANTHROPIC_BASE_URL and ANTHROPIC_API_KEY pointing to duet
	cmd := exec.Command("claude", flag.Args()...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	apiKey := cfg.UpstreamAPIKey
	if apiKey == "" {
		apiKey = "duet-proxy"
	}
	env := make([]string, 0, len(os.Environ())+2)
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "ANTHROPIC_BASE_URL=") || strings.HasPrefix(e, "ANTHROPIC_API_KEY=") {
			continue
		}
		env = append(env, e)
	}
	cmd.Env = append(env,
		"ANTHROPIC_BASE_URL="+proxyURL,
		"ANTHROPIC_API_KEY="+apiKey,
	)

	err = cmd.Run()
	shutdown(srv)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			os.Exit(exitErr.ExitCode())
		}
		fmt.Fprintf(os.Stderr, "duet: failed to launch claude: %v\n", err)
		os.Exit(1)
	}
}

func shutdown(srv *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

func resolveInbound(name string) (protocol.InboundCodec, error) {
	switch name {
	case "anthropic-messages":
		return anthropic.New(), nil
	default:
		return nil, fmt.Errorf("unsupported --in protocol: %s", name)
	}
}

func resolveOutbound(name string) (protocol.OutboundCodec, error) {
	switch name {
	case "openai-completions":
		return openai.New(), nil
	default:
		return nil, fmt.Errorf("unsupported --out protocol: %s", name)
	}
}
