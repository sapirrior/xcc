use crate::translate::route_model;
use serde_json::{json, Map, Value};

pub struct TranslatedRequest {
    pub body: Value,
    pub req_model: String,
    pub upstream_model: String,
    pub stream: bool,
    pub input_chars: usize,
}

pub fn translate(
    raw_body: &[u8],
    configured_model: &str,
    reasoning_override: &str,
) -> Result<TranslatedRequest, String> {
    let req: Value =
        serde_json::from_slice(raw_body).map_err(|e| format!("invalid JSON body: {e}"))?;
    let obj = req
        .as_object()
        .ok_or_else(|| "request body must be a JSON object".to_string())?;
    let msgs_in = obj
        .get("messages")
        .and_then(Value::as_array)
        .ok_or_else(|| "messages is required and must be an array".to_string())?;

    let req_model = obj
        .get("model")
        .and_then(Value::as_str)
        .unwrap_or("")
        .to_string();
    let upstream_model = route_model(&req_model, configured_model);
    let stream = obj.get("stream").and_then(Value::as_bool).unwrap_or(false);

    let mut out = Map::new();
    out.insert("model".into(), Value::String(upstream_model.clone()));
    out.insert("stream".into(), Value::Bool(stream));
    if stream {
        out.insert("stream_options".into(), json!({ "include_usage": true }));
    }

    let mut messages = Vec::new();
    if let Some(sys) = extract_system(obj.get("system")) {
        messages.push(json!({ "role": "system", "content": sys }));
    }
    for m in msgs_in {
        translate_message(m, &mut messages);
    }
    out.insert("messages".into(), Value::Array(messages));

    if let Some(tools) = obj.get("tools").and_then(Value::as_array) {
        let converted: Vec<Value> = tools.iter().filter_map(translate_tool).collect();
        if !converted.is_empty() {
            out.insert("tools".into(), Value::Array(converted));
        }
    }

    if let Some(tc) = obj.get("tool_choice").and_then(translate_tool_choice) {
        out.insert("tool_choice".into(), tc);
    }

    for k in ["temperature", "top_p", "max_tokens"] {
        if let Some(v) = obj.get(k) {
            if !v.is_null() {
                out.insert(k.into(), v.clone());
            }
        }
    }

    if let Some(stops) = obj.get("stop_sequences").and_then(Value::as_array) {
        let list: Vec<Value> = stops
            .iter()
            .filter_map(Value::as_str)
            .filter(|s| !s.is_empty())
            .take(4)
            .map(|s| Value::String(s.to_string()))
            .collect();
        if !list.is_empty() {
            out.insert("stop".into(), Value::Array(list));
        }
    }

    if let Some(effort) = resolve_reasoning(obj.get("thinking"), reasoning_override) {
        out.insert("reasoning_effort".into(), Value::String(effort.into()));
    }

    Ok(TranslatedRequest {
        body: Value::Object(out),
        req_model,
        upstream_model,
        stream,
        input_chars: raw_body.len(),
    })
}

fn extract_system(val: Option<&Value>) -> Option<String> {
    let v = val?;
    if let Some(s) = v.as_str() {
        return (!s.is_empty()).then(|| s.to_string());
    }
    let arr = v.as_array()?;
    let parts: Vec<&str> = arr
        .iter()
        .filter_map(|b| b.get("text").and_then(Value::as_str))
        .filter(|s| !s.is_empty())
        .collect();
    if parts.is_empty() {
        None
    } else {
        Some(parts.join("\n\n"))
    }
}

fn translate_message(msg: &Value, out: &mut Vec<Value>) {
    let role = msg.get("role").and_then(Value::as_str).unwrap_or("user");
    let Some(content) = msg.get("content") else {
        if role == "assistant" {
            out.push(json!({ "role": "assistant", "content": "" }));
        }
        return;
    };
    if let Some(s) = content.as_str() {
        out.push(json!({ "role": role, "content": s }));
        return;
    }
    let Some(blocks) = content.as_array() else {
        return;
    };

    if role == "assistant" {
        translate_assistant_blocks(blocks, out);
    } else {
        translate_user_blocks(role, blocks, out);
    }
}

fn translate_user_blocks(role: &str, blocks: &[Value], out: &mut Vec<Value>) {
    let mut parts: Vec<Value> = Vec::new();
    let mut all_text = true;

    for b in blocks {
        let btype = b.get("type").and_then(Value::as_str).unwrap_or("");
        match btype {
            "tool_result" => {
                let id = b.get("tool_use_id").and_then(Value::as_str).unwrap_or("");
                let text = extract_tool_result_text(b.get("content"));
                out.push(json!({
                    "role": "tool",
                    "tool_call_id": id,
                    "content": text,
                }));
            }
            "text" => {
                if let Some(t) = b.get("text").and_then(Value::as_str) {
                    parts.push(json!({ "type": "text", "text": t }));
                }
            }
            "image" => {
                if let Some(url) = extract_image_url(b.get("source")) {
                    all_text = false;
                    parts.push(json!({
                        "type": "image_url",
                        "image_url": { "url": url }
                    }));
                }
            }
            _ => {}
        }
    }

    if parts.is_empty() {
        return;
    }
    if all_text {
        let joined: Vec<&str> = parts
            .iter()
            .filter_map(|p| p.get("text").and_then(Value::as_str))
            .collect();
        out.push(json!({ "role": role, "content": joined.join("\n") }));
    } else {
        out.push(json!({ "role": role, "content": parts }));
    }
}

fn extract_tool_result_text(val: Option<&Value>) -> String {
    let Some(v) = val else {
        return String::new();
    };
    if let Some(s) = v.as_str() {
        return s.to_string();
    }
    let Some(arr) = v.as_array() else {
        return String::new();
    };
    let parts: Vec<String> = arr
        .iter()
        .filter_map(|b| {
            let t = b.get("type").and_then(Value::as_str).unwrap_or("");
            if t == "text" {
                b.get("text").and_then(Value::as_str).map(str::to_string)
            } else if !t.is_empty() {
                Some("[image omitted]".to_string())
            } else {
                None
            }
        })
        .collect();
    parts.join("\n")
}

fn extract_image_url(source: Option<&Value>) -> Option<String> {
    let src = source?.as_object()?;
    match src.get("type").and_then(Value::as_str).unwrap_or("") {
        "base64" => {
            let data = src.get("data").and_then(Value::as_str)?;
            let mt = src
                .get("media_type")
                .and_then(Value::as_str)
                .unwrap_or("image/png");
            Some(format!("data:{mt};base64,{data}"))
        }
        "url" => src.get("url").and_then(Value::as_str).map(str::to_string),
        _ => None,
    }
}

fn translate_assistant_blocks(blocks: &[Value], out: &mut Vec<Value>) {
    let mut texts = Vec::new();
    let mut tool_calls = Vec::new();

    for b in blocks {
        let btype = b.get("type").and_then(Value::as_str).unwrap_or("");
        match btype {
            "text" => {
                if let Some(t) = b.get("text").and_then(Value::as_str) {
                    texts.push(t);
                }
            }
            "tool_use" => {
                let id = b.get("id").and_then(Value::as_str).unwrap_or("");
                let name = b.get("name").and_then(Value::as_str).unwrap_or("");
                let args = match b.get("input") {
                    Some(v) if !v.is_null() => {
                        serde_json::to_string(v).unwrap_or_else(|_| "{}".to_string())
                    }
                    _ => "{}".to_string(),
                };
                tool_calls.push(json!({
                    "id": id,
                    "type": "function",
                    "function": {
                        "name": name,
                        "arguments": args,
                    }
                }));
            }
            _ => {}
        }
    }

    let content_str = texts.join("\n");
    let mut msg = Map::new();
    msg.insert("role".into(), Value::String("assistant".into()));
    if tool_calls.is_empty() {
        msg.insert("content".into(), Value::String(content_str));
    } else {
        if !content_str.is_empty() {
            msg.insert("content".into(), Value::String(content_str));
        }
        msg.insert("tool_calls".into(), Value::Array(tool_calls));
    }
    out.push(Value::Object(msg));
}

fn translate_tool(tool: &Value) -> Option<Value> {
    let obj = tool.as_object()?;
    let schema = obj.get("input_schema")?;
    let name = obj.get("name").and_then(Value::as_str).unwrap_or("");
    let mut func = Map::new();
    func.insert("name".into(), Value::String(name.into()));
    if let Some(desc) = obj.get("description").and_then(Value::as_str) {
        if !desc.is_empty() {
            func.insert("description".into(), Value::String(desc.into()));
        }
    }
    func.insert("parameters".into(), normalize_schema(schema));
    Some(json!({ "type": "function", "function": Value::Object(func) }))
}

pub fn normalize_schema(schema: &Value) -> Value {
    let Some(obj) = schema.as_object() else {
        return json!({ "type": "object", "properties": {} });
    };
    let mut out = Map::new();
    for (k, v) in obj {
        if k == "$schema" || v.is_null() {
            continue;
        }
        if k == "format" && v.as_str() == Some("uri") {
            continue;
        }
        let next = match k.as_str() {
            "properties" | "$defs" | "definitions" => match v.as_object() {
                Some(m) => {
                    let mut nm = Map::new();
                    for (pk, pv) in m {
                        if !pv.is_null() {
                            nm.insert(pk.clone(), normalize_schema(pv));
                        }
                    }
                    Value::Object(nm)
                }
                None => v.clone(),
            },
            "anyOf" | "oneOf" | "allOf" | "prefixItems" => match v.as_array() {
                Some(arr) => Value::Array(arr.iter().map(normalize_schema).collect()),
                None => v.clone(),
            },
            "items" | "additionalProperties" | "not" | "if" | "then" | "else" | "contains" => {
                if v.is_object() {
                    normalize_schema(v)
                } else {
                    v.clone()
                }
            }
            _ => v.clone(),
        };
        out.insert(k.clone(), next);
    }

    let is_obj =
        out.get("type").and_then(Value::as_str) == Some("object") || out.contains_key("properties");
    if is_obj {
        if !out.get("properties").is_some_and(Value::is_object) {
            out.insert("properties".into(), json!({}));
        }
        if !out.get("required").is_some_and(Value::is_array) {
            out.insert("required".into(), json!([]));
        }
    }
    Value::Object(out)
}

fn translate_tool_choice(val: &Value) -> Option<Value> {
    if let Some(s) = val.as_str() {
        return match s {
            "auto" => Some(json!("auto")),
            "any" => Some(json!("required")),
            "none" => Some(json!("none")),
            _ => None,
        };
    }
    let obj = val.as_object()?;
    match obj.get("type").and_then(Value::as_str).unwrap_or("") {
        "auto" => Some(json!("auto")),
        "any" => Some(json!("required")),
        "none" => Some(json!("none")),
        "tool" => {
            let name = obj.get("name").and_then(Value::as_str).unwrap_or("");
            Some(json!({ "type": "function", "function": { "name": name } }))
        }
        _ => None,
    }
}

fn resolve_reasoning(thinking: Option<&Value>, override_mode: &str) -> Option<&'static str> {
    let client_effort = match thinking.and_then(Value::as_object) {
        None => None,
        Some(obj) => match obj.get("type").and_then(Value::as_str).unwrap_or("") {
            "disabled" => None,
            "enabled" => {
                let budget = obj
                    .get("budget_tokens")
                    .and_then(Value::as_u64)
                    .unwrap_or(0);
                if budget >= 16384 {
                    Some("high")
                } else if budget >= 4096 {
                    Some("medium")
                } else if budget > 0 {
                    Some("low")
                } else {
                    Some("medium")
                }
            }
            _ => Some("medium"),
        },
    };

    match override_mode.to_ascii_lowercase().as_str() {
        "off" => None,
        "low" => Some("low"),
        "medium" => Some("medium"),
        "high" | "xhigh" | "max" => Some("high"),
        _ => client_effort,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn request_translation_cases() {
        let body = serde_json::to_vec(&json!({
            "model": "claude-sonnet-4-5",
            "max_tokens": 1024,
            "system": [{"type": "text", "text": "sys1"}, {"type": "text", "text": "sys2"}],
            "thinking": {"type": "enabled", "budget_tokens": 8000},
            "stop_sequences": ["a", "b", "c", "d", "e"],
            "top_k": 40,
            "unknown_field": 123,
            "tool_choice": {"type": "any"},
            "tools": [{
                "name": "read",
                "input_schema": {
                    "$schema": "http://json-schema.org/draft-07/schema#",
                    "type": "object",
                    "properties": {
                        "url": {"type": "string", "format": "uri", "description": null}
                    },
                    "anyOf": [{"type": "object"}],
                    "$defs": {"sub": {"type": "object"}}
                }
            }],
            "messages": [
                {"role": "user", "content": [
                    {"type": "tool_result", "tool_use_id": "t1", "content": ""},
                    {"type": "text", "text": "hi"},
                    {"type": "image", "source": {"type": "base64", "media_type": "image/jpeg", "data": "abc"}}
                ]},
                {"role": "assistant", "content": [{"type": "thinking", "thinking": "hmm"}]},
                {"role": "user", "content": [{"type": "text", "text": "p1"}, {"type": "text", "text": "p2"}]}
            ]
        }))
        .unwrap();

        let tr = translate(&body, "nvidia/x", "from-client").unwrap();
        assert_eq!(tr.upstream_model, "nvidia/x");
        let o = tr.body.as_object().unwrap();
        assert_eq!(
            o.get("reasoning_effort").and_then(Value::as_str),
            Some("medium")
        );
        assert_eq!(
            o.get("tool_choice").and_then(Value::as_str),
            Some("required")
        );
        assert!(o.get("top_k").is_none());
        assert_eq!(o.get("stop").unwrap().as_array().unwrap().len(), 4);

        let msgs = o.get("messages").unwrap().as_array().unwrap();
        assert_eq!(msgs[0]["role"], "system");
        assert_eq!(msgs[0]["content"], "sys1\n\nsys2");
        assert_eq!(msgs[1]["role"], "tool");
        assert_eq!(msgs[1]["content"], "");
        assert_eq!(msgs[2]["role"], "user");
        assert!(msgs[2]["content"].is_array());
        assert_eq!(msgs[3]["role"], "assistant");
        assert_eq!(msgs[3]["content"], "");
        assert_eq!(msgs[4]["content"], "p1\np2");

        let params = &o["tools"][0]["function"]["parameters"];
        assert!(params.get("$schema").is_none());
        assert!(params["properties"]["url"].get("format").is_none());
        assert!(params["properties"]["url"].get("description").is_none());
        assert!(params["anyOf"][0]["properties"].is_object());
        assert!(params["$defs"]["sub"]["required"].is_array());
    }

    #[test]
    fn non_claude_model_passes_through_and_override_max() {
        let body = br#"{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}"#;
        let tr = translate(body, "nvidia/x", "max").unwrap();
        assert_eq!(tr.upstream_model, "gpt-4o");
        assert_eq!(tr.body["reasoning_effort"], "high");
    }
}
