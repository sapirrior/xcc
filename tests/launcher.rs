use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::process::Command;

#[test]
fn stub_claude_exits_3_with_all_env_vars_and_truncates_log() {
    let dir = std::env::temp_dir().join(format!("xcc-launch-test-{}", std::process::id()));
    let _ = fs::remove_dir_all(&dir);
    fs::create_dir_all(&dir).unwrap();

    let cfg_path = dir.join("cfg.json");
    fs::write(
        &cfg_path,
        r#"{"upstream_base_url":"https://example.com","model":"nvidia/x","env":{"EXTRA_KEY":"val1"}}"#,
    )
    .unwrap();

    // Pre-fill ~/.xcc.log in fake HOME with >5 MB to verify truncation on start
    let log_path = dir.join(".xcc.log");
    fs::write(&log_path, vec![b'z'; 5 * 1024 * 1024 + 512]).unwrap();

    let stub = dir.join("claude-stub.sh");
    fs::write(&stub, "#!/bin/sh\nenv\necho \"ARGS:$*\"\nexit 3\n").unwrap();
    fs::set_permissions(&stub, fs::Permissions::from_mode(0o755)).unwrap();

    let bin = env!("CARGO_BIN_EXE_xcc");
    let out = Command::new(bin)
        .args([
            "-c",
            cfg_path.to_str().unwrap(),
            "-p",
            "0",
            "--",
            "--continue",
        ])
        .env("HOME", &dir)
        .env("XCC_CLAUDE_BIN", &stub)
        .output()
        .unwrap();

    assert_eq!(out.status.code(), Some(3));
    let stdout = String::from_utf8_lossy(&out.stdout);
    assert!(stdout.contains("ANTHROPIC_BASE_URL=http://127.0.0.1:"));
    assert!(stdout.contains("ANTHROPIC_API_KEY=xcc-proxy"));
    assert!(stdout.contains("CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY=1"));
    assert!(stdout.contains("CLAUDE_CODE_AUTO_COMPACT_WINDOW=190000"));
    assert!(stdout.contains("CLAUDE_CODE_AUTO_MODE_SERVER=0"));
    assert!(stdout.contains("DISABLE_AUTOUPDATER=1"));
    assert!(stdout.contains("DISABLE_FEEDBACK_COMMAND=1"));
    assert!(stdout.contains("DISABLE_ERROR_REPORTING=1"));
    assert!(stdout.contains("EXTRA_KEY=val1"));
    assert!(stdout.contains("ARGS:--continue"));

    let log_meta = fs::metadata(&log_path).unwrap();
    assert!(
        log_meta.len() < 4096,
        "log was not truncated: {}",
        log_meta.len()
    );

    let _ = fs::remove_dir_all(&dir);
}
