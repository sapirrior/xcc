package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// Config holds runtime settings for duet.
type Config struct {
	Bind            string            `json:"bind"`
	Port            string            `json:"port"`
	InProtocol      string            `json:"in"`
	OutProtocol     string            `json:"out"`
	UpstreamBaseURL string            `json:"upstream_base_url"`
	UpstreamAPIKey  string            `json:"upstream_api_key"`
	Env             map[string]string `json:"env"`
	Debug           bool              `json:"debug"`
	Foreground      bool              `json:"-"`
}

// DefaultPath returns ~/.duet.json.
func DefaultPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".duet.json"
	}
	return filepath.Join(home, ".duet.json")
}

// Load reads configuration from the given JSON path (or ~/.duet.json if empty),
// applies any `env` entries, and lets environment variables override JSON fields.
func Load(path string) (*Config, error) {
	if path == "" {
		path = DefaultPath()
	}

	cfg := &Config{
		Bind:        "127.0.0.1",
		Port:        "3000",
		InProtocol:  "anthropic-messages",
		OutProtocol: "openai-completions",
	}

	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, cfg); err != nil {
			return nil, err
		}
	}

	for k, v := range cfg.Env {
		if os.Getenv(k) == "" {
			_ = os.Setenv(k, os.ExpandEnv(v))
		}
	}

	override := func(envKey string, target *string) {
		if v := os.Getenv(envKey); v != "" {
			*target = v
		} else if *target != "" {
			*target = os.ExpandEnv(*target)
		}
	}

	override("DUET_BIND", &cfg.Bind)
	override("DUET_PORT", &cfg.Port)
	override("DUET_IN", &cfg.InProtocol)
	override("DUET_OUT", &cfg.OutProtocol)
	override("UPSTREAM_BASE_URL", &cfg.UpstreamBaseURL)
	override("UPSTREAM_API_KEY", &cfg.UpstreamAPIKey)

	cfg.UpstreamBaseURL = strings.TrimRight(cfg.UpstreamBaseURL, "/")
	if d := os.Getenv("DEBUG"); d == "1" || d == "true" {
		cfg.Debug = true
	}

	return cfg, nil
}
