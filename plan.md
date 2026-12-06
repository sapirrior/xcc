# xcc → Rust: a dumb, never-failing translator

Audience: the coder agent in the `xcc` repo (Go today). You can read the Go code and tests; use them as the behavior spec. You cannot see the sibling project `anthropic-proxy-rs` ("ars"); what you need from it is in section 9.

## 0. The one idea

xcc is a **request system, not a smart proxy**. Claude Code speaks Anthropic; the upstream speaks OpenAI chat completions. xcc:

1. reads an Anthropic request, **translates** it, **sends** it once;
2. **streams** whatever comes back, translating each chunk **the moment it arrives**, to Anthropic events;
3. never decides anything on its own: **no retries, no fallbacks, no model lists, no repair passes, no heartbeats, no caching, no param guessing, no timeouts that cut a working stream.**

"Not to fail" means: **a translation step never aborts a request.** Unknown field? ignore. Missing field? default. Garbage chunk? skip it and keep going. Upstream returned an error? hand that error to the client faithfully (real status, real message) — do not hide it, do not retry it. Only a request body that is not JSON at all is rejected.

Everything below follows from that. If a feature is not needed to translate and relay, it does not exist.

Stack: Rust, three crates: **`ureq`** (send), **`yokio`** (owner's callback event loop: accept + worker pool), **`serde_json`**. Nothing else.

## 1. Ground rules for the agent

1. Phases in order (section 8). Don't start N+1 before N's "Done when" is green.
2. After each task: `cargo fmt && cargo clippy --all-targets -- -D warnings && cargo test`; one commit per task.
3. No `unsafe`; no `unwrap()/expect()`/panicking indexing outside tests.
4. No new dependency (record any exception in `docs/decisions.md`). No serde derive, clap, tracing, anyhow, thiserror, tokio.
5. Files ≤ ~400 lines. `translate/*` is pure (only `serde_json`; no I/O, clocks, config, logging).
6. Keep the Go tree until the last phase for A/B; tag `go-final` before deleting it.
7. **VERIFY** marks API details I could not confirm; spike them (Phase 0), note results in `docs/spikes.md`.
8. If you feel the urge to add a retry, fallback, repair, guard, or config key: stop. It is out of scope (section 10).

## 2. What is wrong with the Go version (and the dumb fix)

| ID | Problem | Evidence | Fix |
|----|---------|----------|-----|
| F1 | **Every failure is returned as 502 `api_error`.** Claude Code retries 5xx ~10× with backoff, so a plain upstream 400/401 looks like "stuck / network error" for minutes. Real message hidden. | `handleMessages` → `writeError(502)`; `EncodeError` always `api_error` | Pass the upstream status through with its message, Anthropic error shape (7.6). |
| F2 | Fallback loop retries on *every* error, even 400/401, even the same model (README example lists the primary as fallback). Doubles latency, hammers 429s. | `handleMessages` loop | **Delete fallbacks and retries entirely.** One request, one answer. |
| F3 | Pooled idle upstream connections go stale (mobile/NAT); Go does not replay a POST on a dead reused conn → random EOF "after a few messages". | `IdleConnTimeout 90s`, `MaxIdleConnsPerHost 20` | **No connection reuse upstream**: a fresh connection per request (`max_idle_connections(0)` or equivalent, VERIFY). No retry needed. |
| F4 | 90 s stream-idle timeout kills models that think silently. | `defaultStreamIdleTimeout` | Idle read timeout 600 s (only guards a dead socket); no post-finish timers. |
| F5 | Non-stream tool args that aren't valid JSON make `json.Marshal` fail → error → fallback chain → 502. | `json.RawMessage(arguments)` in `DecodeResponse` | Parse leniently; unparsable → `{}` (7.5). |
| F6 | `selectModel` returns the configured model for every request, so Claude Code's small background calls (titles, summaries) also hit the big slow model; README claims tier mapping works. | `selectModel` + its test | Only `claude*` names are replaced by `model`; other names pass through (7.3). **Behavior change.** |
| F7 | Unknown `finish_reason` (`content_filter`…) leaks as an invalid `stop_reason`. | `mapStopReason` default | Closed mapping (7.5). |
| F8 | `reasoning` (OpenRouter) ignored; only `reasoning_content` read. | `streamChunk` | Read both. |
| F9 | `/api/paas/v4`-style base URLs get a bogus extra `/v1`. | `EndpointPath` | Last segment `v<digits>` ⇒ no `/v1` (7.8). |
| F10 | `max` reasoning level sends nothing; `stop_sequences` > 4 → upstream 400. | `mapThinkingLevel`, `EncodeRequest` | Fix mapping; truncate stop list to 4. |
| F11 | No `/v1/messages/count_tokens`; `/v1/models` 502s when upstream lacks `/models`. | routes | Tiny local estimate; models falls back to the configured model (7.1). |
| F12 | Upstream API key is exported to `claude` as `ANTHROPIC_API_KEY`. | `main.go` | Use placeholder `xcc-proxy`. |
| F13 | In launch mode nothing is logged (TUI owns the terminal) so failures are invisible. | `main.go` | Log to `~/.xcc.log`, one line per request. |
| F14 | `Done()`/`Finished()`/post-finish grace logic and the goroutine+timer read loop are fragile. | `proxy.handleStream` | A plain blocking read loop: read line → translate → write → flush. |

Streams that arrive broken are not "failures" to fix: they are translated as far as they go (7.4).

## 3. Over-engineering to delete

| What | Where |
|------|-------|
| `InboundCodec`/`OutboundCodec`/`StreamDecoder` interfaces with one implementation each | `protocol/codec.go` |
| A whole IR that mirrors Anthropic types | `internal/ir` |
| `Safeguards`/`SafeguardResults`/`ProviderOptions` threaded everywhere and then stripped | ir, codecs, tests |
| 7-level `ThinkingLevel`+budget enum, override machinery | ir, `proxy.go` |
| `schemaCache` + RWMutex | `openai.go` |
| `fallback_models`, retry loop, `Finished()` interface hack, timers | `proxy.go` |
| Raw-map config editor with dot-path walking scattered through the code | `config.go` (keep the feature, make it small) |

## 4. Design

### 4.1 Cargo.toml
```toml
[package]
name = "xcc"
version = "2.0.0"
edition = "2021"

[dependencies]
ureq = { version = "3", default-features = false, features = ["rustls"] }
yokio = "0.1"
serde_json = "1"

[profile.release]
opt-level = 3
lto = "thin"
codegen-units = 1
strip = true
```
D2 fallback if `aws-lc-rs` won't build on Android/Termux (spike S1): `ureq = { version="3", default-features=false, features=["rustls-no-provider","rustls-webpki-roots"] }`, `rustls = { version="0.23", default-features=false, features=["ring","std"] }`, and `rustls::crypto::ring::default_provider().install_default().ok();` at the start of `main`. Don't enable `gzip` or `platform-verifier`.

### 4.2 Layout
```
src/main.rs        dispatch: config | help | run                (<120 lines)
src/cli.rs         flag parser, Go `flag` semantics (-x, --x, -x=v)
src/config.rs      load / save / env / expand / get / set / remove / URL resolve
src/log.rs         tiny logger (stderr, or file in launch mode) + request line
src/http.rs        minimal HTTP/1.1 server: read_request, write_json, SseWriter
src/server.rs      yokio accept loop, routes, auth, handlers
src/upstream.rs    ureq: one call, no policy
src/launch.rs      env + spawn claude + exit code
src/translate/{mod,request,response,stream,sse}.rs   pure
tests/support/mod.rs   fake upstream + SSE validator
```

### 4.3 Threads
```
yokio loop thread: watch(listener) → accept until WouldBlock → blocking_detached(conn job)
conn job (one OS thread per request): read request → translate → ureq send → relay → close
```
No reader threads, no channels, no timers. Responses are always `Connection: close` (no keep-alive races with Node). Each conn job runs inside `catch_unwind`; a panic returns 500 and the proxy lives on. All yokio calls stay in `server.rs` so they can be swapped for `std::thread` + blocking `accept()` in ~20 lines (D1) if the spike fails.

## 5. Behavior contract to preserve (from Go)

- CLI: `xcc` (launch claude through the proxy, args after `--` go to claude, exit with claude's code), `--no-launch`, `--config/-c`, `--port/-p` (0 = ephemeral), `--debug/-d`, `xcc config path|list|get|set|remove` (dotted keys for `env`), `xcc help`. Output lines `set k = v`, `removed k`, `(empty)`, errors prefixed `xcc: `.
- `~/.xcc.json` keys and env overrides (env wins; string values get `$VAR`/`${VAR}` expansion):

| key | env | default |
|-----|-----|---------|
| `bind` | `XCC_BIND` | `127.0.0.1` |
| `port` (string or number) | `XCC_PORT` | `3000` |
| `upstream_base_url` | `UPSTREAM_BASE_URL` | required |
| `upstream_api_key` | `UPSTREAM_API_KEY` | none |
| `auth_token` | `XCC_AUTH_TOKEN` | none |
| `model` | `XCC_MODEL` | none |
| `env` (object) | – | {} |
| `reasoning_override` | `XCC_REASONING_OVERRIDE` | `from-client` (`off|low|medium|high|xhigh|max|inherit|from-client`) |
| `debug` | `DEBUG` | false |

  `fallback_models` is no longer used; if present in an old file it is ignored and preserved on write. Unknown keys are always preserved. No new keys are added.
- Endpoints: `POST /v1/messages` (with or without `?beta=true`), `GET /v1/models`, `GET /health` → `{"status":"ok"}`, plus `POST /v1/messages/count_tokens`.
- Auth: if `auth_token` set, accept `Authorization: Bearer <t>` or `x-api-key: <t>`, else 401.
- Launcher env: inherited env minus `ANTHROPIC_BASE_URL|ANTHROPIC_API_KEY|ANTHROPIC_AUTH_TOKEN`, plus `ANTHROPIC_BASE_URL=http://<addr>`, `CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY=1`, `CLAUDE_CODE_AUTO_COMPACT_WINDOW=190000`, `CLAUDE_CODE_AUTO_MODE_SERVER=0`, `DISABLE_AUTOUPDATER=1`, `DISABLE_FEEDBACK_COMMAND=1`, `DISABLE_ERROR_REPORTING=1`, then `ANTHROPIC_AUTH_TOKEN=<auth_token>` if set else `ANTHROPIC_API_KEY=xcc-proxy`, then every `env` entry (expanded once).

## 6. Intentional changes vs Go (list them in the PR)
1. No fallbacks/retries; errors are relayed faithfully with correct status/type (F1, F2).
2. Fresh upstream connection per request (F3).
3. Model routing rule (F6).
4. `ANTHROPIC_API_KEY=xcc-proxy` placeholder (F12).
5. Launch mode logs to `~/.xcc.log`; always one summary line per request (F13).
6. Launch mode: if the port is busy, fall back to an ephemeral port instead of erroring.
7. `/v1/models` never fails; `/v1/messages/count_tokens` added.

## 7. Specification

### 7.1 HTTP server (`http.rs`, `server.rs`)
- Read with a 30 s read timeout until `\r\n\r\n` (cap 64 KiB headers). Body: `Content-Length` (cap 64 MiB) or `Transfer-Encoding: chunked` (decode, ignore extensions/trailers). `Expect: 100-continue` → write `HTTP/1.1 100 Continue\r\n\r\n`. One request per connection. After the body is read, clear the read timeout.
- Responses: `Connection: close`; JSON with `Content-Length`; SSE with `Content-Type: text/event-stream`, `Cache-Control: no-cache`, `X-Accel-Buffering: no`, flush after every frame, `set_nodelay(true)`. A failed write means the client left: stop and drop everything (closing the upstream body).
- Error JSON: `{"type":"error","error":{"type":T,"message":M}}`.
- Routes: `/health`; `/v1/models` (call upstream `/models`, translate `data[].id`; on any failure return the single configured `model` if set, else an empty list); `/v1/messages/count_tokens` → `{"input_tokens": max(1, ceil(bytes_of(system+messages+tools)/4))}`; `/v1/messages`; else 404 / 405.
- Accept loop: nonblocking `TcpListener` + `yokio::watch(.., READABLE, cb)`; `cb` drains `accept()` until `WouldBlock` (right for edge or level mode) and calls `yokio::blocking_detached(conn)`. No concurrency cap. **VERIFY** (S2).

### 7.2 Config (`config.rs`)
A static key table `(name, kind)`; the file is read as a `serde_json::Value` object, mutated, and written back pretty (2 spaces, trailing newline, sorted keys, mode 0600 on unix). Missing file = empty config. Invalid JSON = error naming the file. `fallback_models` input `a,b` (still accepted by `config set`) is stored as an array but unused. `$VAR` expansion for string fields; trim trailing `/` of the base URL.

### 7.3 Model routing
```
if model is set and request_model starts_with "claude" (case-insensitive) → model
else → request_model unchanged
```

### 7.4 Request translation (`translate/request.rs`) — Value in, Value out
Never fail on content. Only error: body not valid JSON, or `messages` missing/not an array → 400 `invalid_request_error`.
1. `model`; `stream`; if streaming add `"stream_options":{"include_usage":true}`.
2. `system`: string or blocks → join block texts with `"\n\n"`; omit if empty; single first `system` message.
3. Messages, in order. String content → as-is. `user` blocks: every `tool_result` → `{"role":"tool","tool_call_id":id,"content":text}` first (text = string, or text blocks joined `"\n"`, non-text blocks → `[image omitted]`; keep `content:""` when empty); then `text`/`image` → one `user` message (images → `{"type":"image_url","image_url":{"url":"data:<mt>;base64,<d>"|<url>}}`; all-text → plain string joined `"\n"`). `assistant`: texts joined `"\n"`; `tool_use` → `tool_calls[{id,type:"function",function:{name,arguments:<compact JSON of input, "{}" if missing>}}]`; `thinking` dropped; an assistant turn with nothing still emits `{"role":"assistant","content":""}` (Go behavior). Unknown block types and `cache_control` ignored.
4. `tools`: keep only entries with `input_schema` → `{"type":"function","function":{name,description?,parameters:normalize(schema)}}`; omit `tools` when empty.
5. `tool_choice`: auto→`"auto"`, any→`"required"`, none→`"none"`, tool→`{"type":"function","function":{"name":n}}`.
6. `temperature`, `top_p` passthrough; `stop_sequences` → `stop` (first 4, non-empty); `top_k` dropped; `max_tokens` → `max_tokens`.
7. Thinking → `reasoning_effort` (omit when off): `disabled`→off; `enabled` with `budget_tokens` ≥16384 high, ≥4096 medium, >0 low, else medium; any other/unknown type (e.g. `adaptive`) → medium; absent → omit. `reasoning_override`: `off`→off, `low|medium|high`→that, `xhigh|max`→high, `from-client|inherit|""`→untouched.
8. `normalize(schema)`, recursive through `properties`, `items`, `additionalProperties`, `anyOf/oneOf/allOf/prefixItems`, `$defs/definitions`, `not/if/then/else/contains`: delete `$schema`, delete keys whose value is `null`, delete `format:"uri"`, object nodes get `properties:{}` if missing and `required:[]` if missing/non-array. Missing schema → `{"type":"object","properties":{}}`.

### 7.5 Non-stream response (`translate/response.rs`)
Parse upstream as `Value`; read everything leniently.
- thinking block from `reasoning_content` or `reasoning` (`signature:""`); text from `content` (string, or array of `{type:text,text}` parts; null → none; `refusal` string → text); `tool_calls[]` (or legacy `function_call`) → `tool_use{id (missing→"call_<n>"), name, input}` where `input` = parse(arguments) if it is a JSON object, else the object inside a double-encoded string, else `{}`.
- `stop_reason`: `stop`→`end_turn`, `length`→`max_tokens`, `tool_calls|function_call`→`tool_use`, everything else/missing→`end_turn`; tools present and `end_turn` → `tool_use`.
- `usage` from `prompt_tokens|input_tokens` / `completion_tokens|output_tokens` (numbers or numeric strings), missing → estimate (`max(1, chars/4)`).
- Output `{"id","type":"message","role":"assistant","model","content":[…],"stop_reason","stop_sequence":null,"usage":{"input_tokens","output_tokens"}}`; `id` = upstream id (string or number) or `msg_xcc_<n>`.
- Upstream error relay (also used for streams that fail before the first byte): status = upstream status, `error.type` by status (400/422 `invalid_request_error`, 401 `authentication_error`, 403 `permission_error`, 404 `not_found_error`, 413 `request_too_large`, 429 `rate_limit_error`, 529/503 `overloaded_error`, other `api_error`), `message` = first of `error.message`, `message`, `detail`, `error`(string), else first 500 chars of the body. Copy the `retry-after` header if present. Transport failure (DNS/connect/TLS/IO before a response) → 502 `api_error` with the OS/ureq message.

### 7.6 Stream translator (`translate/stream.rs`) — pure, incremental, no waiting
```rust
pub struct Translator { /* … */ }
impl Translator {
    pub fn new(fallback_model: String) -> Self;
    pub fn feed(&mut self, chunk: &serde_json::Value) -> Vec<Event>;   // never fails
    pub fn finish(&mut self) -> Vec<Event>;                            // close everything, message_delta, message_stop
    pub fn started(&self) -> bool;
}
```
Per chunk (every field optional, `null` tolerated; unknown ignored):
1. Remember first `id`, `model`; remember top-level `usage` whenever present (even if `choices` is empty).
2. If top-level `error` exists → treat as a relayed error: if nothing has been emitted yet, caller returns the error response (7.5); otherwise emit an `error` event.
3. `delta = choices[0].delta` (else `choices[0].message`). Emit **immediately**:
   - `reasoning_content` or `reasoning` non-empty → `thinking_delta` (open a thinking block first, closing any open text/thinking block).
   - `content` non-empty (string or text parts) → `text_delta` (open a text block first, closing an open thinking block).
   - each `tool_calls[]` entry (or legacy `function_call` as index 0): key by `index` when numeric; otherwise by matching `id`; a new id without index → new key; no id and no index → last key. A new key opens a tool block **as soon as its name is known** (args seen before the name are held in memory and flushed right after the start); `arguments` strings are forwarded live as `input_json_delta` (objects are serialized first). The same id repeated on later chunks, or a later name, never starts a second block. Missing id → `call_<n>`. Tool blocks stay open until the end (parallel calls interleave by index, as the Go version already does and Claude Code accepts).
   - `finish_reason` string → store.
4. `message_start` is emitted lazily right before the first content event. `usage` there is `{input_tokens:0,output_tokens:0}`.
`finish()` (called on `[DONE]`, on EOF, or after any read error): close all open blocks (tool blocks in index order), emit `message_delta{stop_reason, usage{input_tokens, output_tokens}}` using seen usage or estimates, then `message_stop`. If nothing was ever emitted, emit `message_start` first so the client still gets a well-formed empty message. `stop_reason` uses the same mapping as 7.5. Tool args are **forwarded exactly as received** (no repair); a truncated stream simply ends as it ended.

If the read fails or the upstream closes early after bytes were sent: call `finish()` and end the response — don't invent errors, don't retry.

### 7.7 SSE reading (`translate/sse.rs`) and the relay loop
- Read raw bytes with `BufRead::read_until(b'\n')` over the ureq body reader; never decode to text before a full line exists (multi-byte characters can be split across TCP chunks). Strip one trailing `\r`.
- Per line: blank, `:`, `event:`, `id:`, `retry:` ignored; `data:` (optional one space) → payload; `[DONE]` → `finish()`; else `serde_json::from_slice`, on failure skip the line and continue.
- The relay loop is: `loop { read line → feed → write each event as SSE → flush }`. Nothing else.
- If the upstream answers a stream request with a non-SSE reply (`Content-Type` without `event-stream` and the body starts with `{`): read the whole body, relay it as an error (if non-2xx or it has `error`) or translate it as a non-stream response and re-emit it as events.
- HTTP 200 + SSE headers are written when the upstream response **headers** arrive with a 2xx status; any non-2xx is relayed as a normal JSON error response (7.5).

### 7.8 Upstream (`upstream.rs`)
One function: `send(url, key, body, stream) -> Result<ureq::Response, Transport(String)>`. No loop.
- `Agent` built once; **VERIFY names in ureq 3.x docs**: `http_status_as_error(false)` (we need error bodies), no redirects, `timeout_connect` 30 s, `timeout_per_read` 600 s, no global timeout, **no idle pooling** (set max idle connections to 0 / `max_idle_age` to zero; fresh connection each call).
- Headers: `Content-Type: application/json`, `Accept-Encoding: identity`, `Authorization: Bearer <key>` if a key exists; `Accept: text/event-stream` when streaming. Never forward `anthropic-*` headers.
- URL resolution: reject non-http(s), query, fragment, empty. Path segments: ends with `chat/completions` → as-is (models: strip it, add `/models`); last segment `chat` or `completions` → error; last segment matches `^[vV][0-9]+$` → `<base>/chat/completions` and `<base>/models`; else `<base>/v1/chat/completions` and `<base>/v1/models`. Tests:

| input | chat url |
|-------|----------|
| `https://api.openai.com` and `…/` | `…/v1/chat/completions` |
| `https://openrouter.ai/api` | `…/api/v1/chat/completions` |
| `https://openrouter.ai/api/v1` | `…/api/v1/chat/completions` |
| `https://gw.example.com/v2` and `/V2` | `…/v2/chat/completions` |
| `https://open.bigmodel.cn/api/paas/v4` | `…/api/paas/v4/chat/completions` |
| `…/v2/chat/completions/` | `…/v2/chat/completions` |
| `http://localhost:11434` | `…/v1/chat/completions` |
| `…/v2/chat`, `…/v2/completions`, `…?x=1`, `…#f`, `ftp://…`, empty | error |

### 7.9 Launcher and logging
- Bind first. Launch mode: `AddrInUse` → bind port 0 and log it; `--no-launch`: error.
- Spawn `claude` (args after `--`), inherit stdio, env per section 5. A thread (or `yokio::blocking`) waits and calls `std::process::exit(code)` (signal death → 128+sig). No signal handling code; the proxy has no state to flush. `NotFound` → print the Termux hint (`termux-fix-shebang $(which claude)` when `$PREFIX` contains `termux`) and exit 1.
- `--no-launch`: print `xcc listening on http://<addr>` to stderr and run.
- Logging: stderr in `--no-launch`; `~/.xcc.log` (append, truncate at 5 MB on start) in launch mode. One line per request: `req=7 claude-sonnet-4-5→nvidia/x stream=1 status=200 ttfb=830ms total=12.4s in=18211 out=412 stop=tool_use` (and `err="…"` on failure). `--debug` adds sizes and URLs. Never log keys or message text.

## 8. Phases

### Phase 0 — Spikes (throwaway, results in `docs/spikes.md`)
- **S1** build ureq with `rustls`, GET and POST an https URL on the owner's target (Termux aarch64 if possible); if `aws-lc-sys` fails apply D2.
- **S2** yokio: `watch` a nonblocking std `TcpListener`; 100 accepts; `blocking_detached` with 200 jobs sleeping 30 s (does the pool cap or queue?); a panic inside a job (does the runtime survive?). If any fails → D1: std accept thread + one thread per connection.
- **S3** ureq: against a local fake server — 4xx/5xx bodies readable with `http_status_as_error(false)`; `body.as_reader()` + `read_until` yields SSE lines incrementally; `timeout_per_read` error kind; no body-size limit on `as_reader()`; how to disable connection pooling; exact builder method names.
- Done when: answers recorded; any plan API name that differs is patched.

### Phase 1 — Scaffold + config
`Cargo.toml`, CI (fmt, clippy `-D warnings`, test on ubuntu+macos), `log.rs`, `config.rs`, `cli.rs`, `main.rs` (`config`/`help`). Port every test in `internal/config/config_test.go`; add the URL table, numeric `port`, `$VAR` expansion, unknown-key preservation.
Done when: scripted `xcc config set/get/list/remove` output matches the Go binary.

### Phase 2 — HTTP server
`http.rs` (+ unit tests on a `TcpStream` pair: fragmented headers, chunked body, `Expect: 100-continue`, oversize header/body), `server.rs` accept loop, `/health`, `/v1/models`, `count_tokens`, 404/405, auth, `catch_unwind`.
Done when: `curl localhost:3000/health` works, 100 parallel curls succeed, an injected panic yields 500 and the server keeps serving.

### Phase 3 — Request/response translation (non-stream)
`translate/request.rs`, `translate/response.rs`, `upstream.rs`, wire `POST /v1/messages` non-stream to a fake upstream. Tests: Go cases (system blocks; thinking 8000→medium; tool_choice any/tool; empty tool_result content kept as `""`; thinking-only assistant turn kept; recursive schema normalization incl. `anyOf` and `$defs`; image → data URL; text-only parts collapse) plus: unknown fields ignored; `stop_sequences` truncated to 4; `max` override → `high`; `reasoning` field; missing `usage` estimated; invalid/empty tool args → `{}`; numeric id; `content_filter` → `end_turn`; upstream 400/401/429/500 relayed with status, type, message, `retry-after`; transport failure → 502.
Done when: golden request/response pairs in `tests/golden/` pass.

### Phase 4 — Streaming
`translate/sse.rs`, `translate/stream.rs`, the relay loop. Tests (translator + e2e, all run through the SSE validator): text; thinking→text; tool call without id; synthesized id then real id; parallel interleaved tools keep their own args; repeated id every chunk; missing `index`; name after args; usage chunk after the finish chunk; empty `choices`; `reasoning` field; stream cut mid-text and mid-tool (ends cleanly via `finish()`); no `[DONE]` (EOF); non-SSE reply to a stream request; garbage line skipped; CRLF; a multi-byte character split one byte at a time; a 2 MiB line; client disconnect mid-stream (relay stops, upstream body dropped).
SSE validator (in `tests/support`): first event `message_start`; every `content_block_start` has a matching `stop` before `message_delta`; deltas only for open blocks with matching types; `message_delta` then `message_stop` last; every `data:` is valid JSON.
Done when: all green and validated; a 5-minute silent upstream (read timeout shortened in the test) still ends cleanly.

### Phase 5 — Launcher
`launch.rs`, request log line, README (install/build commands, "read `~/.xcc.log`").
Done when: a stub `claude` script that prints its env and exits 3 makes `xcc` exit 3 with every variable from section 5 present; the log file is created and truncated above 5 MB.

### Phase 6 — Verify and cut over
1. With a real `claude` and the owner's upstream: plain chat; 30 consecutive tool-using prompts without restart; Esc during a tool call then continue; `/compact`; a long-thinking prompt; wrong API key shows a clear 401 message at once; a brief network drop mid-stream gives a clean end/error and the next prompt works; a haiku-tier request goes to the small model when `ANTHROPIC_DEFAULT_HAIKU_MODEL` is set.
2. A/B 20 recorded requests through the Go and Rust binaries against the fake upstream; the diffs must only be the changes in section 6.
3. Tag `go-final`, remove the Go tree, release workflow (linux/macOS, x86_64/aarch64, tarball + sha256), `cargo install --path .` documented.
Done when: the owner confirms the stalls and network errors are gone.

## 9. Notes from `anthropic-proxy-rs` (you can't see it)
Take: the URL rule "last segment `v<digits>` ⇒ no extra `/v1`" (+ its edge-case tests); reading both `reasoning` and `reasoning_content`; flattening array `tool_result.content` by joining text parts; ignoring unknown request fields; tests that split an SSE frame across two TCP chunks.
Don't take: strict typed structs for upstream JSON (one missing `usage` or `index` kills the response/chunk — use `Value`); `from_utf8_lossy` per chunk; splitting SSE only on `"\n\n"`; starting a tool block only when a chunk has an `id`; a 300 s total timeout on streams; `panic="abort"`; its multi-layer architecture, Prometheus, daemonize, retries/failover.

## 10. Out of scope — do not build
Retries, fallback models, `model_map`, param downgrade, message repair (orphan tool calls), tool-name mapping, tool-arg repair in streams, heartbeat `ping`s, idle/first-byte timeouts beyond the read timeout, billing-header stripping, `xcc doctor`, concurrency caps, response caching, other protocols, daemon mode, metrics, HTTP/2, TLS server, hot reload, async/await.
If real use later shows one of these is needed (the likeliest: heartbeat pings for very long silent thinking, and repairing orphan tool calls after an interrupt), the owner will ask — each is a small, isolated addition.

## 11. Open points
| # | Item | Handling |
|---|------|----------|
| D1 | yokio is 0.1.x: `AsSource` coverage for std `TcpListener`, pool limits, panic isolation unknown | Phase 0 S2; yokio confined to `server.rs`; fallback is std threads |
| D2 | TLS provider on Android | Phase 0 S1; ring fallback in 4.1 |
| D3 | `Value` instead of derive structs | upstream JSON is untrusted; keeps everything lenient |
| D4 | `Connection: close` everywhere + no upstream pooling | removes stale-connection failures without retries |
| R1 | Interleaved open tool blocks are non-standard | same as the Go version, which works with Claude Code; revisit only if a real run shows a problem |

## 12. Definition of done
3 dependencies (4 only if D2 triggers), no `unsafe`, clippy clean, ~2k lines excluding tests; Go tests ported or consciously replaced; every streaming test passes the SSE validator; Phase 6 checklist passes on the owner's setup.

