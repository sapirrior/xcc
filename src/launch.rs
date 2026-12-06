use crate::config::{self, Config};
use std::collections::BTreeMap;
use std::io::ErrorKind;
use std::net::SocketAddr;
use std::process::{Command, ExitStatus, Stdio};

pub fn build_env(cfg: &Config, addr: SocketAddr) -> BTreeMap<String, String> {
    let mut env = BTreeMap::new();
    for (k, v) in std::env::vars() {
        if k == "ANTHROPIC_BASE_URL" || k == "ANTHROPIC_API_KEY" || k == "ANTHROPIC_AUTH_TOKEN" {
            continue;
        }
        env.insert(k, v);
    }

    env.insert("ANTHROPIC_BASE_URL".into(), format!("http://{addr}"));
    env.insert(
        "CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY".into(),
        "1".into(),
    );
    env.insert("CLAUDE_CODE_AUTO_COMPACT_WINDOW".into(), "190000".into());
    env.insert("CLAUDE_CODE_AUTO_MODE_SERVER".into(), "0".into());
    env.insert("DISABLE_AUTOUPDATER".into(), "1".into());
    env.insert("DISABLE_FEEDBACK_COMMAND".into(), "1".into());
    env.insert("DISABLE_ERROR_REPORTING".into(), "1".into());

    if !cfg.auth_token.is_empty() {
        env.insert("ANTHROPIC_AUTH_TOKEN".into(), cfg.auth_token.clone());
    } else {
        env.insert("ANTHROPIC_API_KEY".into(), "xcc-proxy".into());
    }

    for (k, v) in &cfg.env {
        let expanded = config::expand_env(v, &|name| env.get(name).cloned());
        env.insert(k.clone(), expanded);
    }
    env
}

pub fn exit_code(status: ExitStatus) -> i32 {
    if let Some(code) = status.code() {
        return code;
    }
    #[cfg(unix)]
    {
        use std::os::unix::process::ExitStatusExt;
        if let Some(sig) = status.signal() {
            return 128 + sig;
        }
    }
    1
}

pub fn spawn_and_exit(cfg: Config, addr: SocketAddr, args: Vec<String>) -> ! {
    let bin = std::env::var("XCC_CLAUDE_BIN").unwrap_or_else(|_| "claude".to_string());
    let env = build_env(&cfg, addr);

    let mut cmd = Command::new(&bin);
    cmd.args(&args)
        .stdin(Stdio::inherit())
        .stdout(Stdio::inherit())
        .stderr(Stdio::inherit())
        .env_clear()
        .envs(env);

    match cmd.status() {
        Ok(status) => std::process::exit(exit_code(status)),
        Err(e) if e.kind() == ErrorKind::NotFound => {
            eprintln!("xcc: failed to launch {bin}: {e}");
            if std::env::var("PREFIX")
                .unwrap_or_default()
                .contains("termux")
            {
                eprintln!(
                    "xcc: Termux hint: run `termux-fix-shebang $(which claude)` and try again"
                );
            }
            std::process::exit(1);
        }
        Err(e) => {
            eprintln!("xcc: failed to launch {bin}: {e}");
            std::process::exit(1);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn env_contains_required_vars_and_placeholder_key() {
        let mut cfg = Config::default();
        cfg.env.insert(
            "CUSTOM_FOO".into(),
            "bar-$CLAUDE_CODE_AUTO_MODE_SERVER".into(),
        );
        let addr: SocketAddr = "127.0.0.1:4321".parse().unwrap();
        let env = build_env(&cfg, addr);

        assert_eq!(
            env.get("ANTHROPIC_BASE_URL").map(String::as_str),
            Some("http://127.0.0.1:4321")
        );
        assert_eq!(
            env.get("ANTHROPIC_API_KEY").map(String::as_str),
            Some("xcc-proxy")
        );
        assert!(!env.contains_key("ANTHROPIC_AUTH_TOKEN"));
        assert_eq!(
            env.get("CLAUDE_CODE_AUTO_MODE_SERVER").map(String::as_str),
            Some("0")
        );
        assert_eq!(
            env.get("DISABLE_AUTOUPDATER").map(String::as_str),
            Some("1")
        );
        assert_eq!(env.get("CUSTOM_FOO").map(String::as_str), Some("bar-0"));
    }

    #[test]
    fn env_uses_auth_token_when_set() {
        let cfg = Config {
            auth_token: "tok-1".into(),
            ..Default::default()
        };
        let addr: SocketAddr = "127.0.0.1:4321".parse().unwrap();
        let env = build_env(&cfg, addr);
        assert_eq!(
            env.get("ANTHROPIC_AUTH_TOKEN").map(String::as_str),
            Some("tok-1")
        );
        assert!(!env.contains_key("ANTHROPIC_API_KEY"));
    }
}
