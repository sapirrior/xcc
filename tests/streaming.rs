mod support;

use serde_json::{json, Value};
use std::io::{Read, Write};
use std::net::{SocketAddr, TcpListener, TcpStream};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::thread;
use std::time::Duration;
use support::{parse_raw_sse, validate_sse_events};
use xcc::config::Config;
use xcc::log::Logger;
use xcc::server::{bind_listener, serve, AppState};
use xcc::translate::stream::Translator;

fn run_translator(chunks: &[Value]) -> Vec<(String, String)> {
    let mut tr = Translator::new("nvidia/x".into(), 40);
    let mut out = Vec::new();
    for c in chunks {
        for ev in tr.feed(c) {
            out.push((
                ev.name.to_string(),
                serde_json::to_string(&ev.data).unwrap(),
            ));
        }
    }
    for ev in tr.finish() {
        out.push((
            ev.name.to_string(),
            serde_json::to_string(&ev.data).unwrap(),
        ));
    }
    validate_sse_events(&out).expect("SSE validator failed");
    out
}

#[test]
fn stream_text_thinking_and_reasoning_field() {
    let evs = run_translator(&[
        json!({"id":"1","choices":[{"delta":{"reasoning":"think1"}}]}),
        json!({"choices":[{"delta":{"reasoning_content":"think2"}}]}),
        json!({"choices":[{"delta":{"content":"hello"}}]}),
        json!({"choices":[{"delta":{},"finish_reason":"stop"}]}),
        json!({"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":34}}),
    ]);
    let last_delta: Value = serde_json::from_str(&evs[evs.len() - 2].1).unwrap();
    assert_eq!(last_delta["delta"]["stop_reason"], "end_turn");
    assert_eq!(last_delta["usage"]["input_tokens"], 12);
    assert_eq!(last_delta["usage"]["output_tokens"], 34);
}

#[test]
fn stream_tool_edge_cases() {
    // tool without id, repeated id, parallel interleaved, name after args, missing index
    let evs = run_translator(&[
        json!({"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"a\":"}}]}}]}),
        json!({"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"t0","arguments":"1}"}}]}}]}),
        json!({"choices":[{"delta":{"tool_calls":[{"index":1,"id":"call_1","function":{"name":"t1","arguments":"{\"b\":"}}]}}]}),
        json!({"choices":[{"delta":{"tool_calls":[{"index":1,"id":"call_1","function":{"arguments":"2}"}}]}}]}),
        json!({"choices":[{"delta":{"tool_calls":[{"id":"call_2","function":{"name":"t2"}}]}}]}),
        json!({"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"{}"}}]}}]}),
        json!({"choices":[{"delta":{},"finish_reason":"tool_calls"}]}),
    ]);
    let starts: Vec<Value> = evs
        .iter()
        .filter(|(n, _)| n == "content_block_start")
        .map(|(_, d)| serde_json::from_str(d).unwrap())
        .collect();
    assert_eq!(starts.len(), 3);
    assert_eq!(starts[0]["content_block"]["name"], "t0");
    assert_eq!(starts[0]["content_block"]["id"], "call_0");
    assert_eq!(starts[1]["content_block"]["id"], "call_1");
    assert_eq!(starts[2]["content_block"]["id"], "call_2");
}

#[test]
fn stream_cut_mid_text_and_empty_stream() {
    let evs1 = run_translator(&[json!({"choices":[{"delta":{"content":"partial"}}]})]);
    assert!(evs1.iter().any(|(n, _)| n == "message_stop"));

    let evs2 = run_translator(&[]);
    assert_eq!(evs2[0].0, "message_start");
    assert_eq!(evs2.last().unwrap().0, "message_stop");
}

fn start_proxy(up_addr: SocketAddr) -> SocketAddr {
    let cfg = Config {
        upstream_base_url: format!("http://{up_addr}"),
        model: "nvidia/x".into(),
        ..Default::default()
    };
    let st = Arc::new(AppState::new(cfg, Logger::stderr(false)).unwrap());
    let (ln, addr) = bind_listener("127.0.0.1", 0, false).unwrap();
    thread::spawn(move || {
        let _ = serve(ln, st);
    });
    thread::sleep(Duration::from_millis(30));
    addr
}

fn send_stream_req(addr: SocketAddr) -> String {
    let mut s = TcpStream::connect(addr).unwrap();
    let payload = r#"{"model":"claude-sonnet-4-5","stream":true,"messages":[{"role":"user","content":"hi"}]}"#;
    let req = format!(
        "POST /v1/messages HTTP/1.1\r\nHost: x\r\nContent-Length: {}\r\n\r\n{}",
        payload.len(),
        payload
    );
    s.write_all(req.as_bytes()).unwrap();
    let mut out = String::new();
    s.read_to_string(&mut out).unwrap();
    out
}

fn read_http_req(s: &mut TcpStream) {
    let mut buf = Vec::new();
    let mut tmp = [0u8; 1024];
    let header_end = loop {
        let n = s.read(&mut tmp).unwrap_or(0);
        if n == 0 {
            return;
        }
        buf.extend_from_slice(&tmp[..n]);
        if let Some(pos) = buf.windows(4).position(|w| w == b"\r\n\r\n") {
            break pos + 4;
        }
    };
    let hdrs = String::from_utf8_lossy(&buf[..header_end]);
    let cl: usize = hdrs
        .lines()
        .find_map(|l| {
            let (k, v) = l.split_once(':')?;
            k.eq_ignore_ascii_case("content-length")
                .then(|| v.trim().parse().ok())
                .flatten()
        })
        .unwrap_or(0);
    while buf.len() < header_end + cl {
        let n = s.read(&mut tmp).unwrap_or(0);
        if n == 0 {
            break;
        }
        buf.extend_from_slice(&tmp[..n]);
    }
}

#[test]
fn e2e_sse_crlf_garbage_split_utf8_no_done_and_2mib_line() {
    let up = TcpListener::bind("127.0.0.1:0").unwrap();
    let up_addr = up.local_addr().unwrap();
    let proxy_addr = start_proxy(up_addr);

    thread::spawn(move || {
        for (idx, mut s) in up.incoming().flatten().take(3).enumerate() {
            read_http_req(&mut s);
            match idx {
                0 => {
                    // CRLF, garbage line, split multi-byte UTF-8 ("🚀"), no [DONE] (EOF)
                    let _ =
                        s.write_all(b"HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n");
                    let _ = s.write_all(b": keepalive\r\ndata: {garbage}\r\n\r\n");
                    let frame = b"data: {\"choices\":[{\"delta\":{\"content\":\"\xF0\x9F\x9A\x80\"}}]}\r\n\r\n";
                    for b in frame.iter() {
                        let _ = s.write_all(&[*b]);
                        let _ = s.flush();
                    }
                }
                1 => {
                    // 2 MiB line
                    let _ =
                        s.write_all(b"HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n");
                    let big = "a".repeat(2 * 1024 * 1024);
                    let line = format!(
                        "data: {{\"choices\":[{{\"delta\":{{\"content\":\"{big}\"}}}}]}}\n\ndata: [DONE]\n\n"
                    );
                    let _ = s.write_all(line.as_bytes());
                }
                _ => {
                    // Non-SSE JSON reply to a stream request
                    let body = r#"{"id":"1","model":"nvidia/x","choices":[{"message":{"role":"assistant","content":"json-reply"},"finish_reason":"stop"}]}"#;
                    let resp = format!(
                        "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\n\r\n{}",
                        body.len(),
                        body
                    );
                    let _ = s.write_all(resp.as_bytes());
                }
            }
        }
    });

    for expected in ["🚀", &"a".repeat(2 * 1024 * 1024), "json-reply"] {
        let raw = send_stream_req(proxy_addr);
        let body = raw.split("\r\n\r\n").nth(1).unwrap();
        let evs = parse_raw_sse(body);
        validate_sse_events(&evs).unwrap();
        assert!(
            body.contains(expected),
            "missing {expected:?} in body: {body:?}"
        );
    }
}

#[test]
fn e2e_client_disconnect_stops_upstream() {
    let up = TcpListener::bind("127.0.0.1:0").unwrap();
    let up_addr = up.local_addr().unwrap();
    let proxy_addr = start_proxy(up_addr);
    let stopped = Arc::new(AtomicBool::new(false));
    let stopped_srv = Arc::clone(&stopped);

    thread::spawn(move || {
        if let Ok((mut s, _)) = up.accept() {
            let mut buf = [0u8; 4096];
            let _ = s.read(&mut buf);
            let _ = s.write_all(b"HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n");
            for _ in 0..200 {
                if s.write_all(b"data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n")
                    .is_err()
                {
                    stopped_srv.store(true, Ordering::SeqCst);
                    return;
                }
                thread::sleep(Duration::from_millis(10));
            }
        }
    });

    {
        let mut s = TcpStream::connect(proxy_addr).unwrap();
        let payload = r#"{"model":"claude-sonnet-4-5","stream":true,"messages":[{"role":"user","content":"hi"}]}"#;
        let req = format!(
            "POST /v1/messages HTTP/1.1\r\nHost: x\r\nContent-Length: {}\r\n\r\n{}",
            payload.len(),
            payload
        );
        s.write_all(req.as_bytes()).unwrap();
        let mut buf = [0u8; 256];
        let _ = s.read(&mut buf);
    }

    thread::sleep(Duration::from_millis(250));
    assert!(stopped.load(Ordering::SeqCst));
}
