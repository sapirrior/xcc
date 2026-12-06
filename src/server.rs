use crate::config::{self, Config};
use crate::http::{self, ReadError, Request, SseWriter};
use crate::log::{Logger, RequestLog};
use crate::translate::{
    request as tr_req, response as tr_resp,
    sse::{self, SseLine},
    stream::Translator,
};
use crate::upstream::Upstream;
use serde_json::{json, Value};
use std::io::{BufRead, BufReader, ErrorKind, Read};
use std::net::{SocketAddr, TcpListener, TcpStream};
use std::sync::Arc;
use std::time::Instant;

#[derive(Clone)]
pub struct AppState {
    pub cfg: Config,
    pub chat_url: String,
    pub models_url: String,
    pub logger: Logger,
    pub upstream: Upstream,
    pub panic_on_test_route: bool,
}

impl AppState {
    pub fn new(cfg: Config, logger: Logger) -> Result<Self, String> {
        let (chat_url, models_url) = config::resolve_urls(&cfg.upstream_base_url)?;
        Ok(Self {
            cfg,
            chat_url,
            models_url,
            logger,
            upstream: Upstream::new(),
            panic_on_test_route: false,
        })
    }
}

pub fn bind_listener(
    bind: &str,
    port: u16,
    fallback_ephemeral: bool,
) -> Result<(TcpListener, SocketAddr), String> {
    let primary = format!("{bind}:{port}");
    let listener = match TcpListener::bind(&primary) {
        Ok(l) => l,
        Err(e) if fallback_ephemeral && e.kind() == ErrorKind::AddrInUse && port != 0 => {
            TcpListener::bind(format!("{bind}:0")).map_err(|e2| format!("bind {bind}:0: {e2}"))?
        }
        Err(e) => return Err(format!("bind {primary}: {e}")),
    };
    listener
        .set_nonblocking(true)
        .map_err(|e| format!("set_nonblocking: {e}"))?;
    let addr = listener
        .local_addr()
        .map_err(|e| format!("local_addr: {e}"))?;
    Ok((listener, addr))
}

pub fn serve(listener: TcpListener, state: Arc<AppState>) -> Result<(), String> {
    let rt = yokio::Runtime::new().map_err(|e| format!("yokio runtime: {e}"))?;
    let listener = Arc::new(listener);
    rt.run_with(move || {
        let ln = Arc::clone(&listener);
        let st = Arc::clone(&state);
        let _watch = yokio::watch(
            listener.as_ref(),
            yokio::Interest::READABLE,
            move |_| loop {
                match ln.accept() {
                    Ok((stream, _)) => {
                        let st_conn = Arc::clone(&st);
                        yokio::blocking_detached(move || {
                            serve_connection(stream, &st_conn);
                        });
                    }
                    Err(e) if e.kind() == ErrorKind::WouldBlock => break,
                    Err(e) => {
                        st.logger.debug(&format!("accept error: {e}"));
                        break;
                    }
                }
            },
        );
    })
    .map_err(|e| format!("yokio run_with: {e}"))
}

fn serve_connection(mut stream: TcpStream, state: &AppState) {
    let mut err_stream = stream.try_clone().ok();
    let res = std::panic::catch_unwind(std::panic::AssertUnwindSafe(|| {
        handle_connection(&mut stream, state);
    }));
    if res.is_err() {
        state.logger.info("panic in connection handler");
        if let Some(ref mut es) = err_stream {
            let _ = http::write_error(es, 500, "api_error", "internal server error", &[]);
        }
    }
}

fn handle_connection(stream: &mut TcpStream, state: &AppState) {
    let req = match http::read_request(stream) {
        Ok(r) => r,
        Err(ReadError::TooLarge(status, msg)) => {
            let _ = http::write_error(stream, status, "invalid_request_error", msg, &[]);
            return;
        }
        Err(ReadError::BadRequest(msg)) => {
            let _ = http::write_error(stream, 400, "invalid_request_error", msg, &[]);
            return;
        }
        Err(ReadError::Io(e)) => {
            state.logger.debug(&format!("read error: {e}"));
            return;
        }
    };

    if state.panic_on_test_route && req.path == "/__panic" {
        panic!("injected test panic");
    }

    match (req.method.as_str(), req.path.as_str()) {
        ("GET", "/health") => {
            let _ = http::write_json(stream, 200, &[], &json!({"status": "ok"}));
        }
        (_, "/health") => {
            let _ = http::write_error(
                stream,
                405,
                "invalid_request_error",
                "method not allowed",
                &[],
            );
        }
        ("GET", "/v1/models") => {
            if !check_auth(&req, &state.cfg, stream) {
                return;
            }
            handle_models(stream, state);
        }
        (_, "/v1/models") => {
            let _ = http::write_error(
                stream,
                405,
                "invalid_request_error",
                "method not allowed",
                &[],
            );
        }
        ("POST", "/v1/messages/count_tokens") => {
            if !check_auth(&req, &state.cfg, stream) {
                return;
            }
            handle_count_tokens(&req, stream);
        }
        (_, "/v1/messages/count_tokens") => {
            let _ = http::write_error(
                stream,
                405,
                "invalid_request_error",
                "method not allowed",
                &[],
            );
        }
        ("POST", "/v1/messages") => {
            if !check_auth(&req, &state.cfg, stream) {
                return;
            }
            // Clone stream for handle_messages (SseWriter takes ownership)
            if let Ok(owned) = stream.try_clone() {
                handle_messages(&req, owned, state);
            }
        }
        (_, "/v1/messages") => {
            let _ = http::write_error(
                stream,
                405,
                "invalid_request_error",
                "method not allowed",
                &[],
            );
        }
        _ => {
            let _ = http::write_error(stream, 404, "not_found_error", "not found", &[]);
        }
    }
}

fn check_auth(req: &Request, cfg: &Config, stream: &mut TcpStream) -> bool {
    if cfg.auth_token.is_empty() {
        return true;
    }
    let provided = req
        .header("authorization")
        .or_else(|| req.header("x-api-key"));
    let Some(raw) = provided else {
        let _ = http::write_error(
            stream,
            401,
            "authentication_error",
            "missing authentication",
            &[],
        );
        return false;
    };
    let token = raw.strip_prefix("Bearer ").unwrap_or(raw);
    if token != cfg.auth_token {
        let _ = http::write_error(
            stream,
            401,
            "authentication_error",
            "invalid authentication token",
            &[],
        );
        return false;
    }
    true
}

fn handle_models(stream: &mut TcpStream, state: &AppState) {
    let ids = state
        .upstream
        .fetch_models(&state.models_url, &state.cfg.upstream_api_key)
        .unwrap_or_else(|| {
            if state.cfg.model.is_empty() {
                Vec::new()
            } else {
                vec![state.cfg.model.clone()]
            }
        });
    let data: Vec<Value> = ids
        .iter()
        .map(|id| {
            json!({
                "id": id,
                "type": "model",
                "display_name": id,
                "created_at": "1970-01-01T00:00:00Z"
            })
        })
        .collect();
    let first_id = ids
        .first()
        .cloned()
        .map(Value::String)
        .unwrap_or(Value::Null);
    let last_id = ids
        .last()
        .cloned()
        .map(Value::String)
        .unwrap_or(Value::Null);
    let _ = http::write_json(
        stream,
        200,
        &[],
        &json!({
            "data": data,
            "has_more": false,
            "first_id": first_id,
            "last_id": last_id,
        }),
    );
}

fn handle_count_tokens(req: &Request, stream: &mut TcpStream) {
    let val: Value = match serde_json::from_slice(&req.body) {
        Ok(v) => v,
        Err(e) => {
            let _ = http::write_error(
                stream,
                400,
                "invalid_request_error",
                &format!("invalid json: {e}"),
                &[],
            );
            return;
        }
    };
    let mut bytes = 0usize;
    for key in ["system", "messages", "tools"] {
        if let Some(v) = val.get(key) {
            if let Ok(s) = serde_json::to_string(v) {
                bytes += s.len();
            }
        }
    }
    let tokens = bytes.div_ceil(4).max(1);
    let _ = http::write_json(stream, 200, &[], &json!({ "input_tokens": tokens }));
}

fn handle_messages(req: &Request, mut stream: TcpStream, state: &AppState) {
    let req_id = state.logger.next_req_id();
    let t0 = Instant::now();

    let tr = match tr_req::translate(&req.body, &state.cfg.model, &state.cfg.reasoning_override) {
        Ok(t) => t,
        Err(e) => {
            state.logger.log_request(&RequestLog {
                id: req_id,
                req_model: "-",
                upstream_model: "-",
                stream: false,
                status: 400,
                ttfb: t0.elapsed(),
                total: t0.elapsed(),
                input_tokens: 0,
                output_tokens: 0,
                stop_reason: "-",
                err: Some(&e),
                url: state.logger.is_debug().then_some(state.chat_url.as_str()),
                req_bytes: req.body.len(),
            });
            let _ = http::write_error(&mut stream, 400, "invalid_request_error", &e, &[]);
            return;
        }
    };

    let up_bytes = serde_json::to_vec(&tr.body).unwrap_or_else(|_| b"{}".to_vec());
    let mut up_resp = match state.upstream.send(
        &state.chat_url,
        &state.cfg.upstream_api_key,
        &up_bytes,
        tr.stream,
    ) {
        Ok(r) => r,
        Err(e) => {
            let dt = t0.elapsed();
            state.logger.log_request(&RequestLog {
                id: req_id,
                req_model: &tr.req_model,
                upstream_model: &tr.upstream_model,
                stream: tr.stream,
                status: 502,
                ttfb: dt,
                total: dt,
                input_tokens: 0,
                output_tokens: 0,
                stop_reason: "-",
                err: Some(&e),
                url: state.logger.is_debug().then_some(state.chat_url.as_str()),
                req_bytes: up_bytes.len(),
            });
            let _ = http::write_error(&mut stream, 502, "api_error", &e, &[]);
            return;
        }
    };

    let ttfb = t0.elapsed();
    let status = up_resp.status().as_u16();
    let retry_after = up_resp
        .headers()
        .get("retry-after")
        .and_then(|v| v.to_str().ok())
        .map(str::to_string);

    if !(200..300).contains(&status) {
        let err_body = read_body_capped(up_resp.body_mut().as_reader(), 1024 * 1024);
        let (st, etype, msg) = tr_resp::translate_error(status, &err_body);
        let extra: Vec<(&str, &str)> = retry_after
            .as_deref()
            .map(|v| vec![("Retry-After", v)])
            .unwrap_or_default();
        state.logger.log_request(&RequestLog {
            id: req_id,
            req_model: &tr.req_model,
            upstream_model: &tr.upstream_model,
            stream: tr.stream,
            status: st,
            ttfb,
            total: t0.elapsed(),
            input_tokens: 0,
            output_tokens: 0,
            stop_reason: "-",
            err: Some(&msg),
            url: state.logger.is_debug().then_some(state.chat_url.as_str()),
            req_bytes: up_bytes.len(),
        });
        let _ = http::write_error(&mut stream, st, etype, &msg, &extra);
        return;
    }

    if tr.stream {
        handle_stream(
            req_id,
            t0,
            ttfb,
            &tr,
            up_bytes.len(),
            up_resp,
            stream,
            state,
        );
        return;
    }

    let body_bytes = read_body_capped(up_resp.body_mut().as_reader(), http::MAX_BODY_BYTES);
    let parsed: Value = serde_json::from_slice(&body_bytes).unwrap_or(Value::Null);
    if parsed.get("error").is_some_and(|e| !e.is_null()) {
        let (_, etype, msg) = tr_resp::translate_error(502, &body_bytes);
        state.logger.log_request(&RequestLog {
            id: req_id,
            req_model: &tr.req_model,
            upstream_model: &tr.upstream_model,
            stream: tr.stream,
            status: 502,
            ttfb,
            total: t0.elapsed(),
            input_tokens: 0,
            output_tokens: 0,
            stop_reason: "-",
            err: Some(&msg),
            url: state.logger.is_debug().then_some(state.chat_url.as_str()),
            req_bytes: up_bytes.len(),
        });
        let _ = http::write_error(&mut stream, 502, etype, &msg, &[]);
        return;
    }

    let out = tr_resp::translate_non_stream(&parsed, &tr.upstream_model, tr.input_chars);
    state.logger.log_request(&RequestLog {
        id: req_id,
        req_model: &tr.req_model,
        upstream_model: &tr.upstream_model,
        stream: tr.stream,
        status: 200,
        ttfb,
        total: t0.elapsed(),
        input_tokens: out.input_tokens,
        output_tokens: out.output_tokens,
        stop_reason: &out.stop_reason,
        err: None,
        url: state.logger.is_debug().then_some(state.chat_url.as_str()),
        req_bytes: up_bytes.len(),
    });
    let _ = http::write_json(&mut stream, 200, &[], &out.body);
}

#[allow(clippy::too_many_arguments)]
fn handle_stream(
    req_id: u64,
    t0: Instant,
    ttfb: std::time::Duration,
    tr: &tr_req::TranslatedRequest,
    req_bytes: usize,
    mut up_resp: ureq::http::Response<ureq::Body>,
    mut stream: TcpStream,
    state: &AppState,
) {
    let is_sse = up_resp
        .headers()
        .get("content-type")
        .and_then(|v| v.to_str().ok())
        .is_some_and(|ct| ct.to_ascii_lowercase().contains("event-stream"));

    if !is_sse {
        let body_bytes = read_body_capped(up_resp.body_mut().as_reader(), http::MAX_BODY_BYTES);
        let trimmed = body_bytes
            .iter()
            .position(|b| !b.is_ascii_whitespace())
            .map_or(&[][..], |i| &body_bytes[i..]);
        if trimmed.starts_with(b"{") {
            let parsed: Value = serde_json::from_slice(&body_bytes).unwrap_or(Value::Null);
            if parsed.get("error").is_some_and(|e| !e.is_null()) {
                let (_, etype, msg) = tr_resp::translate_error(502, &body_bytes);
                state.logger.log_request(&RequestLog {
                    id: req_id,
                    req_model: &tr.req_model,
                    upstream_model: &tr.upstream_model,
                    stream: true,
                    status: 502,
                    ttfb,
                    total: t0.elapsed(),
                    input_tokens: 0,
                    output_tokens: 0,
                    stop_reason: "-",
                    err: Some(&msg),
                    url: state.logger.is_debug().then_some(state.chat_url.as_str()),
                    req_bytes,
                });
                let _ = http::write_error(&mut stream, 502, etype, &msg, &[]);
                return;
            }
            let out = tr_resp::translate_non_stream(&parsed, &tr.upstream_model, tr.input_chars);
            let Ok(mut sse) = SseWriter::start(stream) else {
                return;
            };
            let _ = emit_non_stream_as_sse(&mut sse, &out.body);
            state.logger.log_request(&RequestLog {
                id: req_id,
                req_model: &tr.req_model,
                upstream_model: &tr.upstream_model,
                stream: true,
                status: 200,
                ttfb,
                total: t0.elapsed(),
                input_tokens: out.input_tokens,
                output_tokens: out.output_tokens,
                stop_reason: &out.stop_reason,
                err: None,
                url: state.logger.is_debug().then_some(state.chat_url.as_str()),
                req_bytes,
            });
            return;
        }
    }

    let Ok(mut sse) = SseWriter::start(stream) else {
        return;
    };
    let mut reader = BufReader::new(up_resp.body_mut().as_reader());
    let mut translator = Translator::new(tr.upstream_model.clone(), tr.input_chars);
    let mut line = Vec::with_capacity(4096);

    loop {
        line.clear();
        match reader.read_until(b'\n', &mut line) {
            Ok(0) => break,
            Err(e) => {
                state.logger.debug(&format!("stream read error: {e}"));
                break;
            }
            Ok(_) => match sse::parse_line(&line) {
                None => {}
                Some(SseLine::Done) => break,
                Some(SseLine::Chunk(chunk)) => {
                    for ev in translator.feed(&chunk) {
                        if sse.send(ev.name, &ev.data).is_err() {
                            return;
                        }
                    }
                }
            },
        }
    }

    for ev in translator.finish() {
        if sse.send(ev.name, &ev.data).is_err() {
            return;
        }
    }

    let (in_tok, out_tok) = translator.resolved_usage();
    state.logger.log_request(&RequestLog {
        id: req_id,
        req_model: &tr.req_model,
        upstream_model: &tr.upstream_model,
        stream: true,
        status: 200,
        ttfb,
        total: t0.elapsed(),
        input_tokens: in_tok,
        output_tokens: out_tok,
        stop_reason: translator.resolved_stop_reason(),
        err: None,
        url: state.logger.is_debug().then_some(state.chat_url.as_str()),
        req_bytes,
    });
}

fn emit_non_stream_as_sse(sse: &mut SseWriter, body: &Value) -> std::io::Result<()> {
    let msg_id = body
        .get("id")
        .and_then(Value::as_str)
        .unwrap_or("msg_xcc_1");
    let model = body.get("model").and_then(Value::as_str).unwrap_or("");
    sse.send(
        "message_start",
        &json!({
            "type": "message_start",
            "message": {
                "id": msg_id,
                "type": "message",
                "role": "assistant",
                "model": model,
                "content": [],
                "stop_reason": Value::Null,
                "stop_sequence": Value::Null,
                "usage": { "input_tokens": 0, "output_tokens": 0 }
            }
        }),
    )?;
    if let Some(blocks) = body.get("content").and_then(Value::as_array) {
        for (idx, b) in blocks.iter().enumerate() {
            let btype = b.get("type").and_then(Value::as_str).unwrap_or("");
            match btype {
                "thinking" => {
                    let t = b.get("thinking").and_then(Value::as_str).unwrap_or("");
                    sse.send(
                        "content_block_start",
                        &json!({"type":"content_block_start","index":idx,"content_block":{"type":"thinking","thinking":""}}),
                    )?;
                    sse.send(
                        "content_block_delta",
                        &json!({"type":"content_block_delta","index":idx,"delta":{"type":"thinking_delta","thinking":t}}),
                    )?;
                    sse.send(
                        "content_block_stop",
                        &json!({"type":"content_block_stop","index":idx}),
                    )?;
                }
                "text" => {
                    let t = b.get("text").and_then(Value::as_str).unwrap_or("");
                    sse.send(
                        "content_block_start",
                        &json!({"type":"content_block_start","index":idx,"content_block":{"type":"text","text":""}}),
                    )?;
                    sse.send(
                        "content_block_delta",
                        &json!({"type":"content_block_delta","index":idx,"delta":{"type":"text_delta","text":t}}),
                    )?;
                    sse.send(
                        "content_block_stop",
                        &json!({"type":"content_block_stop","index":idx}),
                    )?;
                }
                "tool_use" => {
                    let tid = b.get("id").and_then(Value::as_str).unwrap_or("call_0");
                    let name = b.get("name").and_then(Value::as_str).unwrap_or("");
                    let args = b
                        .get("input")
                        .and_then(|v| serde_json::to_string(v).ok())
                        .unwrap_or_else(|| "{}".to_string());
                    sse.send(
                        "content_block_start",
                        &json!({"type":"content_block_start","index":idx,"content_block":{"type":"tool_use","id":tid,"name":name,"input":{}}}),
                    )?;
                    sse.send(
                        "content_block_delta",
                        &json!({"type":"content_block_delta","index":idx,"delta":{"type":"input_json_delta","partial_json":args}}),
                    )?;
                    sse.send(
                        "content_block_stop",
                        &json!({"type":"content_block_stop","index":idx}),
                    )?;
                }
                _ => {}
            }
        }
    }
    sse.send(
        "message_delta",
        &json!({
            "type": "message_delta",
            "delta": {
                "stop_reason": body.get("stop_reason").cloned().unwrap_or(json!("end_turn")),
                "stop_sequence": Value::Null
            },
            "usage": body.get("usage").cloned().unwrap_or(json!({"input_tokens":1,"output_tokens":1}))
        }),
    )?;
    sse.send("message_stop", &json!({"type": "message_stop"}))
}

fn read_body_capped<R: Read>(mut reader: R, cap: usize) -> Vec<u8> {
    let mut out = Vec::new();
    let mut buf = [0u8; 8192];
    while out.len() < cap {
        let max_read = (cap - out.len()).min(buf.len());
        match reader.read(&mut buf[..max_read]) {
            Ok(0) | Err(_) => break,
            Ok(n) => out.extend_from_slice(&buf[..n]),
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::{Read, Write};
    use std::thread;

    fn start_test_server(mut cfg: Config, panic_route: bool) -> SocketAddr {
        cfg.upstream_base_url = "http://127.0.0.1:9".to_string();
        let mut st = AppState::new(cfg, Logger::stderr(false)).unwrap();
        st.panic_on_test_route = panic_route;
        let (ln, addr) = bind_listener("127.0.0.1", 0, false).unwrap();
        let st = Arc::new(st);
        thread::spawn(move || {
            let _ = serve(ln, st);
        });
        thread::sleep(std::time::Duration::from_millis(30));
        addr
    }

    fn raw_req(addr: SocketAddr, req: &str) -> (u16, String) {
        let mut s = TcpStream::connect(addr).unwrap();
        s.write_all(req.as_bytes()).unwrap();
        let mut out = String::new();
        s.read_to_string(&mut out).unwrap();
        let status: u16 = out
            .lines()
            .next()
            .unwrap()
            .split_whitespace()
            .nth(1)
            .unwrap()
            .parse()
            .unwrap();
        let body = out.split("\r\n\r\n").nth(1).unwrap_or("").to_string();
        (status, body)
    }

    #[test]
    fn health_models_count_tokens_auth_and_panic_recovery() {
        let cfg = Config {
            auth_token: "secret".to_string(),
            model: "fallback-model".to_string(),
            ..Default::default()
        };
        let addr = start_test_server(cfg, true);

        let (s, b) = raw_req(addr, "GET /health HTTP/1.1\r\nHost: x\r\n\r\n");
        assert_eq!(s, 200);
        assert!(b.contains("\"ok\""));

        let (s, _) = raw_req(addr, "GET /v1/models HTTP/1.1\r\nHost: x\r\n\r\n");
        assert_eq!(s, 401);

        let (s, b) = raw_req(
            addr,
            "GET /v1/models HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer secret\r\n\r\n",
        );
        assert_eq!(s, 200);
        assert!(b.contains("fallback-model"));

        let payload = r#"{"messages":[{"role":"user","content":"hello world!"}]}"#;
        let (s, b) = raw_req(
            addr,
            &format!(
                "POST /v1/messages/count_tokens HTTP/1.1\r\nHost: x\r\nx-api-key: secret\r\nContent-Length: {}\r\n\r\n{}",
                payload.len(),
                payload
            ),
        );
        assert_eq!(s, 200);
        assert!(b.contains("input_tokens"));

        // Injected panic returns 500 and server stays alive
        let (s, _) = raw_req(addr, "GET /__panic HTTP/1.1\r\nHost: x\r\n\r\n");
        assert_eq!(s, 500);
        let (s, _) = raw_req(addr, "GET /health HTTP/1.1\r\nHost: x\r\n\r\n");
        assert_eq!(s, 200);

        // 404 & 405
        let (s, _) = raw_req(addr, "GET /nope HTTP/1.1\r\nHost: x\r\n\r\n");
        assert_eq!(s, 404);
        let (s, _) = raw_req(addr, "POST /health HTTP/1.1\r\nHost: x\r\n\r\n");
        assert_eq!(s, 405);
    }

    #[test]
    fn parallel_100_health_requests() {
        let addr = start_test_server(Config::default(), false);
        let handles: Vec<_> = (0..100)
            .map(|_| {
                thread::spawn(move || {
                    let (s, _) = raw_req(addr, "GET /health HTTP/1.1\r\nHost: x\r\n\r\n");
                    assert_eq!(s, 200);
                })
            })
            .collect();
        for h in handles {
            h.join().unwrap();
        }
    }

    #[test]
    fn non_stream_messages_and_error_relay() {
        let fake_up = TcpListener::bind("127.0.0.1:0").unwrap();
        let up_addr = fake_up.local_addr().unwrap();
        thread::spawn(move || {
            for (idx, mut s) in fake_up.incoming().flatten().take(3).enumerate() {
                let mut req_buf = [0u8; 4096];
                let _ = s.read(&mut req_buf);
                let resp = match idx {
                    0 => {
                        let body = r#"{"id":"chatcmpl-1","model":"nvidia/x","choices":[{"message":{"role":"assistant","content":"hi!"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}"#;
                        format!(
                            "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\n\r\n{}",
                            body.len(),
                            body
                        )
                    }
                    1 => {
                        let body = r#"{"error":{"message":"slow down"}}"#;
                        format!(
                            "HTTP/1.1 429 Too Many Requests\r\nRetry-After: 7\r\nContent-Length: {}\r\n\r\n{}",
                            body.len(),
                            body
                        )
                    }
                    _ => {
                        let body = r#"{"error":{"message":"invalid key"}}"#;
                        format!(
                            "HTTP/1.1 401 Unauthorized\r\nContent-Length: {}\r\n\r\n{}",
                            body.len(),
                            body
                        )
                    }
                };
                let _ = s.write_all(resp.as_bytes());
            }
        });

        let cfg = Config {
            upstream_base_url: format!("http://{up_addr}"),
            model: "nvidia/x".to_string(),
            ..Default::default()
        };
        let st = Arc::new(AppState::new(cfg, Logger::stderr(false)).unwrap());
        let (ln, addr) = bind_listener("127.0.0.1", 0, false).unwrap();
        thread::spawn(move || {
            let _ = serve(ln, st);
        });
        thread::sleep(std::time::Duration::from_millis(30));

        let payload =
            r#"{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hello"}]}"#;
        let req_str = format!(
            "POST /v1/messages HTTP/1.1\r\nHost: x\r\nContent-Length: {}\r\n\r\n{}",
            payload.len(),
            payload
        );

        let (s0, b0) = raw_req(addr, &req_str);
        assert_eq!(s0, 200);
        let v0: Value = serde_json::from_str(&b0).unwrap();
        assert_eq!(v0["content"][0]["text"], "hi!");
        assert_eq!(v0["usage"]["input_tokens"], 10);

        let (s1, b1) = raw_req(addr, &req_str);
        assert_eq!(s1, 429);
        assert!(b1.contains("rate_limit_error"));
        assert!(b1.contains("slow down"));

        let (s2, b2) = raw_req(addr, &req_str);
        assert_eq!(s2, 401);
        assert!(b2.contains("authentication_error"));
    }
}
