use crate::translate::response::{
    extract_id, extract_text_content, extract_usage_tokens, map_stop_reason, translate_error,
};
use serde_json::{json, Value};
use std::collections::BTreeMap;

#[derive(Debug, Clone)]
pub struct Event {
    pub name: &'static str,
    pub data: Value,
}

#[derive(Copy, Clone, Debug, PartialEq, Eq)]
enum NonToolKind {
    Thinking,
    Text,
}

#[derive(Default)]
struct ToolState {
    id: String,
    name: String,
    pending_args: String,
    block_idx: Option<usize>,
}

pub struct Translator {
    id: String,
    model: String,
    started: bool,
    next_block_idx: usize,
    open_non_tool: Option<(NonToolKind, usize)>,
    tools: BTreeMap<usize, ToolState>,
    last_tool_key: Option<usize>,
    finish_reason: Option<String>,
    usage_in: Option<u64>,
    usage_out: Option<u64>,
    est_input_chars: usize,
    output_chars: usize,
    saw_tools: bool,
}

impl Translator {
    pub fn new(fallback_model: String, est_input_chars: usize) -> Self {
        Self {
            id: "msg_xcc_1".to_string(),
            model: fallback_model,
            started: false,
            next_block_idx: 0,
            open_non_tool: None,
            tools: BTreeMap::new(),
            last_tool_key: None,
            finish_reason: None,
            usage_in: None,
            usage_out: None,
            est_input_chars,
            output_chars: 0,
            saw_tools: false,
        }
    }

    pub fn started(&self) -> bool {
        self.started
    }

    pub fn resolved_usage(&self) -> (u64, u64) {
        let inp = self
            .usage_in
            .unwrap_or_else(|| (self.est_input_chars as u64).div_ceil(4).max(1));
        let out = self
            .usage_out
            .unwrap_or_else(|| (self.output_chars as u64).div_ceil(4).max(1));
        (inp, out)
    }

    pub fn resolved_stop_reason(&self) -> &'static str {
        map_stop_reason(self.finish_reason.as_deref(), self.saw_tools)
    }

    pub fn feed(&mut self, chunk: &Value) -> Vec<Event> {
        let mut events = Vec::new();

        if self.id == "msg_xcc_1" {
            if let Some(id) = extract_id(chunk.get("id")) {
                self.id = id;
            }
        }
        if let Some(m) = chunk.get("model").and_then(Value::as_str) {
            if !m.is_empty() {
                self.model = m.to_string();
            }
        }
        if let Some(usage) = chunk.get("usage").filter(|u| !u.is_null()) {
            let (u_in, u_out) = extract_usage_tokens(Some(usage));
            if u_in.is_some() {
                self.usage_in = u_in;
            }
            if u_out.is_some() {
                self.usage_out = u_out;
            }
        }

        if chunk.get("error").is_some_and(|e| !e.is_null()) {
            let raw = serde_json::to_vec(chunk).unwrap_or_default();
            let (_, etype, msg) = translate_error(502, &raw);
            events.push(Event {
                name: "error",
                data: json!({
                    "type": "error",
                    "error": { "type": etype, "message": msg }
                }),
            });
            return events;
        }

        let Some(choice) = chunk
            .get("choices")
            .and_then(Value::as_array)
            .and_then(|a| a.first())
        else {
            return events;
        };

        if let Some(fr) = choice.get("finish_reason").and_then(Value::as_str) {
            if !fr.is_empty() {
                self.finish_reason = Some(fr.to_string());
            }
        }

        let Some(delta) = choice.get("delta").or_else(|| choice.get("message")) else {
            return events;
        };

        let reasoning = delta
            .get("reasoning_content")
            .or_else(|| delta.get("reasoning"))
            .and_then(Value::as_str)
            .filter(|s| !s.is_empty());
        if let Some(r) = reasoning {
            self.output_chars += r.len();
            self.emit_non_tool(NonToolKind::Thinking, r, &mut events);
        }

        if let Some(txt) = extract_text_content(delta.get("content")) {
            self.output_chars += txt.len();
            self.emit_non_tool(NonToolKind::Text, &txt, &mut events);
        }

        if let Some(tcs) = delta.get("tool_calls").and_then(Value::as_array) {
            for tc in tcs {
                self.feed_tool_call(tc, None, &mut events);
            }
        } else if let Some(fc) = delta.get("function_call").filter(|v| v.is_object()) {
            let synth = json!({ "index": 0, "function": fc });
            self.feed_tool_call(&synth, Some(0), &mut events);
        }

        events
    }

    pub fn finish(&mut self) -> Vec<Event> {
        let mut events = Vec::new();
        self.ensure_started(&mut events);
        self.close_non_tool(&mut events);

        let tool_indices: Vec<usize> = self.tools.values().filter_map(|t| t.block_idx).collect();
        for idx in tool_indices {
            events.push(Event {
                name: "content_block_stop",
                data: json!({ "type": "content_block_stop", "index": idx }),
            });
        }
        for t in self.tools.values_mut() {
            t.block_idx = None;
        }

        let (inp, out) = self.resolved_usage();
        let stop_reason = self.resolved_stop_reason();
        events.push(Event {
            name: "message_delta",
            data: json!({
                "type": "message_delta",
                "delta": {
                    "stop_reason": stop_reason,
                    "stop_sequence": Value::Null,
                },
                "usage": {
                    "input_tokens": inp,
                    "output_tokens": out,
                }
            }),
        });
        events.push(Event {
            name: "message_stop",
            data: json!({ "type": "message_stop" }),
        });
        events
    }

    fn ensure_started(&mut self, events: &mut Vec<Event>) {
        if self.started {
            return;
        }
        self.started = true;
        events.push(Event {
            name: "message_start",
            data: json!({
                "type": "message_start",
                "message": {
                    "id": self.id,
                    "type": "message",
                    "role": "assistant",
                    "model": self.model,
                    "content": [],
                    "stop_reason": Value::Null,
                    "stop_sequence": Value::Null,
                    "usage": {
                        "input_tokens": 0,
                        "output_tokens": 0,
                    }
                }
            }),
        });
    }

    fn close_non_tool(&mut self, events: &mut Vec<Event>) {
        if let Some((_, idx)) = self.open_non_tool.take() {
            events.push(Event {
                name: "content_block_stop",
                data: json!({ "type": "content_block_stop", "index": idx }),
            });
        }
    }

    fn emit_non_tool(&mut self, kind: NonToolKind, text: &str, events: &mut Vec<Event>) {
        self.ensure_started(events);
        let idx = match self.open_non_tool {
            Some((k, idx)) if k == kind => idx,
            Some(_) => {
                self.close_non_tool(events);
                self.start_non_tool(kind, events)
            }
            None => self.start_non_tool(kind, events),
        };
        let delta = match kind {
            NonToolKind::Thinking => json!({ "type": "thinking_delta", "thinking": text }),
            NonToolKind::Text => json!({ "type": "text_delta", "text": text }),
        };
        events.push(Event {
            name: "content_block_delta",
            data: json!({
                "type": "content_block_delta",
                "index": idx,
                "delta": delta,
            }),
        });
    }

    fn start_non_tool(&mut self, kind: NonToolKind, events: &mut Vec<Event>) -> usize {
        let idx = self.next_block_idx;
        self.next_block_idx += 1;
        let block = match kind {
            NonToolKind::Thinking => json!({ "type": "thinking", "thinking": "" }),
            NonToolKind::Text => json!({ "type": "text", "text": "" }),
        };
        events.push(Event {
            name: "content_block_start",
            data: json!({
                "type": "content_block_start",
                "index": idx,
                "content_block": block,
            }),
        });
        self.open_non_tool = Some((kind, idx));
        idx
    }

    fn feed_tool_call(&mut self, tc: &Value, forced_key: Option<usize>, events: &mut Vec<Event>) {
        let raw_id = extract_id(tc.get("id")).unwrap_or_default();
        let key = forced_key
            .or_else(|| tc.get("index").and_then(Value::as_u64).map(|n| n as usize))
            .unwrap_or_else(|| {
                if !raw_id.is_empty() {
                    if let Some((&k, _)) = self.tools.iter().find(|(_, t)| t.id == raw_id) {
                        return k;
                    }
                    self.tools.keys().next_back().map_or(0, |k| k + 1)
                } else {
                    self.last_tool_key.unwrap_or(0)
                }
            });
        self.last_tool_key = Some(key);

        let func = tc.get("function").unwrap_or(tc);
        let name_opt = func
            .get("name")
            .and_then(Value::as_str)
            .filter(|s| !s.is_empty());
        let args_str = match func.get("arguments") {
            Some(Value::String(s)) if !s.is_empty() => Some(s.clone()),
            Some(v) if v.is_object() => serde_json::to_string(v).ok(),
            _ => None,
        };

        let entry = self.tools.entry(key).or_default();
        if entry.block_idx.is_none() && !raw_id.is_empty() {
            entry.id = raw_id;
        }
        if entry.name.is_empty() {
            if let Some(n) = name_opt {
                entry.name = n.to_string();
            }
        }

        if entry.block_idx.is_none() {
            if let Some(a) = &args_str {
                entry.pending_args.push_str(a);
            }
            if entry.name.is_empty() {
                return;
            }
            let tid = if entry.id.is_empty() {
                format!("call_{key}")
            } else {
                entry.id.clone()
            };
            let tname = entry.name.clone();
            let pending = std::mem::take(&mut entry.pending_args);

            self.close_non_tool(events);
            self.ensure_started(events);
            let block_idx = self.next_block_idx;
            self.next_block_idx += 1;
            self.saw_tools = true;
            if let Some(t) = self.tools.get_mut(&key) {
                t.block_idx = Some(block_idx);
            }

            events.push(Event {
                name: "content_block_start",
                data: json!({
                    "type": "content_block_start",
                    "index": block_idx,
                    "content_block": {
                        "type": "tool_use",
                        "id": tid,
                        "name": tname,
                        "input": {},
                    }
                }),
            });
            if !pending.is_empty() {
                self.output_chars += pending.len();
                events.push(Event {
                    name: "content_block_delta",
                    data: json!({
                        "type": "content_block_delta",
                        "index": block_idx,
                        "delta": {
                            "type": "input_json_delta",
                            "partial_json": pending,
                        }
                    }),
                });
            }
        } else if let (Some(block_idx), Some(a)) = (entry.block_idx, args_str) {
            self.output_chars += a.len();
            events.push(Event {
                name: "content_block_delta",
                data: json!({
                    "type": "content_block_delta",
                    "index": block_idx,
                    "delta": {
                        "type": "input_json_delta",
                        "partial_json": a,
                    }
                }),
            });
        }
    }
}
