# xcc

**`xcc`** (extended Claude Code) is a zero-dependency Go LLM protocol proxy and launcher. It translates API traffic between Claude Code and any OpenAI-compatible upstream through a canonical Intermediate Representation (IR), and can automatically launch **Claude Code** (`claude`) wired directly to the local proxy.

Inspired by [free-claude-code (FCC)](https://github.com/heyogeshcode/free-claude-code) but written in Go with the standard library only — no Python, no heavy toolchain.

---

## Features

- **Zero External Dependencies**: Pure Go stdlib (`net/http`, `encoding/json`, `log/slog`).
- **Hub-and-Spoke IR Architecture**: Translates via an Anthropic-style canonical IR with normalized `ThinkingConfig` levels and namespaced `provider_options`.
- **Full Wire Compatibility**:
  - `POST /v1/messages` (streaming SSE & non-streaming)
  - `GET /v1/models`
  - `GET /health`
- **Tool Calling, Vision & Reasoning**: `tool_use`/`tool_result`, `tool_choice`, `image` blocks, and `thinking` ↔ `reasoning_effort`.
- **Claude-Tier Model Routing**: Route `fable`/`opus`/`sonnet`/`haiku` to different upstream models, with a root default and ordered fallback models on failure.
- **Proxy Auth**: Optional bearer token (`ANTHROPIC_AUTH_TOKEN`) to protect the local proxy.
- **Reasoning Override**: Force `off`/`low`/`medium`/`high`/`xhigh`/`max`, or leave it `from-client`.
- **Auto-Launcher**: Starts the local proxy and launches `claude` with `ANTHROPIC_BASE_URL`, `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`, and gateway env vars injected, shutting down cleanly when `claude` exits. Sets `CLAUDE_CODE_AUTO_MODE_SERVER=0` to suppress the auto-mode billing notice when the upstream cannot run Anthropic's server-side safety classifier checks.

---

## Installation

### Build from source

```bash
go build -o xcc ./cmd/xcc
```

### Install to `PATH`

```bash
go install ./cmd/xcc
```

Make sure `$(go env GOPATH)/bin` (usually `~/go/bin`) is in your `PATH`.

---

## Configuration

`xcc` reads its configuration from **`~/.xcc.json`** by default (or a custom path via `--config`). Values support environment variable expansion (e.g. `$NVIDIA_API_KEY`), and shell environment variables override JSON values.

### CLI Config Management

`xcc` includes a built-in config manager so you never have to edit `~/.xcc.json` by hand:

```bash
# Show where the config file lives
xcc config path

# List all current config values
xcc config list

# Get a single value
xcc config get upstream_base_url

# Set or add a value (creates the file if missing)
xcc config set upstream_base_url https://integrate.api.nvidia.com/v1
xcc config set upstream_api_key $NVIDIA_API_KEY
xcc config set model nvidia/nemotron-3.5-super-vl-120b-a12b
xcc config set model_fable nvidia/nemotron-3.5-super-vl-120b-a12b

# Set nested values (e.g. inside the "env" map) with dot notation
xcc config set env.ANTHROPIC_MODEL nvidia/nemotron-3.5-super-vl-120b-a12b

# Set fallback_models as a comma-separated list (stored as a JSON array)
xcc config set fallback_models model-a,model-b,model-c

# Remove a value
xcc config remove model_fable
xcc config remove env.ANTHROPIC_MODEL
```

### Example `~/.xcc.json` (NVIDIA NIM)

```json
{
  "bind": "127.0.0.1",
  "port": "3000",
  "upstream_base_url": "https://integrate.api.nvidia.com/v1",
  "upstream_api_key": "$NVIDIA_API_KEY",
  "auth_token": "xcc-proxy",
  "model": "nvidia/nemotron-3.5-super-vl-120b-a12b",
  "model_fable": "nvidia/nemotron-3.5-super-vl-120b-a12b",
  "model_sonnet": "nvidia/nemotron-3.5-lightning-30b-a3b",
  "fallback_models": [
    "nvidia/nemotron-3.5-super-vl-120b-a12b"
  ],
  "env": {
    "ANTHROPIC_MODEL": "nvidia/nemotron-3.5-super-vl-120b-a12b",
    "ANTHROPIC_SMALL_FAST_MODEL": "nvidia/nemotron-3.5-lightning-30b-a3b",
    "ANTHROPIC_DEFAULT_SONNET_MODEL": "nvidia/nemotron-3.5-super-vl-120b-a12b",
    "ANTHROPIC_DEFAULT_HAIKU_MODEL": "nvidia/nemotron-3.5-lightning-30b-a3b"
  },
  "debug": false
}
```

### Configuration Reference

| JSON Key | Env Override | Default | Description |
|----------|-------------|---------|-------------|
| `bind` | `XCC_BIND` | `127.0.0.1` | Listener bind address |
| `port` | `XCC_PORT` | `3000` | Listener port (`0` for ephemeral port) |
| `upstream_base_url` | `UPSTREAM_BASE_URL` | — | **Required.** Upstream API base URL |
| `upstream_api_key` | `UPSTREAM_API_KEY` | — | Upstream API key (supports `$VAR` expansion) |
| `auth_token` | `XCC_AUTH_TOKEN` | — | Bearer token clients must send (`ANTHROPIC_AUTH_TOKEN`) |
| `model` | `XCC_MODEL` | — | Default model for every request |
| `model_fable` | `XCC_MODEL_FABLE` | — | Override for Claude's fable tier |
| `model_opus` | `XCC_MODEL_OPUS` | — | Override for Claude's opus tier |
| `model_sonnet` | `XCC_MODEL_SONNET` | — | Override for Claude's sonnet tier |
| `model_haiku` | `XCC_MODEL_HAIKU` | — | Override for Claude's haiku tier |
| `fallback_models` | — | — | Ordered models tried when the primary fails |
| `env` | — | — | Map of extra env vars exported before launching `claude` |
| `reasoning_override` | `XCC_REASONING_OVERRIDE` | `from-client` | `off`\|`low`\|`medium`\|`high`\|`xhigh`\|`max`\|`inherit`\|`from-client` |
| `debug` | `DEBUG` (`1`/`true`) | `false` | Enable debug logging |

---

## Usage

### 1. Launch Claude Code via `xcc` (Default)

```bash
xcc
```

Pass any extra arguments directly to `claude` after `--`:

```bash
xcc -- --continue
```

### 2. Run Proxy Only (`--no-launch`)

```bash
xcc --no-launch --port 3000
```

Then point any Anthropic client to `http://127.0.0.1:3000`:

```bash
ANTHROPIC_BASE_URL=http://127.0.0.1:3000 ANTHROPIC_API_KEY=xcc claude
```

If `auth_token` is set, include it:

```bash
ANTHROPIC_AUTH_TOKEN=xcc-proxy claude
```

### CLI Flags

| Flag | Description |
|------|-------------|
| `--config <path>` | Path to config JSON (default `~/.xcc.json`) |
| `--port <port>` | Listen port (`0` for ephemeral) |
| `--no-launch` | Run proxy only without launching `claude` |
| `--debug` | Enable debug logging |

---

## Troubleshooting

### `ECONNREFUSED` when running `xcc`
Check [`~/.claude/settings.json`](file:///data/data/com.termux/files/home/.claude/settings.json). If `"ANTHROPIC_BASE_URL"` is hardcoded there to another port, it will override `xcc`'s injected `ANTHROPIC_BASE_URL`. Remove `"ANTHROPIC_BASE_URL"` and `"ANTHROPIC_API_KEY"` from `~/.claude/settings.json` so `xcc` manages them.

### Termux: `fork/exec .../claude: no such file or directory`
On Android/Termux, `claude` uses `#!/usr/bin/env node`, which fails because `/usr/bin/env` does not exist. Fix the shebang once with:

```bash
termux-fix-shebang $(which claude)
```

### Auto-mode billing notice still appears
Claude Code's auto mode expects Anthropic's servers to run safety classifier checks (via the `safeguards` body field and `anthropic-beta` header). xcc only speaks to OpenAI-compatible upstreams (e.g. NVIDIA NIM), so those fields are stripped to avoid 400 errors — Anthropic's server-side checks can't run, and Claude Code falls back to its own billed client-side classifier.

xcc sets `CLAUDE_CODE_AUTO_MODE_SERVER=0` in Claude Code's environment to suppress this notice. If you launch `claude` yourself (not via xcc), export it manually:

```bash
export CLAUDE_CODE_AUTO_MODE_SERVER=0
claude
```

---

## Project Layout

```text
cmd/xcc/                     CLI entrypoint & claude launcher
internal/
  config/                    ~/.xcc.json & env loader (+ tier routing config)
  ir/                        Canonical IR (messages, tools, thinking, provider_options)
  protocol/
    codec.go                 InboundCodec / OutboundCodec / StreamDecoder interfaces
    anthropic/               anthropic-messages codec
    openai/                  openai-completions codec
  proxy/                     HTTP/SSE proxy engine (auth, tier routing, fallbacks)
```

## Development

```bash
go test -v ./...
go vet ./...
go build -o xcc ./cmd/xcc
```
