#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Command {
    Config(Vec<String>),
    Help,
    Run(RunArgs),
}

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct RunArgs {
    pub config: Option<String>,
    pub port: Option<u16>,
    pub no_launch: bool,
    pub debug: bool,
    pub claude_args: Vec<String>,
}

pub fn parse(args: &[String]) -> Result<Command, String> {
    if let Some(first) = args.first() {
        match first.as_str() {
            "config" => return Ok(Command::Config(args[1..].to_vec())),
            "help" | "-h" | "--help" => return Ok(Command::Help),
            _ => {}
        }
    }

    let mut run = RunArgs::default();
    let mut i = 0;
    while i < args.len() {
        let arg = &args[i];
        if arg == "--" {
            run.claude_args = args[i + 1..].to_vec();
            break;
        }
        if !arg.starts_with('-') || arg == "-" {
            run.claude_args = args[i..].to_vec();
            break;
        }

        let trimmed = arg
            .strip_prefix("--")
            .or_else(|| arg.strip_prefix('-'))
            .unwrap_or(arg);
        let (name, inline_val) = match trimmed.split_once('=') {
            Some((k, v)) => (k, Some(v)),
            None => (trimmed, None),
        };

        match name {
            "h" | "help" => return Ok(Command::Help),
            "no-launch" => {
                run.no_launch = parse_bool_flag(name, inline_val)?;
            }
            "d" | "debug" => {
                run.debug = parse_bool_flag(name, inline_val)?;
            }
            "c" | "config" => {
                let v = take_value(name, inline_val, args, &mut i)?;
                run.config = Some(v);
            }
            "p" | "port" => {
                let v = take_value(name, inline_val, args, &mut i)?;
                let port: u16 = v.parse().map_err(|_| format!("invalid port value: {v}"))?;
                run.port = Some(port);
            }
            _ => return Err(format!("flag provided but not defined: -{name}")),
        }
        i += 1;
    }

    Ok(Command::Run(run))
}

fn parse_bool_flag(name: &str, inline: Option<&str>) -> Result<bool, String> {
    match inline {
        None => Ok(true),
        Some("true") | Some("1") | Some("t") | Some("T") | Some("TRUE") => Ok(true),
        Some("false") | Some("0") | Some("f") | Some("F") | Some("FALSE") => Ok(false),
        Some(other) => Err(format!("invalid boolean value \"{other}\" for -{name}")),
    }
}

fn take_value(
    name: &str,
    inline: Option<&str>,
    args: &[String],
    idx: &mut usize,
) -> Result<String, String> {
    if let Some(v) = inline {
        return Ok(v.to_string());
    }
    *idx += 1;
    args.get(*idx)
        .cloned()
        .ok_or_else(|| format!("flag needs an argument: -{name}"))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn s(items: &[&str]) -> Vec<String> {
        items.iter().map(|x| (*x).to_string()).collect()
    }

    #[test]
    fn subcommands() {
        assert_eq!(
            parse(&s(&["config", "list"])).unwrap(),
            Command::Config(s(&["list"]))
        );
        assert_eq!(parse(&s(&["help"])).unwrap(), Command::Help);
        assert_eq!(parse(&s(&["-h"])).unwrap(), Command::Help);
        assert_eq!(parse(&s(&["--help"])).unwrap(), Command::Help);
    }

    #[test]
    fn go_flag_semantics() {
        let cmd = parse(&s(&[
            "-c=/tmp/a.json",
            "--port",
            "0",
            "--no-launch",
            "-d=true",
            "--",
            "--continue",
            "-p",
            "hi",
        ]))
        .unwrap();
        assert_eq!(
            cmd,
            Command::Run(RunArgs {
                config: Some("/tmp/a.json".into()),
                port: Some(0),
                no_launch: true,
                debug: true,
                claude_args: s(&["--continue", "-p", "hi"]),
            })
        );
    }

    #[test]
    fn unknown_flag_errors() {
        assert!(parse(&s(&["--nope"])).is_err());
    }
}
