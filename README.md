# duet

**`duet`** is a zero-dependency Go LLM protocol proxy and launcher. It translates API traffic between client and upstream protocols through a canonical Intermediate Representation (IR) and can automatically launch **Claude Code** (`claude`) wired directly to the local proxy.

---

## Features

- **Zero External Dependencies**: Built purely with the Go standard library (`net/http`, `encoding/json`, `log/slog`).
- **Hub-and-Spoke IR Architecture**: Translates via an Anthropic-style canonical IR with normalized `ThinkingConfig` levels and namespaced `provider_options`.
- **Full Wire Compatibility**:
  - `POST /v1/messages` (streaming SSE & non-streaming)
  - `GET /v1/models`
  - `GET /health`
- **Tool Calling, Vision & Reasoning**: Supports `tool_use`/`tool_result`, `tool_choice`, `image` blocks, and `thinking` ↔ `reasoning_effort`.
- **Auto-Launcher**: Starts the local proxy and launches `claude` with `ANTHROPIC_BASE_URL` and `ANTHROPIC_API_KEY` injected, shutting down cleanly when `claude` exits.

---

## Installation

### Build from source

```bash
go build -o duet ./cmd/duet
```

### Install to `PATH`

```bash
go install ./cmd/duet
```

Make sure `$(go env GOPATH)/bin` (usually `~/go/bin`) is in your `PATH`.

---

## Configuration

`duet` reads its configuration from **`~/.duet.json`** by default (or a custom path via `--config`). Values support environment variable expansion (e.g. `$NVIDIA_API_KEY`), and shell environment variables override JSON values.

### Example `~/.duet.json` (NVIDIA NIM)

```json
{
  "bind": "127.0.0.1",
  "port": "3000",
  "in": "anthropic-messages",
  "out": "openai-completions",
  "upstream_base_url": "https://integrate.api.nvidia.com/v1",
  "upstream_api_key": "$NVIDIA_API_KEY",
  "env": {
    "ANTHROPIC_MODEL": "nvidia/nemotron-3.5-super-vl-120b-a12b",
    "ANTHROPIC_SMALL_FAST_MODEL": "nvidia/nemotron-3.5-lightning-30b-a3b",
    "ANTHROPIC_DEFAULT_SONNET_MODEL": "nvidia/nemotron-3.5-super-vl-120b-a12b",
    "ANTHROPIC_DEFAULT_HAIKU_MODEL": "nvidia/nemotron-3.5-lightning-30b-a3b",
    "ANTHROPIC_DEFAULT_OPUS_MODEL": "nvidia/nemotron-3.5-super-vl-120b-a12b"
  },
  "debug": false
}
```

### Configuration Reference

| JSON Key | Env Override | Default | Description |
|---|---|---|---|
| `bind` | `DUET_BIND` | `127.0.0.1` | Listener bind address |
| `port` | `DUET_PORT` | `3000` | Listener port (`0` for ephemeral port) |
| `in` | `DUET_IN` | `anthropic-messages` | Inbound protocol |
| `out` | `DUET_OUT` | `openai-completions` | Outbound protocol |
| `upstream_base_url` | `UPSTREAM_BASE_URL` | — | **Required.** Upstream API base URL |
| `upstream_api_key` | `UPSTREAM_API_KEY` | — | Upstream API key (supports `$VAR` expansion) |
| `env` | — | — | Map of extra env vars exported before launching `claude` |
| `debug` | `DEBUG` (`1`/`true`) | `false` | Enable debug logging |

---

## Usage

### 1. Launch Claude Code via `duet` (Default)

```bash
duet
```

Pass any extra arguments directly to `claude` after `--`:

```bash
duet -- --continue
```

### 2. Run Proxy Only (`--no-launch`)

```bash
duet --no-launch --port 3000
```

Then point any Anthropic client to `http://127.0.0.1:3000`:

```bash
ANTHROPIC_BASE_URL=http://127.0.0.1:3000 ANTHROPIC_API_KEY=duet claude
```

### CLI Flags

| Flag | Description |
|---|---|
| `--config <path>` | Path to config JSON (default `~/.duet.json`) |
| `--in <protocol>` | Inbound protocol (`anthropic-messages`) |
| `--out <protocol>` | Outbound protocol (`openai-completions`) |
| `--port <port>` | Listen port (`0` for ephemeral) |
| `--no-launch` | Run proxy only without launching `claude` |
| `--debug` | Enable debug logging |

---

## Troubleshooting

### `ECONNREFUSED` when running `duet`
Check [`~/.claude/settings.json`](file:///data/data/com.termux/files/home/.claude/settings.json). If `"ANTHROPIC_BASE_URL"` is hardcoded there to another port, it will override `duet`'s injected `ANTHROPIC_BASE_URL`. Remove `"ANTHROPIC_BASE_URL"` and `"ANTHROPIC_API_KEY"` from `~/.claude/settings.json` so `duet` manages them.

### Termux: `fork/exec .../claude: no such file or directory`
On Android/Termux, `claude` uses `#!/usr/bin/env node`, which fails because `/usr/bin/env` does not exist. Fix the shebang once with:

```bash
termux-fix-shebang $(which claude)
```

---

## Project Layout

```text
cmd/duet/                     CLI entrypoint & claude launcher
internal/
  config/                     ~/.duet.json & env loader
  ir/                         Canonical IR (messages, tools, thinking, provider_options)
  protocol/
    codec.go                  InboundCodec / OutboundCodec / StreamDecoder interfaces
    anthropic/                anthropic-messages codec
    openai/                   openai-completions codec
  proxy/                      HTTP/SSE proxy engine
```

## Development

```bash
go test -v ./...
go vet ./...
go build -o duet ./cmd/duet
```
