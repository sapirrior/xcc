use serde_json::{json, Value};

pub struct TranslatedResponse {
    pub body: Value,
    pub input_tokens: u64,
    pub output_tokens: u64,
    pub stop_reason: String,
}

pub fn translate_non_stream(
    upstream: &Value,
    fallback_model: &str,
    est_input_chars: usize,
) -> TranslatedResponse {
    let id = extract_id(upstream.get("id")).unwrap_or_else(|| "msg_xcc_1".to_string());
    let model = upstream
        .get("model")
        .and_then(Value::as_str)
        .filter(|s| !s.is_empty())
        .unwrap_or(fallback_model)
        .to_string();

    let choice = upstream
        .get("choices")
        .and_then(Value::as_array)
        .and_then(|a| a.first());
    let msg = choice.and_then(|c| c.get("message").or_else(|| c.get("delta")));

    let mut content = Vec::new();
    let mut output_chars = 0usize;
    let mut has_tools = false;

    if let Some(m) = msg {
        if let Some(thinking) = extract_str_non_empty(m.get("reasoning_content"))
            .or_else(|| extract_str_non_empty(m.get("reasoning")))
        {
            output_chars += thinking.len();
            content.push(json!({
                "type": "thinking",
                "thinking": thinking,
                "signature": ""
            }));
        }

        let text = extract_text_content(m.get("content"))
            .or_else(|| extract_str_non_empty(m.get("refusal")));
        if let Some(t) = text {
            output_chars += t.len();
            content.push(json!({ "type": "text", "text": t }));
        }

        if let Some(tcs) = m.get("tool_calls").and_then(Value::as_array) {
            for (idx, tc) in tcs.iter().enumerate() {
                let tid = extract_id(tc.get("id")).unwrap_or_else(|| format!("call_{idx}"));
                let func = tc.get("function").unwrap_or(tc);
                let name = func
                    .get("name")
                    .and_then(Value::as_str)
                    .unwrap_or("")
                    .to_string();
                let input = parse_tool_args(func.get("arguments"));
                if let Ok(s) = serde_json::to_string(&input) {
                    output_chars += s.len();
                }
                has_tools = true;
                content.push(json!({
                    "type": "tool_use",
                    "id": tid,
                    "name": name,
                    "input": input
                }));
            }
        } else if let Some(fc) = m.get("function_call").and_then(Value::as_object) {
            let name = fc
                .get("name")
                .and_then(Value::as_str)
                .unwrap_or("")
                .to_string();
            let input = parse_tool_args(fc.get("arguments"));
            has_tools = true;
            content.push(json!({
                "type": "tool_use",
                "id": "call_0",
                "name": name,
                "input": input
            }));
        }
    }

    let raw_finish = choice
        .and_then(|c| c.get("finish_reason"))
        .and_then(Value::as_str);
    let stop_reason = map_stop_reason(raw_finish, has_tools).to_string();

    let (u_in, u_out) = extract_usage_tokens(upstream.get("usage"));
    let input_tokens = u_in.unwrap_or_else(|| (est_input_chars as u64).div_ceil(4).max(1));
    let output_tokens = u_out.unwrap_or_else(|| (output_chars as u64).div_ceil(4).max(1));

    let body = json!({
        "id": id,
        "type": "message",
        "role": "assistant",
        "model": model,
        "content": content,
        "stop_reason": stop_reason,
        "stop_sequence": Value::Null,
        "usage": {
            "input_tokens": input_tokens,
            "output_tokens": output_tokens,
        }
    });

    TranslatedResponse {
        body,
        input_tokens,
        output_tokens,
        stop_reason,
    }
}

pub fn map_stop_reason(reason: Option<&str>, has_tools: bool) -> &'static str {
    let mapped = match reason {
        Some("stop") => "end_turn",
        Some("length") => "max_tokens",
        Some("tool_calls") | Some("function_call") => "tool_use",
        _ => "end_turn",
    };
    if has_tools && mapped == "end_turn" {
        "tool_use"
    } else {
        mapped
    }
}

pub fn parse_tool_args(val: Option<&Value>) -> Value {
    let Some(v) = val else {
        return json!({});
    };
    if v.is_object() {
        return v.clone();
    }
    if let Some(s) = v.as_str() {
        let trimmed = s.trim();
        if trimmed.is_empty() {
            return json!({});
        }
        if let Ok(parsed) = serde_json::from_str::<Value>(trimmed) {
            if parsed.is_object() {
                return parsed;
            }
            if let Some(inner) = parsed.as_str() {
                if let Ok(p2) = serde_json::from_str::<Value>(inner) {
                    if p2.is_object() {
                        return p2;
                    }
                }
            }
        }
    }
    json!({})
}

pub fn extract_usage_tokens(usage: Option<&Value>) -> (Option<u64>, Option<u64>) {
    let Some(u) = usage.and_then(Value::as_object) else {
        return (None, None);
    };
    let inp = u
        .get("prompt_tokens")
        .or_else(|| u.get("input_tokens"))
        .and_then(as_u64_lenient);
    let out = u
        .get("completion_tokens")
        .or_else(|| u.get("output_tokens"))
        .and_then(as_u64_lenient);
    (inp, out)
}

fn as_u64_lenient(v: &Value) -> Option<u64> {
    v.as_u64()
        .or_else(|| v.as_str().and_then(|s| s.trim().parse().ok()))
}

pub fn extract_id(val: Option<&Value>) -> Option<String> {
    let v = val?;
    if let Some(s) = v.as_str() {
        return (!s.is_empty()).then(|| s.to_string());
    }
    if let Some(n) = v.as_i64() {
        return Some(n.to_string());
    }
    v.as_u64().map(|n| n.to_string())
}

pub fn extract_text_content(val: Option<&Value>) -> Option<String> {
    let v = val?;
    if let Some(s) = v.as_str() {
        return (!s.is_empty()).then(|| s.to_string());
    }
    let arr = v.as_array()?;
    let mut out = String::new();
    for part in arr {
        if let Some(t) = part.get("text").and_then(Value::as_str) {
            out.push_str(t);
        }
    }
    (!out.is_empty()).then_some(out)
}

fn extract_str_non_empty(val: Option<&Value>) -> Option<String> {
    val.and_then(Value::as_str)
        .filter(|s| !s.is_empty())
        .map(str::to_string)
}

pub fn error_type_for_status(status: u16) -> &'static str {
    match status {
        400 | 422 => "invalid_request_error",
        401 => "authentication_error",
        403 => "permission_error",
        404 => "not_found_error",
        413 => "request_too_large",
        429 => "rate_limit_error",
        503 | 529 => "overloaded_error",
        _ => "api_error",
    }
}

pub fn translate_error(status: u16, body: &[u8]) -> (u16, &'static str, String) {
    let err_type = error_type_for_status(status);
    let msg = extract_error_message(body);
    (status, err_type, msg)
}

fn extract_error_message(body: &[u8]) -> String {
    if let Ok(val) = serde_json::from_slice::<Value>(body) {
        if let Some(m) = val
            .get("error")
            .and_then(|e| e.get("message"))
            .and_then(Value::as_str)
            .filter(|s| !s.is_empty())
        {
            return m.to_string();
        }
        for key in ["message", "detail"] {
            if let Some(m) = val
                .get(key)
                .and_then(Value::as_str)
                .filter(|s| !s.is_empty())
            {
                return m.to_string();
            }
        }
        if let Some(m) = val
            .get("error")
            .and_then(Value::as_str)
            .filter(|s| !s.is_empty())
        {
            return m.to_string();
        }
    }
    let text = String::from_utf8_lossy(body);
    let trimmed = text.trim();
    if trimmed.is_empty() {
        return "upstream returned empty error body".to_string();
    }
    trimmed.chars().take(500).collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn non_stream_lenient_fields() {
        let upstream = json!({
            "id": 42,
            "choices": [{
                "message": {
                    "reasoning": "deep thought",
                    "content": "hello",
                    "tool_calls": [{
                        "function": {"name": "bash", "arguments": "not-json"}
                    }]
                },
                "finish_reason": "content_filter"
            }]
        });
        let res = translate_non_stream(&upstream, "fallback", 100);
        assert_eq!(res.body["id"], "42");
        assert_eq!(res.body["model"], "fallback");
        assert_eq!(res.body["stop_reason"], "tool_use");
        assert_eq!(res.body["content"][0]["type"], "thinking");
        assert_eq!(res.body["content"][1]["text"], "hello");
        assert_eq!(res.body["content"][2]["id"], "call_0");
        assert_eq!(res.body["content"][2]["input"], json!({}));
        assert!(res.input_tokens >= 1);
        assert!(res.output_tokens >= 1);
    }

    #[test]
    fn double_encoded_tool_args() {
        let v = json!("\"{\\\"a\\\":1}\"");
        assert_eq!(parse_tool_args(Some(&v)), json!({ "a": 1 }));
    }

    #[test]
    fn error_mapping() {
        let (s, t, m) = translate_error(401, br#"{"error":{"message":"bad key"}}"#);
        assert_eq!(s, 401);
        assert_eq!(t, "authentication_error");
        assert_eq!(m, "bad key");

        let (s2, t2, _) = translate_error(429, b"rate limited");
        assert_eq!(s2, 429);
        assert_eq!(t2, "rate_limit_error");
    }
}
