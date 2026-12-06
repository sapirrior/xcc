use serde_json::Value;

pub enum SseLine {
    Done,
    Chunk(Value),
}

pub fn parse_line(raw: &[u8]) -> Option<SseLine> {
    let line = raw.strip_suffix(b"\n").unwrap_or(raw);
    let line = line.strip_suffix(b"\r").unwrap_or(line);
    if line.is_empty() || line.starts_with(b":") {
        return None;
    }
    let payload = line.strip_prefix(b"data:")?;
    let payload = payload.strip_prefix(b" ").unwrap_or(payload);
    if payload == b"[DONE]" {
        return Some(SseLine::Done);
    }
    serde_json::from_slice::<Value>(payload)
        .ok()
        .map(SseLine::Chunk)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_crlf_comments_done_and_skips_garbage() {
        assert!(parse_line(b"\r\n").is_none());
        assert!(parse_line(b": keepalive\n").is_none());
        assert!(parse_line(b"event: ping\n").is_none());
        assert!(parse_line(b"data: {bad json}\r\n").is_none());
        assert!(matches!(
            parse_line(b"data: [DONE]\r\n"),
            Some(SseLine::Done)
        ));
        assert!(matches!(
            parse_line(b"data:{\"a\":1}\n"),
            Some(SseLine::Chunk(_))
        ));
    }
}
