use xcc::{cli, config, launch, log, server};

use std::path::Path;
use std::process::ExitCode;
use std::sync::Arc;

fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    let cmd = match cli::parse(&args) {
        Ok(c) => c,
        Err(e) => {
            eprintln!("xcc: {e}");
            return ExitCode::from(1);
        }
    };

    match cmd {
        cli::Command::Help => {
            print_help();
            ExitCode::SUCCESS
        }
        cli::Command::Config(sub) => run_config(&sub),
        cli::Command::Run(run) => run_proxy(run),
    }
}

fn run_proxy(run: cli::RunArgs) -> ExitCode {
    let mut cfg = match config::load(run.config.as_deref().map(Path::new)) {
        Ok(c) => c,
        Err(e) => {
            eprintln!("xcc: config error: {e}");
            return ExitCode::from(1);
        }
    };
    if let Some(p) = run.port {
        cfg.port = p;
    }
    if run.debug {
        cfg.debug = true;
    }
    if cfg.upstream_base_url.is_empty() {
        eprintln!("xcc: UPSTREAM_BASE_URL is required (set in ~/.xcc.json or via 'xcc config set upstream_base_url <url>')");
        return ExitCode::from(1);
    }
    let logger = if run.no_launch {
        log::Logger::stderr(cfg.debug)
    } else {
        match log::Logger::file(&log::Logger::default_log_path(), cfg.debug) {
            Ok(l) => l,
            Err(_) => log::Logger::stderr(cfg.debug),
        }
    };
    let (listener, addr) = match server::bind_listener(&cfg.bind, cfg.port, !run.no_launch) {
        Ok(v) => v,
        Err(e) => {
            eprintln!("xcc: listen error: {e}");
            return ExitCode::from(1);
        }
    };
    let cfg_clone = cfg.clone();
    let state = match server::AppState::new(cfg, logger.clone()) {
        Ok(s) => Arc::new(s),
        Err(e) => {
            eprintln!("xcc: config error: {e}");
            return ExitCode::from(1);
        }
    };
    if run.no_launch {
        eprintln!("xcc listening on http://{addr}");
    } else {
        logger.info(&format!("listening on http://{addr}"));
        let args = run.claude_args;
        std::thread::spawn(move || launch::spawn_and_exit(cfg_clone, addr, args));
    }
    if let Err(e) = server::serve(listener, state) {
        eprintln!("xcc: server error: {e}");
        return ExitCode::from(1);
    }
    ExitCode::SUCCESS
}

fn run_config(args: &[String]) -> ExitCode {
    let Some(sub) = args.first().map(String::as_str) else {
        print_config_usage();
        return ExitCode::from(1);
    };
    let path = config::default_path();
    match sub {
        "path" => println!("{}", path.display()),
        "list" => match config::load_raw(&path) {
            Ok(m) if m.is_empty() => println!("(empty)"),
            Ok(m) => {
                for (k, v) in &m {
                    println!("{k} = {}", config::format_value(v));
                }
            }
            Err(e) => return fail(&format!("config error: {e}")),
        },
        "get" => {
            let Some(key) = args.get(1) else {
                return fail("usage: xcc config get <key>");
            };
            let m = match config::load_raw(&path) {
                Ok(m) => m,
                Err(e) => return fail(&format!("config error: {e}")),
            };
            let Some(val) = config::lookup(&m, key) else {
                return fail(&format!("key not found: {key}"));
            };
            println!("{}", config::format_value(val));
        }
        "set" => {
            let (Some(key), Some(val)) = (args.get(1), args.get(2)) else {
                return fail("usage: xcc config set <key> <value>");
            };
            if let Err(e) = config::set(&path, key, val) {
                return fail(&format!("failed to set {key}: {e}"));
            }
            println!("set {key} = {val}");
        }
        "remove" => {
            let Some(key) = args.get(1) else {
                return fail("usage: xcc config remove <key>");
            };
            if let Err(e) = config::remove(&path, key) {
                return fail(&format!("failed to remove {key}: {e}"));
            }
            println!("removed {key}");
        }
        other => return fail(&format!("unknown config command: {other}")),
    }
    ExitCode::SUCCESS
}

fn fail(msg: &str) -> ExitCode {
    eprintln!("xcc: {msg}");
    ExitCode::from(1)
}

fn print_config_usage() {
    eprintln!("Usage: xcc config <command> [args]\n\nCommands:\n  path      Show config file path\n  list      List all config values\n  get <k>   Get a config value\n  set <k> <v>\n  remove <k>");
}

fn print_help() {
    println!("xcc - extended Claude Code: Anthropic-to-OpenAI protocol proxy\n");
    println!("Usage:\n  xcc                              Run the proxy and launch Claude Code\n  xcc config <command> [args]      Manage ~/.xcc.json configuration\n  xcc help                         Show this help\n");
    println!("Config commands:\n  path                             Show config file path\n  list                             List all config values\n  get <key>                        Get a config value\n  set <key> <value>                Set or add a config value\n  remove <key>                     Remove a config value");
}
