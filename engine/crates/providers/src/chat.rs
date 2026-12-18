//! Chat completions, which `protocore-openai` speaks whole, and the providers whose own turns of
//! that API it does not know.

use std::sync::Arc;

use bytes::Bytes;
use protocore::ports::{PortError, PortFuture};
use protocore_openai::host::{self, Host};
use protocore_openai::http::{read_limited, request_header_map, with_headers};
use protocore_openai::transport::{HostBody, HostLine, Opened, Posted, ReadLimits, Transport};
use serde::Deserialize;
use serde_json::{Map, Value, json};
use tokio::sync::Mutex;

/// A provider's own turn of the API.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "snake_case")]
pub(crate) enum Quirk {
    /// Gemini signs its tool calls and refuses a conversation whose calls come back unsigned.
    GeminiSignatures,
    /// Alibaba's Qwen turns thinking off with a field of its own.
    QwenThinking,
    /// Z.AI drops the reasoning of earlier turns unless told to keep it, and a history that
    /// changes behind the request's back is never read from the cache.
    GlmThinking,
}

/// The value Google documents for calls that were never signed: those of another model, in a
/// conversation that moved here.
const UNSIGNED: &str = "skip_thought_signature_validator";
const SIGNATURE: &str = "gemini.tool_call";

impl Quirk {
    fn request(self, body: &mut Map<String, Value>) {
        match self {
            Self::QwenThinking => {
                let Some(effort) = body.get("reasoning_effort").cloned() else {
                    return;
                };
                body.insert("enable_thinking".into(), json!(effort != "none"));
                if effort == "none" {
                    body.remove("reasoning_effort");
                }
            }
            Self::GlmThinking => {
                if let Some(Value::Object(thinking)) = body.get_mut("thinking")
                    && thinking["type"] == "enabled"
                {
                    thinking.insert("clear_thinking".into(), json!(false));
                }
            }
            Self::GeminiSignatures => {
                let messages = body.get_mut("messages").and_then(Value::as_array_mut);
                for message in messages.into_iter().flatten() {
                    if let Value::Object(message) = message {
                        sign(message);
                    }
                }
            }
        }
    }

    /// A line of the reply. `protocore-openai` keeps what comes as `reasoning_details` and sends
    /// it back with its message, so the signatures travel as that.
    fn line(self, line: String) -> String {
        if self != Self::GeminiSignatures || !line.contains("\"extra_content\"") {
            return line;
        }
        let Some(mut chunk) = line
            .strip_prefix("data:")
            .and_then(|data| serde_json::from_str::<Value>(data).ok())
        else {
            return line;
        };
        let choices = chunk.get_mut("choices").and_then(Value::as_array_mut);
        for choice in choices.into_iter().flatten() {
            let Some(Value::Object(delta)) = choice.get_mut("delta") else {
                continue;
            };
            let signed: Vec<Value> = delta
                .get("tool_calls")
                .and_then(Value::as_array)
                .into_iter()
                .flatten()
                .filter(|call| call["extra_content"].is_object())
                .map(|call| {
                    json!({
                        "type": SIGNATURE,
                        "id": call["id"],
                        "extra_content": call["extra_content"],
                    })
                })
                .collect();
            if !signed.is_empty() {
                delta.insert("reasoning_details".into(), Value::Array(signed));
            }
        }
        format!("data: {chunk}")
    }
}

/// Puts the signatures of a reply back on its calls.
fn sign(message: &mut Map<String, Value>) {
    let details = message.remove("reasoning_details");
    let signatures: Vec<&Value> = details
        .as_ref()
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
        .filter(|detail| detail["type"] == SIGNATURE)
        .collect();
    let calls = message.get_mut("tool_calls").and_then(Value::as_array_mut);
    for (index, call) in calls.into_iter().flatten().enumerate() {
        let signature = signatures.iter().find(|detail| detail["id"] == call["id"]);
        match signature {
            Some(detail) => call["extra_content"] = detail["extra_content"].clone(),
            // Only the first of parallel calls is ever signed.
            None if index == 0 => {
                call["extra_content"] = json!({"google": {"thought_signature": UNSIGNED}});
            }
            None => {}
        }
    }
}

/// The HTTP client `protocore-openai` is given for a provider with a [`Quirk`].
pub(crate) struct QuirkTransport {
    pub client: reqwest::Client,
    pub quirk: Quirk,
}

impl QuirkTransport {
    fn request(
        &self,
        url: &str,
        body: &Bytes,
        headers: &[(String, String)],
    ) -> Result<reqwest::RequestBuilder, PortError> {
        let failed = |message: String| PortError::exception(["builtins.ValueError"], message);
        let mut body: Map<String, Value> =
            serde_json::from_slice(body).map_err(|error| failed(error.to_string()))?;
        self.quirk.request(&mut body);
        let headers = request_header_map(headers).map_err(failed)?;
        let body = serde_json::to_vec(&body).map_err(|error| failed(error.to_string()))?;
        Ok(with_headers(self.client.post(url), &headers).body(body))
    }
}

/// The name `protocore-openai` knows a failure of a host's client by.
fn raised(error: reqwest::Error) -> PortError {
    let (class, family) = if error.is_timeout() {
        ("httpx.ReadTimeout", "httpx.TimeoutException")
    } else if error.is_connect() {
        ("httpx.ConnectError", "httpx.NetworkError")
    } else {
        ("httpx.ReadError", "httpx.NetworkError")
    };
    let classes = [
        class,
        family,
        "httpx.TransportError",
        "httpx.RequestError",
        "httpx.HTTPError",
        "builtins.Exception",
    ];
    PortError::exception(classes, error.without_url().to_string())
}

fn header_pairs(response: &reqwest::Response) -> Vec<(String, String)> {
    response
        .headers()
        .iter()
        .map(|(name, value)| {
            let value = String::from_utf8_lossy(value.as_bytes()).into_owned();
            (name.as_str().to_owned(), value)
        })
        .collect()
}

async fn whole(response: reqwest::Response, limit: usize) -> Result<HostBody, PortError> {
    use protocore_openai::http::BodyError;
    match read_limited(response, limit).await {
        Ok(body) => Ok(HostBody::Read(body)),
        Err(BodyError::Http(error)) => Err(raised(error)),
        Err(_) => Ok(HostBody::PastLimit),
    }
}

impl Transport for QuirkTransport {
    fn post(
        &self,
        _host: &Host,
        url: &str,
        body: Bytes,
        headers: &[(String, String)],
        limits: ReadLimits,
    ) -> PortFuture<'static, Posted> {
        let request = self.request(url, &body, headers);
        host::callback(async move {
            let response = request?.send().await.map_err(raised)?;
            let status = response.status().as_u16();
            let headers = header_pairs(&response);
            let limit = if status < 400 {
                limits.response
            } else {
                limits.refusal
            };
            Ok(Posted {
                status,
                headers,
                body: whole(response, limit).await?,
            })
        })
    }

    fn open(
        &self,
        _host: &Host,
        url: &str,
        body: Bytes,
        headers: &[(String, String)],
        limits: ReadLimits,
    ) -> PortFuture<'static, Box<dyn Opened>> {
        let request = self.request(url, &body, headers);
        let quirk = self.quirk;
        host::callback(async move {
            let response = request?.send().await.map_err(raised)?;
            let opened: Box<dyn Opened> = Box::new(OpenedResponse {
                status: response.status().as_u16(),
                headers: header_pairs(&response),
                body: Arc::new(Mutex::new(Body {
                    response: Some(response),
                    unread: Vec::new(),
                })),
                limits,
                quirk,
            });
            Ok(opened)
        })
    }
}

struct Body {
    /// `None` once the body is over or given up.
    response: Option<reqwest::Response>,
    unread: Vec<u8>,
}

struct OpenedResponse {
    status: u16,
    headers: Vec<(String, String)>,
    body: Arc<Mutex<Body>>,
    limits: ReadLimits,
    quirk: Quirk,
}

impl Opened for OpenedResponse {
    fn status(&self) -> u16 {
        self.status
    }

    fn headers(&self) -> Vec<(String, String)> {
        self.headers.clone()
    }

    fn line(&self, _host: &Host) -> PortFuture<'static, HostLine> {
        let body = Arc::clone(&self.body);
        let (limit, quirk) = (self.limits.line, self.quirk);
        host::callback(async move {
            let mut body = body.lock().await;
            loop {
                if let Some(end) = body.unread.iter().position(|byte| *byte == b'\n') {
                    let line: Vec<u8> = body.unread.drain(..=end).collect();
                    let line = String::from_utf8_lossy(&line);
                    let line = line.trim_end_matches(['\r', '\n']).to_owned();
                    return Ok(HostLine::Line(quirk.line(line)));
                }
                if body.unread.len() > limit {
                    return Ok(HostLine::PastLimit);
                }
                let chunk = match &mut body.response {
                    Some(response) => response.chunk().await.map_err(raised)?,
                    None => None,
                };
                match chunk {
                    Some(chunk) => body.unread.extend_from_slice(&chunk),
                    None if body.unread.is_empty() => {
                        body.response = None;
                        return Ok(HostLine::End);
                    }
                    None => {
                        body.response = None;
                        let line = std::mem::take(&mut body.unread);
                        let line = String::from_utf8_lossy(&line).into_owned();
                        return Ok(HostLine::Line(quirk.line(line)));
                    }
                }
            }
        })
    }

    fn read(&self, _host: &Host) -> PortFuture<'static, HostBody> {
        let body = Arc::clone(&self.body);
        let limit = self.limits.refusal;
        host::callback(async move {
            match body.lock().await.response.take() {
                Some(response) => whole(response, limit).await,
                None => Ok(HostBody::Read(Bytes::new())),
            }
        })
    }

    fn close(&self, _host: &Host) -> PortFuture<'static, ()> {
        let body = Arc::clone(&self.body);
        host::callback(async move {
            body.lock().await.response = None;
            Ok(())
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn object(value: Value) -> Map<String, Value> {
        value.as_object().cloned().unwrap()
    }

    #[test]
    fn qwen_is_told_not_to_think_in_its_own_field() {
        let mut body = object(json!({"reasoning_effort": "none"}));
        Quirk::QwenThinking.request(&mut body);
        assert_eq!(Value::Object(body), json!({"enable_thinking": false}));
        let mut body = object(json!({"reasoning_effort": "high"}));
        Quirk::QwenThinking.request(&mut body);
        assert_eq!(
            Value::Object(body),
            json!({"reasoning_effort": "high", "enable_thinking": true})
        );
    }

    #[test]
    fn foreign_calls_get_the_documented_stand_in_signature() {
        let mut body = object(json!({"messages": [
            {"role": "user", "content": "x"},
            {"role": "assistant", "tool_calls": [{"id": "a"}, {"id": "b"}]},
        ]}));
        Quirk::GeminiSignatures.request(&mut body);
        assert_eq!(
            body["messages"][1]["tool_calls"],
            json!([
                {"id": "a", "extra_content": {"google": {"thought_signature": UNSIGNED}}},
                {"id": "b"},
            ])
        );
    }
}
