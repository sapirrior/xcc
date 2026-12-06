pub mod request;
pub mod response;
pub mod sse;
pub mod stream;

pub fn route_model(request_model: &str, configured_model: &str) -> String {
    if !configured_model.is_empty() && request_model.to_ascii_lowercase().starts_with("claude") {
        configured_model.to_string()
    } else {
        request_model.to_string()
    }
}
