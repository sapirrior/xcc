use serde_json::{Map, Value};
use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Config {
    pub bind: String,
    pub port: u16,
    pub upstream_base_url: String,
    pub upstream_api_key: String,
    pub auth_token: String,
    pub model: String,
    pub env: BTreeMap<String, String>,
    pub reasoning_override: String,
    pub debug: bool,
}

impl Default for Config {
    fn default() -> Self {
        Self {
            bind: "127.0.0.1".to_string(),
            port: 3000,
            upstream_base_url: String::new(),
            upstream_api_key: String::new(),
            auth_token: String::new(),
            model: String::new(),
            env: BTreeMap::new(),
            reasoning_override: "from-client".to_string(),
            debug: false,
        }
    }
}

#[derive(Copy, Clone, Debug, PartialEq, Eq)]
enum KeyKind {
    Str,
    Port,
    Bool,
    StrArray,
}

const KNOWN_KEYS: &[(&str, KeyKind)] = &[
    ("bind", KeyKind::Str),
    ("port", KeyKind::Port),
    ("upstream_base_url", KeyKind::Str),
    ("upstream_api_key", KeyKind::Str),
    ("auth_token", KeyKind::Str),
    ("model", KeyKind::Str),
    ("fallback_models", KeyKind::StrArray),
    ("reasoning_override", KeyKind::Str),
    ("debug", KeyKind::Bool),
];

pub fn default_path() -> PathBuf {
    match std::env::var_os("HOME") {
        Some(home) if !home.is_empty() => PathBuf::from(home).join(".xcc.json"),
        _ => PathBuf::from(".xcc.json"),
    }
}

pub fn load(path: Option<&Path>) -> Result<Config, String> {
    load_with_env(path, |k| std::env::var(k).ok())
}

pub fn load_with_env<F>(path: Option<&Path>, env_get: F) -> Result<Config, String>
where
    F: Fn(&str) -> Option<String>,
{
    let default_p = default_path();
    let p = path.unwrap_or(&default_p);
    let mut cfg = Config::default();

    let raw = load_raw(p)?;
    if let Some(v) = raw.get("bind").and_then(Value::as_str) {
        cfg.bind = v.to_string();
    }
    if let Some(v) = raw.get("port") {
        if let Some(n) = v.as_u64() {
            cfg.port =
                u16::try_from(n).map_err(|_| format!("{}: port out of range", p.display()))?;
        } else if let Some(s) = v.as_str() {
            if !s.is_empty() {
                cfg.port = s
                    .parse()
                    .map_err(|_| format!("{}: invalid port \"{s}\"", p.display()))?;
            }
        }
    }
    if let Some(v) = raw.get("upstream_base_url").and_then(Value::as_str) {
        cfg.upstream_base_url = v.to_string();
    }
    if let Some(v) = raw.get("upstream_api_key").and_then(Value::as_str) {
        cfg.upstream_api_key = v.to_string();
    }
    if let Some(v) = raw.get("auth_token").and_then(Value::as_str) {
        cfg.auth_token = v.to_string();
    }
    if let Some(v) = raw.get("model").and_then(Value::as_str) {
        cfg.model = v.to_string();
    }
    if let Some(v) = raw.get("reasoning_override").and_then(Value::as_str) {
        cfg.reasoning_override = v.to_string();
    }
    if let Some(v) = raw.get("debug") {
        if let Some(b) = v.as_bool() {
            cfg.debug = b;
        } else if let Some(s) = v.as_str() {
            cfg.debug = s == "1" || s.eq_ignore_ascii_case("true");
        }
    }
    if let Some(obj) = raw.get("env").and_then(Value::as_object) {
        for (k, v) in obj {
            if let Some(s) = v.as_str() {
                cfg.env.insert(k.clone(), s.to_string());
            }
        }
    }

    let apply = |env_key: &str, target: &mut String| {
        if let Some(v) = env_get(env_key).filter(|s| !s.is_empty()) {
            *target = v;
        } else if !target.is_empty() {
            *target = expand_env(target, &env_get);
        }
    };

    apply("XCC_BIND", &mut cfg.bind);
    if let Some(v) = env_get("XCC_PORT").filter(|s| !s.is_empty()) {
        let expanded = expand_env(&v, &env_get);
        cfg.port = expanded
            .parse()
            .map_err(|_| format!("invalid XCC_PORT \"{expanded}\""))?;
    }
    apply("UPSTREAM_BASE_URL", &mut cfg.upstream_base_url);
    apply("UPSTREAM_API_KEY", &mut cfg.upstream_api_key);
    apply("XCC_AUTH_TOKEN", &mut cfg.auth_token);
    apply("XCC_MODEL", &mut cfg.model);
    apply("XCC_REASONING_OVERRIDE", &mut cfg.reasoning_override);

    cfg.upstream_base_url = cfg.upstream_base_url.trim_end_matches('/').to_string();
    if let Some(d) = env_get("DEBUG") {
        if d == "1" || d == "true" {
            cfg.debug = true;
        }
    }

    Ok(cfg)
}

pub fn expand_env<F>(input: &str, env_get: &F) -> String
where
    F: Fn(&str) -> Option<String>,
{
    let mut out = String::with_capacity(input.len());
    let bytes = input.as_bytes();
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i] == b'$' {
            if i + 1 < bytes.len() && bytes[i + 1] == b'{' {
                if let Some(end) = input[i + 2..].find('}') {
                    let name = &input[i + 2..i + 2 + end];
                    if !name.is_empty() {
                        if let Some(val) = env_get(name) {
                            out.push_str(&val);
                        }
                        i += 2 + end + 1;
                        continue;
                    }
                }
            } else {
                let start = i + 1;
                let mut end = start;
                while end < bytes.len()
                    && (bytes[end].is_ascii_alphanumeric() || bytes[end] == b'_')
                {
                    end += 1;
                }
                if end > start {
                    let name = &input[start..end];
                    if let Some(val) = env_get(name) {
                        out.push_str(&val);
                    }
                    i = end;
                    continue;
                }
            }
        }
        if let Some(ch) = input[i..].chars().next() {
            out.push(ch);
            i += ch.len_utf8();
        } else {
            break;
        }
    }
    out
}

pub fn load_raw(path: &Path) -> Result<Map<String, Value>, String> {
    let data = match fs::read(path) {
        Ok(d) => d,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(Map::new()),
        Err(e) => return Err(format!("{}: {e}", path.display())),
    };
    if data.is_empty() {
        return Ok(Map::new());
    }
    let val: Value =
        serde_json::from_slice(&data).map_err(|e| format!("{}: {e}", path.display()))?;
    match val {
        Value::Object(map) => Ok(map),
        Value::Null => Ok(Map::new()),
        _ => Err(format!("{}: expected JSON object", path.display())),
    }
}

pub fn write_raw(path: &Path, map: &Map<String, Value>) -> Result<(), String> {
    let mut text = serde_json::to_string_pretty(map).map_err(|e| e.to_string())?;
    text.push('\n');
    if let Some(parent) = path.parent() {
        if !parent.as_os_str().is_empty() {
            let _ = fs::create_dir_all(parent);
        }
    }
    fs::write(path, text.as_bytes()).map_err(|e| format!("{}: {e}", path.display()))?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let _ = fs::set_permissions(path, fs::Permissions::from_mode(0o600));
    }
    Ok(())
}

pub fn set(path: &Path, key: &str, value: &str) -> Result<(), String> {
    let mut map = load_raw(path)?;
    match key.split_once('.') {
        None => {
            map.insert(key.to_string(), coerce_value(key, value));
        }
        Some((top, sub)) => {
            let entry = map
                .entry(top.to_string())
                .or_insert_with(|| Value::Object(Map::new()));
            if !entry.is_object() {
                *entry = Value::Object(Map::new());
            }
            if let Some(obj) = entry.as_object_mut() {
                obj.insert(sub.to_string(), coerce_value(key, value));
            }
        }
    }
    write_raw(path, &map)
}

pub fn remove(path: &Path, key: &str) -> Result<(), String> {
    let mut map = load_raw(path)?;
    match key.split_once('.') {
        None => {
            map.remove(key);
        }
        Some((top, sub)) => {
            let obj = map
                .get_mut(top)
                .and_then(Value::as_object_mut)
                .ok_or_else(|| format!("key not found: {key}"))?;
            obj.remove(sub);
        }
    }
    write_raw(path, &map)
}

pub fn lookup<'a>(map: &'a Map<String, Value>, key: &str) -> Option<&'a Value> {
    match key.split_once('.') {
        None => map.get(key),
        Some((top, sub)) => map.get(top)?.as_object()?.get(sub),
    }
}

fn coerce_value(key: &str, value: &str) -> Value {
    let kind = KNOWN_KEYS
        .iter()
        .find(|(k, _)| *k == key)
        .map(|(_, kind)| *kind)
        .unwrap_or(KeyKind::Str);
    match kind {
        KeyKind::StrArray => {
            let items: Vec<Value> = value
                .split(',')
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(|s| Value::String(s.to_string()))
                .collect();
            Value::Array(items)
        }
        KeyKind::Bool => {
            if value == "true" {
                Value::Bool(true)
            } else if value == "false" {
                Value::Bool(false)
            } else {
                Value::String(value.to_string())
            }
        }
        KeyKind::Port | KeyKind::Str => Value::String(value.to_string()),
    }
}

pub fn format_value(v: &Value) -> String {
    match v {
        Value::String(s) => s.clone(),
        Value::Bool(b) => b.to_string(),
        Value::Number(n) => n.to_string(),
        Value::Null => "null".to_string(),
        Value::Array(arr) => {
            let parts: Vec<String> = arr.iter().map(format_value).collect();
            format!("[{}]", parts.join(" "))
        }
        Value::Object(obj) => {
            let parts: Vec<String> = obj
                .iter()
                .map(|(k, v)| format!("{k}:{}", format_value(v)))
                .collect();
            format!("map[{}]", parts.join(" "))
        }
    }
}

pub fn resolve_urls(base_url: &str) -> Result<(String, String), String> {
    let trimmed = base_url.trim().trim_end_matches('/');
    if trimmed.is_empty() {
        return Err("upstream_base_url is empty".to_string());
    }
    if trimmed.contains('?') || trimmed.contains('#') {
        return Err(format!(
            "upstream_base_url must not contain query or fragment: {trimmed}"
        ));
    }
    let rest = trimmed
        .strip_prefix("https://")
        .or_else(|| trimmed.strip_prefix("http://"))
        .ok_or_else(|| format!("upstream_base_url must be http or https: {trimmed}"))?;
    let (authority, path) = match rest.find('/') {
        Some(idx) => (&rest[..idx], &rest[idx..]),
        None => (rest, ""),
    };
    if authority.is_empty() {
        return Err(format!("upstream_base_url missing host: {trimmed}"));
    }

    let segments: Vec<&str> = path.split('/').filter(|s| !s.is_empty()).collect();
    if segments.ends_with(&["chat", "completions"]) {
        let root = trimmed.strip_suffix("/chat/completions").unwrap_or(trimmed);
        return Ok((trimmed.to_string(), format!("{root}/models")));
    }
    if let Some(&last) = segments.last() {
        if last == "chat" || last == "completions" {
            return Err(format!(
                "invalid upstream_base_url path ending in /{last}: {trimmed}"
            ));
        }
        if is_version_segment(last) {
            return Ok((
                format!("{trimmed}/chat/completions"),
                format!("{trimmed}/models"),
            ));
        }
    }
    Ok((
        format!("{trimmed}/v1/chat/completions"),
        format!("{trimmed}/v1/models"),
    ))
}

fn is_version_segment(seg: &str) -> bool {
    let mut chars = seg.chars();
    matches!(chars.next(), Some('v' | 'V'))
        && chars.clone().count() > 0
        && chars.all(|c| c.is_ascii_digit())
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::HashMap;

    fn temp_path(name: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!("xcc-cfg-test-{}-{name}", std::process::id()));
        let _ = fs::create_dir_all(&dir);
        dir.join("test-xcc.json")
    }

    #[test]
    fn load_defaults() {
        let cfg = load_with_env(Some(Path::new("/nonexistent-path-xcc.json")), |_| None).unwrap();
        assert_eq!(cfg.bind, "127.0.0.1");
        assert_eq!(cfg.port, 3000);
        assert_eq!(cfg.reasoning_override, "from-client");
        assert!(!default_path().as_os_str().is_empty());
    }

    #[test]
    fn load_env_overrides_and_expansion() {
        let mut env = HashMap::new();
        env.insert("XCC_BIND", "0.0.0.0");
        env.insert("XCC_PORT", "9999");
        env.insert("XCC_AUTH_TOKEN", "test-token-123");
        env.insert("XCC_MODEL", "openrouter/auto");
        env.insert("XCC_REASONING_OVERRIDE", "high");
        env.insert("MY_KEY", "secret-val");

        let p = temp_path("env-override");
        fs::write(
            &p,
            r#"{"upstream_base_url":"https://api.example.com/","upstream_api_key":"$MY_KEY","port":4000,"extra_unknown":"keep-me"}"#,
        )
        .unwrap();

        let cfg = load_with_env(Some(&p), |k| env.get(k).map(|v| (*v).to_string())).unwrap();
        assert_eq!(cfg.bind, "0.0.0.0");
        assert_eq!(cfg.port, 9999);
        assert_eq!(cfg.auth_token, "test-token-123");
        assert_eq!(cfg.model, "openrouter/auto");
        assert_eq!(cfg.reasoning_override, "high");
        assert_eq!(cfg.upstream_base_url, "https://api.example.com");
        assert_eq!(cfg.upstream_api_key, "secret-val");
        let _ = fs::remove_dir_all(p.parent().unwrap());
    }

    #[test]
    fn numeric_port_and_unknown_key_preservation() {
        let p = temp_path("numeric-port");
        fs::write(&p, r#"{"port": 8080, "custom": {"a": 1}}"#).unwrap();
        let cfg = load_with_env(Some(&p), |_| None).unwrap();
        assert_eq!(cfg.port, 8080);

        set(&p, "model", "m1").unwrap();
        let raw = load_raw(&p).unwrap();
        assert_eq!(raw.get("port").and_then(Value::as_u64), Some(8080));
        assert_eq!(
            raw.get("custom")
                .and_then(|v| v.get("a"))
                .and_then(Value::as_i64),
            Some(1)
        );
        let _ = fs::remove_dir_all(p.parent().unwrap());
    }

    #[test]
    fn load_raw_missing_and_existing() {
        let p = temp_path("raw");
        assert!(load_raw(&p).unwrap().is_empty());

        fs::write(&p, r#"{"bind": "0.0.0.0", "port": "9999"}"#).unwrap();
        let m = load_raw(&p).unwrap();
        assert_eq!(m.get("bind").and_then(Value::as_str), Some("0.0.0.0"));
        assert_eq!(m.get("port").and_then(Value::as_str), Some("9999"));
        let _ = fs::remove_dir_all(p.parent().unwrap());
    }

    #[test]
    fn invalid_json_names_file() {
        let p = temp_path("invalid-json");
        fs::write(&p, "{bad").unwrap();
        let err = load_raw(&p).unwrap_err();
        assert!(err.contains("test-xcc.json"), "err={err}");
        let _ = fs::remove_dir_all(p.parent().unwrap());
    }

    #[test]
    fn set_get_remove_and_fallback_models() {
        let p = temp_path("crud");
        set(&p, "upstream_base_url", "https://example.com/v1").unwrap();
        set(&p, "env.ANTHROPIC_MODEL", "test-model").unwrap();
        set(&p, "fallback_models", "model-a, model-b,model-c").unwrap();

        let m = load_raw(&p).unwrap();
        assert_eq!(
            lookup(&m, "env.ANTHROPIC_MODEL").and_then(Value::as_str),
            Some("test-model")
        );
        let fb = m.get("fallback_models").and_then(Value::as_array).unwrap();
        assert_eq!(fb.len(), 3);
        assert_eq!(fb[0].as_str(), Some("model-a"));

        remove(&p, "env.ANTHROPIC_MODEL").unwrap();
        remove(&p, "upstream_base_url").unwrap();
        let m2 = load_raw(&p).unwrap();
        assert!(lookup(&m2, "env.ANTHROPIC_MODEL").is_none());
        assert!(lookup(&m2, "upstream_base_url").is_none());
        let _ = fs::remove_dir_all(p.parent().unwrap());
    }

    #[test]
    fn url_resolution_table() {
        let ok_cases = [
            (
                "https://api.openai.com",
                "https://api.openai.com/v1/chat/completions",
                "https://api.openai.com/v1/models",
            ),
            (
                "https://api.openai.com/",
                "https://api.openai.com/v1/chat/completions",
                "https://api.openai.com/v1/models",
            ),
            (
                "https://openrouter.ai/api",
                "https://openrouter.ai/api/v1/chat/completions",
                "https://openrouter.ai/api/v1/models",
            ),
            (
                "https://openrouter.ai/api/v1",
                "https://openrouter.ai/api/v1/chat/completions",
                "https://openrouter.ai/api/v1/models",
            ),
            (
                "https://gw.example.com/v2",
                "https://gw.example.com/v2/chat/completions",
                "https://gw.example.com/v2/models",
            ),
            (
                "https://gw.example.com/V2",
                "https://gw.example.com/V2/chat/completions",
                "https://gw.example.com/V2/models",
            ),
            (
                "https://open.bigmodel.cn/api/paas/v4",
                "https://open.bigmodel.cn/api/paas/v4/chat/completions",
                "https://open.bigmodel.cn/api/paas/v4/models",
            ),
            (
                "https://gw.example.com/v2/chat/completions/",
                "https://gw.example.com/v2/chat/completions",
                "https://gw.example.com/v2/models",
            ),
            (
                "http://localhost:11434",
                "http://localhost:11434/v1/chat/completions",
                "http://localhost:11434/v1/models",
            ),
        ];
        for (input, exp_chat, exp_models) in ok_cases {
            let (chat, models) = resolve_urls(input).unwrap();
            assert_eq!(chat, exp_chat, "input={input}");
            assert_eq!(models, exp_models, "input={input}");
        }

        let err_cases = [
            "https://gw.example.com/v2/chat",
            "https://gw.example.com/v2/completions",
            "https://api.openai.com?x=1",
            "https://api.openai.com#f",
            "ftp://api.openai.com",
            "",
        ];
        for input in err_cases {
            assert!(resolve_urls(input).is_err(), "expected error for {input}");
        }
    }
}
