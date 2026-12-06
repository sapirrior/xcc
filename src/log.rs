use std::fs::{self, File, OpenOptions};
use std::io::{self, Write};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

const MAX_LOG_BYTES: u64 = 5 * 1024 * 1024;

#[derive(Clone)]
pub struct Logger {
    inner: Arc<Inner>,
}

struct Inner {
    debug: bool,
    sink: Mutex<Sink>,
    req_seq: AtomicU64,
}

enum Sink {
    Stderr,
    File(File),
}

pub struct RequestLog<'a> {
    pub id: u64,
    pub req_model: &'a str,
    pub upstream_model: &'a str,
    pub stream: bool,
    pub status: u16,
    pub ttfb: Duration,
    pub total: Duration,
    pub input_tokens: u64,
    pub output_tokens: u64,
    pub stop_reason: &'a str,
    pub err: Option<&'a str>,
    pub url: Option<&'a str>,
    pub req_bytes: usize,
}

impl Logger {
    pub fn stderr(debug: bool) -> Self {
        Self {
            inner: Arc::new(Inner {
                debug,
                sink: Mutex::new(Sink::Stderr),
                req_seq: AtomicU64::new(1),
            }),
        }
    }

    pub fn file(path: &Path, debug: bool) -> io::Result<Self> {
        if let Ok(meta) = fs::metadata(path) {
            if meta.len() >= MAX_LOG_BYTES {
                let _ = OpenOptions::new().write(true).truncate(true).open(path);
            }
        }
        let file = OpenOptions::new().create(true).append(true).open(path)?;
        Ok(Self {
            inner: Arc::new(Inner {
                debug,
                sink: Mutex::new(Sink::File(file)),
                req_seq: AtomicU64::new(1),
            }),
        })
    }

    pub fn default_log_path() -> PathBuf {
        match std::env::var_os("HOME") {
            Some(home) if !home.is_empty() => PathBuf::from(home).join(".xcc.log"),
            _ => PathBuf::from(".xcc.log"),
        }
    }

    pub fn is_debug(&self) -> bool {
        self.inner.debug
    }

    pub fn next_req_id(&self) -> u64 {
        self.inner.req_seq.fetch_add(1, Ordering::Relaxed)
    }

    pub fn info(&self, msg: &str) {
        self.write_line(msg);
    }

    pub fn debug(&self, msg: &str) {
        if self.inner.debug {
            self.write_line(msg);
        }
    }

    pub fn log_request(&self, r: &RequestLog<'_>) {
        let mut line = format!(
            "req={} {}->{} stream={} status={} ttfb={} total={} in={} out={} stop={}",
            r.id,
            r.req_model,
            r.upstream_model,
            u8::from(r.stream),
            r.status,
            fmt_duration(r.ttfb),
            fmt_duration(r.total),
            r.input_tokens,
            r.output_tokens,
            if r.stop_reason.is_empty() {
                "-"
            } else {
                r.stop_reason
            },
        );
        if self.inner.debug {
            if let Some(url) = r.url {
                line.push_str(&format!(" url={url}"));
            }
            line.push_str(&format!(" req_bytes={}", r.req_bytes));
        }
        if let Some(err) = r.err {
            let escaped = err.replace('"', "'").replace('\n', " ");
            line.push_str(&format!(" err=\"{escaped}\""));
        }
        self.write_line(&line);
    }

    fn write_line(&self, line: &str) {
        let Ok(mut guard) = self.inner.sink.lock() else {
            return;
        };
        match &mut *guard {
            Sink::Stderr => {
                let mut err = io::stderr().lock();
                let _ = writeln!(err, "{line}");
            }
            Sink::File(f) => {
                let _ = writeln!(f, "{line}");
                let _ = f.flush();
            }
        }
    }
}

fn fmt_duration(d: Duration) -> String {
    let ms = d.as_millis();
    if ms < 1000 {
        format!("{ms}ms")
    } else {
        format!("{:.1}s", d.as_secs_f64())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn fmt_duration_units() {
        assert_eq!(fmt_duration(Duration::from_millis(830)), "830ms");
        assert_eq!(fmt_duration(Duration::from_millis(12400)), "12.4s");
    }

    #[test]
    fn file_logger_truncates_above_5mb() {
        let dir = std::env::temp_dir().join(format!("xcc-log-test-{}", std::process::id()));
        let _ = fs::create_dir_all(&dir);
        let path = dir.join("test.log");
        {
            let mut f = File::create(&path).expect("create");
            let buf = vec![b'x'; (MAX_LOG_BYTES as usize) + 100];
            f.write_all(&buf).expect("write");
        }
        let logger = Logger::file(&path, false).expect("logger");
        logger.info("hello");
        let meta = fs::metadata(&path).expect("meta");
        assert!(meta.len() < 1024);
        let _ = fs::remove_dir_all(&dir);
    }
}
