package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load("/nonexistent-path-xcc.json")
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.Bind != "127.0.0.1" {
		t.Fatalf("expected default bind 127.0.0.1, got %q", cfg.Bind)
	}
	if cfg.Port != "3000" {
		t.Fatalf("expected default port 3000, got %q", cfg.Port)
	}
	if cfg.ReasoningOverride != "from-client" {
		t.Fatalf("expected default reasoning from-client, got %q", cfg.ReasoningOverride)
	}
	if DefaultPath() == "" {
		t.Fatal("DefaultPath should not be empty")
	}
}

func TestLoadEnvOverrides(t *testing.T) {
	os.Setenv("XCC_BIND", "0.0.0.0")
	os.Setenv("XCC_PORT", "9999")
	os.Setenv("XCC_AUTH_TOKEN", "test-token-123")
	os.Setenv("XCC_MODEL", "openrouter/auto")
	os.Setenv("XCC_MODEL_FABLE", "fable-model")
	os.Setenv("XCC_REASONING_OVERRIDE", "high")
	defer func() {
		os.Unsetenv("XCC_BIND")
		os.Unsetenv("XCC_PORT")
		os.Unsetenv("XCC_AUTH_TOKEN")
		os.Unsetenv("XCC_MODEL")
		os.Unsetenv("XCC_MODEL_FABLE")
		os.Unsetenv("XCC_REASONING_OVERRIDE")
	}()

	cfg, err := Load("/nonexistent-path-xcc.json")
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.Bind != "0.0.0.0" {
		t.Fatalf("expected env bind 0.0.0.0, got %q", cfg.Bind)
	}
	if cfg.Port != "9999" {
		t.Fatalf("expected env port 9999, got %q", cfg.Port)
	}
	if cfg.AuthToken != "test-token-123" {
		t.Fatalf("expected auth token test-token-123, got %q", cfg.AuthToken)
	}
	if cfg.Model != "openrouter/auto" {
		t.Fatalf("expected model openrouter/auto, got %q", cfg.Model)
	}
	if cfg.ModelFable != "fable-model" {
		t.Fatalf("expected model_fable fable-model, got %q", cfg.ModelFable)
	}
	if cfg.ReasoningOverride != "high" {
		t.Fatalf("expected reasoning high, got %q", cfg.ReasoningOverride)
	}
}

func TestDefaultPathHome(t *testing.T) {
	path := DefaultPath()
	if path == "" {
		t.Fatal("DefaultPath should not be empty")
	}
	if !strings.HasSuffix(path, ".xcc.json") {
		t.Fatalf("expected path ending .xcc.json, got %q", path)
	}
}

func tempConfigFile(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	return filepath.Join(dir, "test-xcc.json")
}

func TestLoadRawMissingFile(t *testing.T) {
	m, err := LoadRaw(tempConfigFile(t))
	if err != nil {
		t.Fatalf("LoadRaw on missing file should not error: %v", err)
	}
	if len(m) != 0 {
		t.Fatalf("expected empty map, got %v", m)
	}
}

func TestLoadRawExistingFile(t *testing.T) {
	path := tempConfigFile(t)
	initial := `{"bind": "0.0.0.0", "port": "9999"}`
	if err := os.WriteFile(path, []byte(initial), 0o644); err != nil {
		t.Fatalf("write failed: %v", err)
	}
	m, err := LoadRaw(path)
	if err != nil {
		t.Fatalf("LoadRaw failed: %v", err)
	}
	if m["bind"] != "0.0.0.0" {
		t.Fatalf("expected bind 0.0.0.0, got %v", m["bind"])
	}
	if m["port"] != "9999" {
		t.Fatalf("expected port 9999, got %v", m["port"])
	}
}

func TestSetAndGetTopLevel(t *testing.T) {
	path := tempConfigFile(t)
	if err := Set(path, "upstream_base_url", "https://example.com/v1"); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	if err := Set(path, "model", "test-model"); err != nil {
		t.Fatalf("Set failed: %v", err)
	}

	m, err := LoadRaw(path)
	if err != nil {
		t.Fatalf("LoadRaw failed: %v", err)
	}
	if m["upstream_base_url"] != "https://example.com/v1" {
		t.Fatalf("expected upstream_base_url, got %v", m["upstream_base_url"])
	}
	if m["model"] != "test-model" {
		t.Fatalf("expected model, got %v", m["model"])
	}
}

func TestSetNestedEnv(t *testing.T) {
	path := tempConfigFile(t)
	if err := Set(path, "env.ANTHROPIC_MODEL", "test-model"); err != nil {
		t.Fatalf("Set nested failed: %v", err)
	}
	if err := Set(path, "env.ANTHROPIC_HAIKU", "haiku-model"); err != nil {
		t.Fatalf("Set nested failed: %v", err)
	}

	m, err := LoadRaw(path)
	if err != nil {
		t.Fatalf("LoadRaw failed: %v", err)
	}
	env, ok := m["env"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected env map, got %T", m["env"])
	}
	if env["ANTHROPIC_MODEL"] != "test-model" {
		t.Fatalf("expected ANTHROPIC_MODEL=test-model, got %v", env["ANTHROPIC_MODEL"])
	}
	if env["ANTHROPIC_HAIKU"] != "haiku-model" {
		t.Fatalf("expected ANTHROPIC_HAIKU=haiku-model, got %v", env["ANTHROPIC_HAIKU"])
	}
}

func TestSetFallbackModelsAsArray(t *testing.T) {
	path := tempConfigFile(t)
	if err := Set(path, "fallback_models", "model-a,model-b,model-c"); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	m, err := LoadRaw(path)
	if err != nil {
		t.Fatalf("LoadRaw failed: %v", err)
	}
	fb, ok := m["fallback_models"].([]interface{})
	if !ok {
		t.Fatalf("expected fallback_models array, got %T", m["fallback_models"])
	}
	if len(fb) != 3 || fb[0] != "model-a" || fb[1] != "model-b" || fb[2] != "model-c" {
		t.Fatalf("expected [model-a model-b model-c], got %v", fb)
	}
}

func TestRemoveTopLevel(t *testing.T) {
	path := tempConfigFile(t)
	initial := `{"bind": "127.0.0.1", "model": "test-model", "port": "3000"}`
	if err := os.WriteFile(path, []byte(initial), 0o644); err != nil {
		t.Fatalf("write failed: %v", err)
	}
	if err := Remove(path, "model"); err != nil {
		t.Fatalf("Remove failed: %v", err)
	}
	m, err := LoadRaw(path)
	if err != nil {
		t.Fatalf("LoadRaw failed: %v", err)
	}
	if _, ok := m["model"]; ok {
		t.Fatal("expected model to be removed")
	}
	if m["bind"] != "127.0.0.1" {
		t.Fatalf("expected bind preserved, got %v", m["bind"])
	}
}

func TestRemoveNestedEnv(t *testing.T) {
	path := tempConfigFile(t)
	initial := `{"env": {"ANTHROPIC_MODEL": "test-model", "OTHER": "other"}}`
	if err := os.WriteFile(path, []byte(initial), 0o644); err != nil {
		t.Fatalf("write failed: %v", err)
	}
	if err := Remove(path, "env.ANTHROPIC_MODEL"); err != nil {
		t.Fatalf("Remove nested failed: %v", err)
	}
	m, err := LoadRaw(path)
	if err != nil {
		t.Fatalf("LoadRaw failed: %v", err)
	}
	env, ok := m["env"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected env map, got %T", m["env"])
	}
	if _, ok := env["ANTHROPIC_MODEL"]; ok {
		t.Fatal("expected ANTHROPIC_MODEL to be removed")
	}
	if env["OTHER"] != "other" {
		t.Fatalf("expected OTHER preserved, got %v", env["OTHER"])
	}
}

func TestCreateFileIfMissing(t *testing.T) {
	path := tempConfigFile(t)
	if err := Set(path, "new_key", "new_value"); err != nil {
		t.Fatalf("Set on missing file failed: %v", err)
	}
	m, err := LoadRaw(path)
	if err != nil {
		t.Fatalf("LoadRaw failed: %v", err)
	}
	if m["new_key"] != "new_value" {
		t.Fatalf("expected new_key=new_value, got %v", m["new_key"])
	}
}

func TestConfigFileIsValidJSON(t *testing.T) {
	path := tempConfigFile(t)
	if err := Set(path, "key1", "val1"); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	if err := Set(path, "env.KEY2", "val2"); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	if err := Remove(path, "key1"); err != nil {
		t.Fatalf("Remove failed: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("file is not valid JSON: %v", err)
	}
}
