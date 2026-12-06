use serde_json::{json, Value};
use std::collections::BTreeMap;
use std::io::{self, BufRead, BufReader, Read, Write};
use std::net::TcpStream;
use std::time::Duration;

pub const MAX_HEADER_BYTES: usize = 64 * 1024;
pub const MAX_BODY_BYTES: usize = 64 * 1024 * 1024;
const READ_TIMEOUT: Duration = Duration::from_secs(30);

#[derive(Debug)]
pub struct Request {
    pub method: String,
    pub path: String,
    pub headers: BTreeMap<String, String>,
    pub body: Vec<u8>,
}

impl Request {
    pub fn header(&self, name: &str) -> Option<&str> {
        self.headers
            .get(&name.to_ascii_lowercase())
            .map(String::as_str)
    }
}

#[derive(Debug)]
pub enum ReadError {
    TooLarge(u16, &'static str),
    BadRequest(&'static str),
    Io(io::Error),
}

impl From<io::Error> for ReadError {
    fn from(e: io::Error) -> Self {
        Self::Io(e)
    }
}

pub fn read_request(stream: &mut TcpStream) -> Result<Request, ReadError> {
    let _ = stream.set_read_timeout(Some(READ_TIMEOUT));

    let clone = stream.try_clone()?;
    let mut reader = BufReader::new(clone);
    let header_bytes = read_header_block(&mut reader)?;
    let (method, path, headers) = parse_headers(&header_bytes)?;

    if headers
        .get("expect")
        .is_some_and(|v| v.eq_ignore_ascii_case("100-continue"))
    {
        stream.write_all(b"HTTP/1.1 100 Continue\r\n\r\n")?;
        stream.flush()?;
    }

    let body = if is_chunked(&headers) {
        read_chunked_body(&mut reader)?
    } else if let Some(cl) = headers.get("content-length") {
        let len: usize = cl
            .trim()
            .parse()
            .map_err(|_| ReadError::BadRequest("invalid content-length"))?;
        if len > MAX_BODY_BYTES {
            return Err(ReadError::TooLarge(413, "request body too large"));
        }
        let mut buf = vec![0u8; len];
        reader.read_exact(&mut buf)?;
        buf
    } else {
        Vec::new()
    };

    let _ = stream.set_read_timeout(None);
    Ok(Request {
        method,
        path,
        headers,
        body,
    })
}

fn read_header_block<R: BufRead>(reader: &mut R) -> Result<Vec<u8>, ReadError> {
    let mut buf = Vec::with_capacity(1024);
    loop {
        let mut line = Vec::new();
        let n = reader.read_until(b'\n', &mut line)?;
        if n == 0 {
            return Err(ReadError::BadRequest("unexpected EOF in headers"));
        }
        if buf.len() + line.len() > MAX_HEADER_BYTES {
            return Err(ReadError::TooLarge(431, "request headers too large"));
        }
        buf.extend_from_slice(&line);
        if line == b"\r\n" || line == b"\n" {
            return Ok(buf);
        }
    }
}

fn parse_headers(raw: &[u8]) -> Result<(String, String, BTreeMap<String, String>), ReadError> {
    let text =
        std::str::from_utf8(raw).map_err(|_| ReadError::BadRequest("non-utf8 request headers"))?;
    let mut lines = text.split('\n').map(|l| l.trim_end_matches('\r'));
    let req_line = lines
        .next()
        .ok_or(ReadError::BadRequest("missing request line"))?;
    let mut parts = req_line.split_whitespace();
    let method = parts
        .next()
        .ok_or(ReadError::BadRequest("missing method"))?
        .to_string();
    let target = parts
        .next()
        .ok_or(ReadError::BadRequest("missing target"))?;
    let _version = parts
        .next()
        .ok_or(ReadError::BadRequest("missing HTTP version"))?;
    let path = target.split('?').next().unwrap_or(target).to_string();

    let mut headers = BTreeMap::new();
    for line in lines {
        if line.is_empty() {
            continue;
        }
        if let Some((k, v)) = line.split_once(':') {
            headers.insert(k.trim().to_ascii_lowercase(), v.trim().to_string());
        }
    }
    Ok((method, path, headers))
}

fn is_chunked(headers: &BTreeMap<String, String>) -> bool {
    headers
        .get("transfer-encoding")
        .is_some_and(|v| v.to_ascii_lowercase().contains("chunked"))
}

fn read_chunked_body<R: BufRead>(reader: &mut R) -> Result<Vec<u8>, ReadError> {
    let mut out = Vec::new();
    loop {
        let mut size_line = String::new();
        let n = reader.read_line(&mut size_line)?;
        if n == 0 {
            return Err(ReadError::BadRequest("unexpected EOF in chunked body"));
        }
        let size_hex = size_line
            .trim_end_matches(['\r', '\n'])
            .split(';')
            .next()
            .unwrap_or("")
            .trim();
        let size = usize::from_str_radix(size_hex, 16)
            .map_err(|_| ReadError::BadRequest("invalid chunk size"))?;
        if size == 0 {
            // Drain trailers until blank line
            loop {
                let mut trailer = String::new();
                let tn = reader.read_line(&mut trailer)?;
                if tn == 0 || trailer == "\r\n" || trailer == "\n" {
                    break;
                }
            }
            return Ok(out);
        }
        if out.len() + size > MAX_BODY_BYTES {
            return Err(ReadError::TooLarge(413, "request body too large"));
        }
        let start = out.len();
        out.resize(start + size, 0);
        reader.read_exact(&mut out[start..])?;
        let mut crlf = [0u8; 2];
        reader.read_exact(&mut crlf)?;
    }
}

pub fn reason_phrase(status: u16) -> &'static str {
    match status {
        200 => "OK",
        400 => "Bad Request",
        401 => "Unauthorized",
        403 => "Forbidden",
        404 => "Not Found",
        405 => "Method Not Allowed",
        413 => "Payload Too Large",
        422 => "Unprocessable Entity",
        429 => "Too Many Requests",
        431 => "Request Header Fields Too Large",
        500 => "Internal Server Error",
        502 => "Bad Gateway",
        503 => "Service Unavailable",
        529 => "Overloaded",
        _ => "Unknown",
    }
}

pub fn write_json(
    stream: &mut TcpStream,
    status: u16,
    extra_headers: &[(&str, &str)],
    value: &Value,
) -> io::Result<()> {
    let body = serde_json::to_vec(value).unwrap_or_else(|_| b"{}".to_vec());
    let mut head = format!(
        "HTTP/1.1 {status} {}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n",
        reason_phrase(status),
        body.len()
    );
    for (k, v) in extra_headers {
        let clean_v = v.replace(['\r', '\n'], "");
        head.push_str(&format!("{k}: {clean_v}\r\n"));
    }
    head.push_str("\r\n");
    stream.write_all(head.as_bytes())?;
    stream.write_all(&body)?;
    stream.flush()
}

pub fn write_error(
    stream: &mut TcpStream,
    status: u16,
    err_type: &str,
    message: &str,
    extra_headers: &[(&str, &str)],
) -> io::Result<()> {
    let body = json!({
        "type": "error",
        "error": {
            "type": err_type,
            "message": message,
        }
    });
    write_json(stream, status, extra_headers, &body)
}

pub struct SseWriter {
    stream: TcpStream,
}

impl SseWriter {
    pub fn start(mut stream: TcpStream) -> io::Result<Self> {
        let _ = stream.set_nodelay(true);
        stream.write_all(
            b"HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nCache-Control: no-cache\r\nX-Accel-Buffering: no\r\nConnection: close\r\n\r\n",
        )?;
        stream.flush()?;
        Ok(Self { stream })
    }

    pub fn send(&mut self, event: &str, data: &Value) -> io::Result<()> {
        let json_str = serde_json::to_string(data).unwrap_or_else(|_| "{}".to_string());
        write!(self.stream, "event: {event}\ndata: {json_str}\n\n")?;
        self.stream.flush()
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::net::TcpListener;
    use std::thread;

    fn tcp_pair() -> (TcpStream, TcpStream) {
        let ln = TcpListener::bind("127.0.0.1:0").unwrap();
        let addr = ln.local_addr().unwrap();
        let t = thread::spawn(move || TcpStream::connect(addr).unwrap());
        let (srv, _) = ln.accept().unwrap();
        let cli = t.join().unwrap();
        (cli, srv)
    }

    #[test]
    fn fragmented_headers_and_content_length() {
        let (mut cli, mut srv) = tcp_pair();
        thread::spawn(move || {
            cli.write_all(b"POST /v1/messages?beta=true ").unwrap();
            thread::sleep(Duration::from_millis(10));
            cli.write_all(b"HTTP/1.1\r\nHost: x\r\nContent-Length: 5\r\n\r\nhe")
                .unwrap();
            thread::sleep(Duration::from_millis(10));
            cli.write_all(b"llo").unwrap();
        });
        let req = read_request(&mut srv).unwrap();
        assert_eq!(req.method, "POST");
        assert_eq!(req.path, "/v1/messages");
        assert_eq!(req.body, b"hello");
    }

    #[test]
    fn chunked_body_and_100_continue() {
        let (mut cli, mut srv) = tcp_pair();
        let h = thread::spawn(move || {
            cli.write_all(
                b"POST /v1/messages HTTP/1.1\r\nExpect: 100-continue\r\nTransfer-Encoding: chunked\r\n\r\n",
            )
            .unwrap();
            cli.flush().unwrap();
            let mut resp = [0u8; 64];
            let n = cli.read(&mut resp).unwrap();
            assert!(std::str::from_utf8(&resp[..n])
                .unwrap()
                .starts_with("HTTP/1.1 100 Continue"));
            cli.write_all(b"5;ext=1\r\nhello\r\n6\r\n world\r\n0\r\nX-Trailer: 1\r\n\r\n")
                .unwrap();
        });
        let req = read_request(&mut srv).unwrap();
        assert_eq!(req.body, b"hello world");
        h.join().unwrap();
    }

    #[test]
    fn oversize_header_rejected() {
        let (mut cli, mut srv) = tcp_pair();
        thread::spawn(move || {
            let _ = cli.write_all(b"GET /health HTTP/1.1\r\nX-Big: ");
            let big = vec![b'a'; MAX_HEADER_BYTES + 100];
            let _ = cli.write_all(&big);
            let _ = cli.write_all(b"\r\n\r\n");
        });
        let err = read_request(&mut srv).unwrap_err();
        assert!(matches!(err, ReadError::TooLarge(431, _)));
    }

    #[test]
    fn oversize_body_rejected() {
        let (mut cli, mut srv) = tcp_pair();
        thread::spawn(move || {
            let msg = format!(
                "POST /v1/messages HTTP/1.1\r\nContent-Length: {}\r\n\r\n",
                MAX_BODY_BYTES + 1
            );
            let _ = cli.write_all(msg.as_bytes());
        });
        let err = read_request(&mut srv).unwrap_err();
        assert!(matches!(err, ReadError::TooLarge(413, _)));
    }
}
