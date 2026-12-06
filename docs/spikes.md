# Phase 0 Spikes

Recorded on Termux (Android aarch64), `rustc 1.100.1`.

## S1: `ureq` + `rustls` on Termux aarch64
- `ureq = { version = "3", default-features = false, features = ["rustls"] }` (`aws-lc-rs` / `aws-lc-sys` 0.47.0) builds cleanly on Termux aarch64 without needing the `ring` fallback (D2 not triggered).
- Verified HTTPS `GET https://example.com` (200) and `POST https://httpbin.org/post` (200).

## S2: `yokio` 0.1.4 + `yokio-macros` 0.1.0
- `yokio` re-exports `yokio_macros::{main, test}` directly (`#[yokio::main]`, `#[yokio::test]`), so no extra dependency is needed.
- `std::net::TcpListener` implements `yokio::AsSource` on Unix via `AsRawFd`. Because `yokio::watch` borrows `&S`, wrap `TcpListener` in `Arc<TcpListener>` so the callback can own a clone.
- `yokio::blocking_detached` uses `BlockingPool::new(256, Duration::from_secs(10))` (elastic pool capped at 256 workers, queuing above 256, 10 s idle timeout).
- Verified 100 parallel accepts + 200 concurrent `blocking_detached` jobs + an intentional panic on connection 50: `yokio` catches worker panics and the runtime continues serving.

## S3: `ureq` 3.6.0 builder & streaming behavior
- Exact `Agent::config_builder()` methods:
  - `http_status_as_error(false)`
  - `max_redirects(0)`
  - `max_idle_connections(0)`
  - `max_idle_connections_per_host(0)`
  - `max_idle_age(Duration::ZERO)`
  - `timeout_connect(Some(Duration::from_secs(30)))`
  - `timeout_per_read(Some(Duration::from_secs(600)))`
  - `timeout_global(None)`
- Verified against local `TcpListener`:
  - 401 response body is readable when `http_status_as_error(false)` is set.
  - `BufReader::new(res.body_mut().as_reader()).read_until(b'\n', &mut line)` yields SSE lines incrementally as chunks arrive.
  - `as_reader()` has no 10 MiB limit (read 11 MiB cleanly; only `read_to_string()` is capped at 10 MiB by default).
  - `timeout_per_read` surfaces as `std::io::Error` with `ErrorKind::Other` (`"timeout: per read"`).
  - Connection pooling is disabled (4 requests opened 4 separate TCP connections).
