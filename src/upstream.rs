use serde_json::Value;
use std::time::Duration;

#[derive(Clone)]
pub struct Upstream {
    agent: ureq::Agent,
}

impl Upstream {
    pub fn new() -> Self {
        let agent: ureq::Agent = ureq::Agent::config_builder()
            .http_status_as_error(false)
            .max_redirects(0)
            .max_idle_connections(0)
            .max_idle_connections_per_host(0)
            .max_idle_age(Duration::ZERO)
            .timeout_connect(Some(Duration::from_secs(30)))
            .timeout_per_read(Some(Duration::from_secs(600)))
            .timeout_global(None)
            .build()
            .into();
        Self { agent }
    }

    pub fn send(
        &self,
        url: &str,
        api_key: &str,
        body: &[u8],
        stream: bool,
    ) -> Result<ureq::http::Response<ureq::Body>, String> {
        let mut req = self
            .agent
            .post(url)
            .header("Content-Type", "application/json")
            .header("Accept-Encoding", "identity");
        if !api_key.is_empty() {
            req = req.header("Authorization", &format!("Bearer {api_key}"));
        }
        if stream {
            req = req.header("Accept", "text/event-stream");
        }
        req.send(body).map_err(|e| e.to_string())
    }

    pub fn fetch_models(&self, models_url: &str, api_key: &str) -> Option<Vec<String>> {
        let mut req = self
            .agent
            .get(models_url)
            .header("Accept-Encoding", "identity");
        if !api_key.is_empty() {
            req = req.header("Authorization", &format!("Bearer {api_key}"));
        }
        let mut resp = req.call().ok()?;
        if !resp.status().is_success() {
            return None;
        }
        let body = resp.body_mut().read_to_string().ok()?;
        let val: Value = serde_json::from_str(&body).ok()?;
        let arr = val.get("data")?.as_array()?;
        let ids: Vec<String> = arr
            .iter()
            .filter_map(|item| item.get("id").and_then(Value::as_str).map(str::to_string))
            .collect();
        if ids.is_empty() {
            None
        } else {
            Some(ids)
        }
    }
}

impl Default for Upstream {
    fn default() -> Self {
        Self::new()
    }
}
