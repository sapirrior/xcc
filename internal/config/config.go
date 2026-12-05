package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Config holds runtime settings for xcc.
// xcc is purpose-built: Anthropic inbound (Claude Code) → OpenAI-compatible outbound.
type Config struct {
	Bind               string   `json:"bind"`
	Port               string   `json:"port"`
	UpstreamBaseURL    string   `json:"upstream_base_url"`
	UpstreamAPIKey     string   `json:"upstream_api_key"`
	AuthToken          string   `json:"auth_token"`       // bearer token clients must send (ANTHROPIC_AUTH_TOKEN)
	Model              string   `json:"model"`            // default model used for every request
	ModelFable         string   `json:"model_fable"`      // override for the fable tier
	ModelOpus          string   `json:"model_opus"`       // override for the opus tier
	ModelSonnet        string   `json:"model_sonnet"`     // override for the sonnet tier
	ModelHaiku         string   `json:"model_haiku"`      // override for the haiku tier
	FallbackModels     []string `json:"fallback_models"`  // tried in order when the primary upstream fails
	Env                map[string]string
	Debug              bool   `json:"debug"`
	Foreground         bool   `json:"-"`
	ReasoningOverride  string `json:"reasoning_override"` // off|low|medium|high|xhigh|max|inherit|from-client
}

// DefaultPath returns ~/.xcc.json.
func DefaultPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".xcc.json"
	}
	return filepath.Join(home, ".xcc.json")
}

// Load reads configuration from the given JSON path (or ~/.xcc.json if empty),
// applies any `env` entries, and lets environment variables override JSON fields.
func Load(path string) (*Config, error) {
	if path == "" {
		path = DefaultPath()
	}

	cfg := &Config{
		Bind:               "127.0.0.1",
		Port:               "3000",
		ReasoningOverride:  "from-client",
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

	override("XCC_BIND", &cfg.Bind)
	override("XCC_PORT", &cfg.Port)
	override("UPSTREAM_BASE_URL", &cfg.UpstreamBaseURL)
	override("UPSTREAM_API_KEY", &cfg.UpstreamAPIKey)
	override("XCC_AUTH_TOKEN", &cfg.AuthToken)
	override("XCC_MODEL", &cfg.Model)
	override("XCC_MODEL_FABLE", &cfg.ModelFable)
	override("XCC_MODEL_OPUS", &cfg.ModelOpus)
	override("XCC_MODEL_SONNET", &cfg.ModelSonnet)
	override("XCC_MODEL_HAIKU", &cfg.ModelHaiku)
	override("XCC_REASONING_OVERRIDE", &cfg.ReasoningOverride)

	cfg.UpstreamBaseURL = strings.TrimRight(cfg.UpstreamBaseURL, "/")
	if d := os.Getenv("DEBUG"); d == "1" || d == "true" {
		cfg.Debug = true
	}

	return cfg, nil
}

// LoadRaw reads the config file as a raw map[string]interface{} without
// applying defaults or environment overrides. Returns an empty map if the
// file does not exist.
func LoadRaw(path string) (map[string]interface{}, error) {
	if path == "" {
		path = DefaultPath()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return make(map[string]interface{}), nil
		}
		return nil, err
	}
	var m map[string]interface{}
	if len(data) == 0 {
		return make(map[string]interface{}), nil
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	if m == nil {
		m = make(map[string]interface{})
	}
	return m, nil
}

// writeRaw marshals the map and writes it to the config file with pretty
// indentation, creating the file if it does not exist.
func writeRaw(path string, m map[string]interface{}) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, 0o644)
}

// Set sets a config key to the given value in the config file. Dotted keys
// (e.g. "env.ANTHROPIC_MODEL") navigate into nested maps. The special key
// "fallback_models" accepts a comma-separated value and stores it as a JSON
// array.
func Set(path, key, value string) error {
	m, err := LoadRaw(path)
	if err != nil {
		return err
	}

	parts := strings.SplitN(key, ".", 2)
	if len(parts) == 1 {
		m[key] = coerceValue(key, value)
		return writeRaw(path, m)
	}

	// Dotted key: navigate/create nested maps.
	top, ok := m[parts[0]]
	if !ok {
		top = make(map[string]interface{})
		m[parts[0]] = top
	}
	nested, ok := top.(map[string]interface{})
	if !ok {
		nested = make(map[string]interface{})
		m[parts[0]] = nested
	}
	nested[parts[1]] = coerceValue(key, value)
	return writeRaw(path, m)
}

// Remove deletes a config key from the config file. Dotted keys (e.g.
// "env.ANTHROPIC_MODEL") remove the nested entry.
func Remove(path, key string) error {
	m, err := LoadRaw(path)
	if err != nil {
		return err
	}

	parts := strings.SplitN(key, ".", 2)
	if len(parts) == 1 {
		delete(m, key)
		return writeRaw(path, m)
	}

	top, ok := m[parts[0]]
	if !ok {
		return fmt.Errorf("key not found: %s", key)
	}
	nested, ok := top.(map[string]interface{})
	if !ok {
		return fmt.Errorf("key not found: %s", key)
	}
	delete(nested, parts[1])
	return writeRaw(path, m)
}

// coerceValue converts a CLI string value to the appropriate JSON type for
// the given key. fallback_models is stored as a string array; everything else
// is stored as a string.
func coerceValue(key, value string) interface{} {
	if key == "fallback_models" {
		parts := strings.Split(value, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p != "" {
				out = append(out, p)
			}
		}
		return out
	}
	return value
}

