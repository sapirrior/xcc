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

	"xcc/internal/config"
	"xcc/internal/protocol/anthropic"
	"xcc/internal/protocol/openai"
	"xcc/internal/proxy"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "config":
			runConfig(os.Args[2:])
			return
		case "help", "-h", "--help":
			printHelp()
			return
		}
	}
	runProxy()
}

func runProxy() {
	var configPath string
	flag.StringVar(&configPath, "config", "", "path to xcc config JSON (default ~/.xcc.json)")
	flag.StringVar(&configPath, "c", "", "path to xcc config JSON (default ~/.xcc.json)")

	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "xcc: config error: %v\n", err)
		os.Exit(1)
	}

	flag.StringVar(&cfg.Port, "port", cfg.Port, "listen port (0 for ephemeral)")
	flag.StringVar(&cfg.Port, "p", cfg.Port, "listen port (0 for ephemeral)")
	flag.BoolVar(&cfg.Foreground, "no-launch", false, "run proxy only without launching claude")
	flag.BoolVar(&cfg.Debug, "debug", cfg.Debug, "enable debug logging")
	flag.BoolVar(&cfg.Debug, "d", cfg.Debug, "enable debug logging")
	flag.Parse()

	if cfg.Debug {
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug})))
	}

	if cfg.UpstreamBaseURL == "" {
		fmt.Fprintln(os.Stderr, "xcc: UPSTREAM_BASE_URL is required (set in ~/.xcc.json or via 'xcc config set upstream_base_url <url>')")
		os.Exit(1)
	}

	ln, err := net.Listen("tcp", net.JoinHostPort(cfg.Bind, cfg.Port))
	if err != nil {
		fmt.Fprintf(os.Stderr, "xcc: listen error: %v\n", err)
		os.Exit(1)
	}

	srv := &http.Server{
		Handler:           proxy.New(cfg, anthropic.New(), openai.New()).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("proxy server error", "err", err)
		}
	}()

	proxyURL := fmt.Sprintf("http://%s", ln.Addr().String())
	if cfg.Foreground {
		fmt.Fprintf(os.Stderr, "xcc listening on %s (anthropic-messages -> openai-completions)\n", proxyURL)
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh
		shutdown(srv)
		return
	}

	// Launch claude with ANTHROPIC_BASE_URL and ANTHROPIC_API_KEY pointing to xcc,
	// plus FCC-style gateway env vars so Claude Code works through the proxy.
	cmd := exec.Command("claude", flag.Args()...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	apiKey := cfg.UpstreamAPIKey
	if apiKey == "" {
		apiKey = "xcc-proxy"
	}

	env := make([]string, 0, len(os.Environ())+8)
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "ANTHROPIC_BASE_URL=") ||
			strings.HasPrefix(e, "ANTHROPIC_API_KEY=") ||
			strings.HasPrefix(e, "ANTHROPIC_AUTH_TOKEN=") {
			continue
		}
		env = append(env, e)
	}

	env = append(env,
		"ANTHROPIC_BASE_URL="+proxyURL,
		"ANTHROPIC_API_KEY="+apiKey,
		"CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY=1",
		"CLAUDE_CODE_AUTO_COMPACT_WINDOW=190000",
		// Suppress the auto-mode billing notice when the upstream cannot
		// perform Anthropic server-side safety classifier checks (e.g.
		// NVIDIA NIM, OpenRouter). Anthropic documents this as a temporary
		// escape hatch.
		"CLAUDE_CODE_AUTO_MODE_SERVER=0",
		"DISABLE_AUTOUPDATER=1",
		"DISABLE_FEEDBACK_COMMAND=1",
		"DISABLE_ERROR_REPORTING=1",
	)
	if cfg.AuthToken != "" {
		env = append(env, "ANTHROPIC_AUTH_TOKEN="+cfg.AuthToken)
	}
	// Export any extra env vars from config before launching claude.
	for k, v := range cfg.Env {
		env = append(env, k+"="+v)
	}

	cmd.Env = env

	err = cmd.Run()
	shutdown(srv)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			os.Exit(exitErr.ExitCode())
		}
		fmt.Fprintf(os.Stderr, "xcc: failed to launch claude: %v\n", err)
		os.Exit(1)
	}
}

func runConfig(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Usage: xcc config <command> [args]")
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "Commands:")
		fmt.Fprintln(os.Stderr, "  path                            Show config file path")
		fmt.Fprintln(os.Stderr, "  list                            List all config values")
		fmt.Fprintln(os.Stderr, "  get <key>                       Get a config value")
		fmt.Fprintln(os.Stderr, "  set <key> <value>               Set or add a config value")
		fmt.Fprintln(os.Stderr, "  remove <key>                    Remove a config value")
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "Examples:")
		fmt.Fprintln(os.Stderr, "  xcc config set upstream_base_url https://integrate.api.nvidia.com/v1")
		fmt.Fprintln(os.Stderr, "  xcc config set upstream_api_key $NVIDIA_API_KEY")
		fmt.Fprintln(os.Stderr, "  xcc config set model nvidia/nemotron-3.5-super-vl-120b-a12b")
		fmt.Fprintln(os.Stderr, "  xcc config set env.ANTHROPIC_MODEL nvidia/nemotron-3.5-super-vl-120b-a12b")
		fmt.Fprintln(os.Stderr, "  xcc config remove model_fable")
		os.Exit(1)
	}

	cfgPath := config.DefaultPath()

	switch args[0] {
	case "path":
		fmt.Println(cfgPath)

	case "list":
		cfg, err := config.LoadRaw(cfgPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "xcc: config error: %v\n", err)
			os.Exit(1)
		}
		printConfig(cfg)

	case "get":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "xcc: usage: xcc config get <key>")
			os.Exit(1)
		}
		cfg, err := config.LoadRaw(cfgPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "xcc: config error: %v\n", err)
			os.Exit(1)
		}
		val, found := lookup(cfg, args[1])
		if !found {
			fmt.Fprintf(os.Stderr, "xcc: key not found: %s\n", args[1])
			os.Exit(1)
		}
		fmt.Println(val)

	case "set":
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "xcc: usage: xcc config set <key> <value>")
			os.Exit(1)
		}
		if err := config.Set(cfgPath, args[1], args[2]); err != nil {
			fmt.Fprintf(os.Stderr, "xcc: failed to set %s: %v\n", args[1], err)
			os.Exit(1)
		}
		fmt.Printf("set %s = %s\n", args[1], args[2])

	case "remove":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "xcc: usage: xcc config remove <key>")
			os.Exit(1)
		}
		if err := config.Remove(cfgPath, args[1]); err != nil {
			fmt.Fprintf(os.Stderr, "xcc: failed to remove %s: %v\n", args[1], err)
			os.Exit(1)
		}
		fmt.Printf("removed %s\n", args[1])

	default:
		fmt.Fprintf(os.Stderr, "xcc: unknown config command: %s\n", args[0])
		os.Exit(1)
	}
}

func printConfig(cfg map[string]interface{}) {
	if len(cfg) == 0 {
		fmt.Println("(empty)")
		return
	}
	keys := sortedKeys(cfg)
	for _, k := range keys {
		fmt.Printf("%s = %v\n", k, cfg[k])
	}
}

func sortedKeys(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	// simple insertion sort for stable output
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j-1] > keys[j]; j-- {
			keys[j-1], keys[j] = keys[j], keys[j-1]
		}
	}
	return keys
}

// lookup resolves a dotted key like "env.ANTHROPIC_MODEL" or a top-level key.
func lookup(cfg map[string]interface{}, key string) (interface{}, bool) {
	parts := strings.SplitN(key, ".", 2)
	val, ok := cfg[parts[0]]
	if !ok {
		return nil, false
	}
	if len(parts) == 1 {
		return val, true
	}
	m, ok := val.(map[string]interface{})
	if !ok {
		return nil, false
	}
	v, ok := m[parts[1]]
	return v, ok
}

func printHelp() {
	fmt.Println("xcc - extended Claude Code: Anthropic-to-OpenAI protocol proxy")
	fmt.Println("")
	fmt.Println("Usage:")
	fmt.Println("  xcc                              Run the proxy and launch Claude Code")
	fmt.Println("  xcc config <command> [args]      Manage ~/.xcc.json configuration")
	fmt.Println("  xcc help                         Show this help")
	fmt.Println("")
	fmt.Println("Config commands:")
	fmt.Println("  path                             Show config file path")
	fmt.Println("  list                             List all config values")
	fmt.Println("  get <key>                        Get a config value")
	fmt.Println("  set <key> <value>                Set or add a config value")
	fmt.Println("  remove <key>                     Remove a config value")
	fmt.Println("")
	fmt.Println("Examples:")
	fmt.Println("  xcc config set upstream_base_url https://integrate.api.nvidia.com/v1")
	fmt.Println("  xcc config set upstream_api_key $NVIDIA_API_KEY")
	fmt.Println("  xcc config set model nvidia/nemotron-3.5-super-vl-120b-a12b")
	fmt.Println("  xcc config set env.ANTHROPIC_MODEL nvidia/nemotron-3.5-super-vl-120b-a12b")
	fmt.Println("  xcc config remove model_fable")
	fmt.Println("")
	fmt.Println("Run 'xcc' with no arguments to start the proxy and launch Claude Code.")
}

func shutdown(srv *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
