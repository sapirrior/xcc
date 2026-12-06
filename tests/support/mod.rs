use serde_json::Value;
use std::collections::BTreeMap;

pub fn validate_sse_events(events: &[(String, String)]) -> Result<(), String> {
    if events.is_empty() {
        return Err("empty SSE stream".into());
    }
    if events[0].0 != "message_start" {
        return Err(format!(
            "first event must be message_start, got {}",
            events[0].0
        ));
    }

    let mut open_blocks: BTreeMap<u64, String> = BTreeMap::new();
    let mut seen_delta = false;
    let mut seen_stop = false;

    for (i, (ev, data_str)) in events.iter().enumerate() {
        let v: Value = serde_json::from_str(data_str)
            .map_err(|e| format!("event {i} ({ev}) invalid JSON: {e}"))?;
        if seen_stop {
            return Err(format!("unexpected event {ev} after message_stop"));
        }
        match ev.as_str() {
            "message_start" => {
                if i != 0 {
                    return Err("duplicate message_start".into());
                }
            }
            "content_block_start" => {
                if seen_delta {
                    return Err("content_block_start after message_delta".into());
                }
                let idx = v["index"].as_u64().ok_or("missing index")?;
                let btype = v["content_block"]["type"]
                    .as_str()
                    .ok_or("missing content_block.type")?;
                if open_blocks.insert(idx, btype.to_string()).is_some() {
                    return Err(format!("block {idx} already open"));
                }
            }
            "content_block_delta" => {
                let idx = v["index"].as_u64().ok_or("missing index")?;
                let dtype = v["delta"]["type"].as_str().ok_or("missing delta.type")?;
                let btype = open_blocks
                    .get(&idx)
                    .ok_or_else(|| format!("delta for closed/unknown block {idx}"))?;
                let expected = match btype.as_str() {
                    "thinking" => "thinking_delta",
                    "text" => "text_delta",
                    "tool_use" => "input_json_delta",
                    other => return Err(format!("unknown block type {other}")),
                };
                if dtype != expected {
                    return Err(format!("block {idx} ({btype}) got delta {dtype}"));
                }
            }
            "content_block_stop" => {
                let idx = v["index"].as_u64().ok_or("missing index")?;
                if open_blocks.remove(&idx).is_none() {
                    return Err(format!("stop for closed/unknown block {idx}"));
                }
            }
            "message_delta" => {
                if !open_blocks.is_empty() {
                    return Err(format!(
                        "unclosed blocks before message_delta: {open_blocks:?}"
                    ));
                }
                seen_delta = true;
            }
            "message_stop" => {
                if !seen_delta {
                    return Err("message_stop before message_delta".into());
                }
                seen_stop = true;
            }
            "error" => {}
            other => return Err(format!("unexpected event {other}")),
        }
    }

    if !seen_stop {
        return Err("missing message_stop".into());
    }
    Ok(())
}

pub fn parse_raw_sse(raw: &str) -> Vec<(String, String)> {
    let mut out = Vec::new();
    for frame in raw.split("\n\n") {
        let frame = frame.trim();
        if frame.is_empty() {
            continue;
        }
        let mut ev = String::new();
        let mut data = String::new();
        for line in frame.lines() {
            if let Some(rest) = line.strip_prefix("event:") {
                ev = rest.trim().to_string();
            } else if let Some(rest) = line.strip_prefix("data:") {
                data = rest.trim().to_string();
            }
        }
        if !ev.is_empty() || !data.is_empty() {
            out.push((ev, data));
        }
    }
    out
}
