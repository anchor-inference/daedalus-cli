//! What the two wires written here share: a request sent, its stream of events read, and the
//! [`LlmProvider`] the loop drives. What is said on the wire is a [`Dialect`]'s.
//!
//! `chat` completions do not come through here; `protocore-openai` has its own of all this.

use std::collections::{BTreeMap, HashMap, VecDeque};
use std::sync::Arc;
use std::time::Duration;

use base64::Engine as _;
use base64::engine::general_purpose::STANDARD;
use protocore::contracts::llm::{
    FinishReason, LLMRequest, LLMResponse, LLMResponseUsage, LlmError, LlmErrorKind, ProviderDelta,
    ProviderDeltaKind as Kind, ProviderFailure, ProviderFailureReason as Failure, StreamCutNotice,
    VisionSupport,
};
use protocore::contracts::runtime_constants::LoopConstants;
use protocore::contracts::types::{
    ContentBlock, Message, MessageRole, StopReason, TextBlock, message_image_refs,
    message_tool_images,
};
use protocore::ports::drive::{CallCx, PortStream};
use protocore::ports::llm::{LlmProvider, ProviderStream, StreamItem, VisionCapability};
use protocore::ports::{PortError, PortFuture, ready};
use protocore::runtime::token_counting::estimate_tokens;
use protocore_openai::failures::error_for_response;
use protocore_openai::host::{self, Host};
use protocore_openai::http::{
    header_map, read_head, request_header_map, transport_error, with_headers,
};
use protocore_openai::provider::llm_port_error;
use protocore_openai::wire::ImageLoader;
use serde_json::{Map, Value, json};

/// The most bytes one event of a stream may hold; a server that sends more is broken.
const EVENT_LIMIT: usize = 16 << 20;
/// How much of a refusal is read: the verdict is in its first lines.
const REFUSAL_LIMIT: usize = 64 << 10;
/// How long a body is still read after the reply ended, so that its connection can be used again.
const DRAIN: Duration = Duration::from_secs(2);

/// Gives the key of the moment.
pub(crate) type LiveKey = Arc<dyn Fn() -> Option<String> + Send + Sync>;

/// Where requests go and what they carry besides the dialect's own.
#[derive(Clone)]
pub(crate) struct Endpoint {
    /// The provider's id, the name errors and replayed reasoning go by.
    pub provider: String,
    /// The API root.
    pub base_url: String,
    /// Credentials and the provider's extra headers.
    pub headers: Vec<(String, String)>,
    /// Where the bearer token is read before each request, for one that is soon another.
    pub live_key: Option<LiveKey>,
    pub client: reqwest::Client,
}

/// The images of a request by their blob reference, base64 already.
pub(crate) type Images = HashMap<String, (String, String)>;

/// One provider API: how a request is written and how its stream is read.
pub(crate) trait Dialect: Send + Sync + 'static {
    /// Under the API root, with its leading slash.
    fn path(&self) -> &'static str;
    /// Headers the dialect needs for `body`.
    fn headers(&self, body: &Map<String, Value>) -> Vec<(String, String)>;
    /// The streamed request.
    fn body(&self, request: &LLMRequest, images: &Images) -> Map<String, Value>;
    /// Constrains the reply to `schema`.
    fn constrain(&self, body: &mut Map<String, Value>, schema: &Map<String, Value>);
    fn reader(&self, request: &LLMRequest) -> Box<dyn Reader>;
    /// Takes out of `body` what `refusal`, a 400, objects to, when the request makes sense without
    /// it. `false` leaves the refusal standing.
    fn relent(&self, _body: &mut Map<String, Value>, _refusal: &str) -> bool {
        false
    }
    /// The provider's prompt cache, when its entries can be kept by reading them.
    fn kept_cache(&self) -> Option<&dyn KeptCache> {
        None
    }
}

/// A prompt cache whose entries live for a known time after they were last read.
pub(crate) trait KeptCache: Send + Sync {
    fn lifetime(&self) -> Duration;
    /// Makes `body` a request that has its prompt read and nothing written. `false` when this one
    /// has no such form.
    fn only_read(&self, body: &mut Map<String, Value>) -> bool;
    /// The usage told by the answer to such a request, which is not streamed.
    fn usage(&self, answer: &Map<String, Value>) -> Map<String, Value>;
}

/// Reads one reply.
pub(crate) trait Reader: Send + Sync {
    /// The deltas an event stands for. An error the provider reports inside the stream is an `Err`
    /// with the status it would have answered with.
    fn event(&mut self, event: &Map<String, Value>) -> Result<Vec<ProviderDelta>, StreamError>;
    /// Whether the event that ends a reply was read. A body that ends without it was cut.
    fn finished(&self) -> bool;
    /// What the loop is told last: the calls still open, then the usage and the finish.
    fn finish(&mut self) -> Vec<ProviderDelta>;
    /// The usage reported so far, for a reply the loop cut.
    fn usage(&self) -> Option<Map<String, Value>>;
}

/// A failure told inside a stream.
pub(crate) enum StreamError {
    /// An error object, and the HTTP status that means the same.
    Reported { status: i64, error: Value },
    /// The reply ended in a way that is no answer.
    Refused(LlmError),
}

/// A provider that speaks `dialect` at `endpoint`.
#[derive(Clone)]
pub(crate) struct Native {
    inner: Arc<Inner>,
}

struct Inner {
    endpoint: Endpoint,
    dialect: Box<dyn Dialect>,
    load_image: ImageLoader,
    takes_images: bool,
    constants: LoopConstants,
}

impl Native {
    pub fn new(
        endpoint: Endpoint,
        dialect: Box<dyn Dialect>,
        load_image: ImageLoader,
        takes_images: bool,
    ) -> Self {
        Self {
            inner: Arc::new(Inner {
                endpoint,
                dialect,
                load_image,
                takes_images,
                constants: LoopConstants::default(),
            }),
        }
    }

    fn open(&self, request: LLMRequest, schema: Option<Map<String, Value>>) -> NativeStream {
        let reader = self.inner.dialect.reader(&request);
        NativeStream {
            inner: Arc::clone(&self.inner),
            request,
            schema,
            reader,
            phase: Phase::Fresh,
            queue: VecDeque::new(),
            events: Events::default(),
            written: String::new(),
        }
    }

    /// How long the provider keeps what it cached, when a read makes that time begin again.
    pub fn cache_lifetime(&self) -> Option<Duration> {
        self.inner.dialect.kept_cache().map(KeptCache::lifetime)
    }

    /// Sends `request` once more, to have its prompt read and nothing answered. Gives the usage.
    pub async fn refresh(&self, request: &LLMRequest) -> Result<Map<String, Value>, PortError> {
        let inner = &self.inner;
        let name = &inner.endpoint.provider;
        let host = Host::none();
        let images = inner.images(&host, request).await?;
        let mut body = inner.dialect.body(request, &images);
        let cache = inner.dialect.kept_cache();
        let Some(cache) = cache.filter(|cache| cache.only_read(&mut body)) else {
            let why = "this request cannot be sent for the cache alone";
            return Err(llm_port_error(&invalid(name, why)));
        };
        let response = inner.post(&host, &mut body, false).await?;
        let answer = read_head(response, REFUSAL_LIMIT)
            .await
            .map_err(|error| llm_port_error(&transport_error(name, &error)))?;
        let answer = serde_json::from_slice(&answer)
            .map_err(|error| llm_port_error(&invalid(name, &error.to_string())))?;
        Ok(cache.usage(&answer))
    }

    /// The whole reply of a streamed request: one code path for both, and a long reply does not
    /// run into the time limit providers set on an answer that is not streamed.
    async fn complete(
        &self,
        host: &Host,
        request: LLMRequest,
        schema: Option<Map<String, Value>>,
    ) -> Result<LLMResponse, PortError> {
        let structured = schema.is_some();
        let mut stream = self.open(request, schema);
        let mut text = String::new();
        let mut usage = Map::new();
        let mut finish = FinishReason::Stop;
        while let Some(delta) = stream.step_to_delta(host).await? {
            match delta.kind {
                Kind::Text => text.push_str(delta.content.as_deref().unwrap_or_default()),
                Kind::Usage => usage = delta.usage.unwrap_or_default(),
                Kind::Finish => finish = delta.finish_reason.unwrap_or(finish),
                _ => {}
            }
        }
        if structured {
            let Some(object) = json_object_in(&text) else {
                let mut verdict = ProviderFailure::new(
                    Failure::FormatError,
                    false,
                    "the reply holds no JSON object",
                );
                verdict.should_fallback = true;
                return Err(llm_port_error(&LlmError::new(
                    LlmErrorKind::Provider,
                    format!(
                        "{}: the structured reply holds no JSON object",
                        self.inner.endpoint.provider
                    ),
                    None,
                    Some(verdict),
                )));
            };
            text = object;
        }
        Ok(LLMResponse {
            message: Message::new(
                MessageRole::Assistant,
                vec![ContentBlock::Text(TextBlock::new(text))],
            ),
            stop_reason: if finish == FinishReason::Length {
                StopReason::MaxTokens
            } else {
                StopReason::EndTurn
            },
            usage: response_usage(&usage),
        })
    }
}

fn response_usage(usage: &Map<String, Value>) -> LLMResponseUsage {
    let count = |key: &str| usage.get(key).and_then(Value::as_i64);
    LLMResponseUsage {
        input_tokens: count("input_tokens").unwrap_or(0),
        output_tokens: count("output_tokens").unwrap_or(0),
        cache_read_tokens: count("cache_read_tokens").unwrap_or(0),
        cache_read_input_tokens: count("cache_read_input_tokens"),
        cache_creation_input_tokens: count("cache_creation_input_tokens"),
        response_cost_usd: usage.get("cost_usd").and_then(Value::as_f64),
        ..LLMResponseUsage::default()
    }
}

/// The JSON object a structured reply is, or holds between its first and last brace.
fn json_object_in(text: &str) -> Option<String> {
    let body = text.get(text.find('{')?..=text.rfind('}')?)?;
    let object: Map<String, Value> = serde_json::from_str(body).ok()?;
    serde_json::to_string(&object).ok()
}

impl LlmProvider for Native {
    fn stream_with_tools<'a>(
        &'a self,
        _cx: &CallCx,
        request: LLMRequest,
    ) -> PortFuture<'a, ProviderStream> {
        let stream: ProviderStream = Box::new(self.open(request, None));
        ready(Ok(stream))
    }

    fn complete_structured<'a>(
        &'a self,
        cx: &CallCx,
        request: LLMRequest,
        response_schema: Map<String, Value>,
    ) -> PortFuture<'a, LLMResponse> {
        host::run(Some(Arc::clone(cx.scope())), move |host| async move {
            self.complete(&host, request, Some(response_schema)).await
        })
    }

    fn complete_text<'a>(
        &'a self,
        cx: &CallCx,
        request: LLMRequest,
    ) -> PortFuture<'a, LLMResponse> {
        host::run(Some(Arc::clone(cx.scope())), move |host| async move {
            self.complete(&host, request, None).await
        })
    }

    fn count_tokens(
        &self,
        _cx: &CallCx,
        text: &str,
        _model: Option<&str>,
    ) -> Result<i64, PortError> {
        Ok(self.inner.count(text))
    }

    fn vision(&self) -> Option<&dyn VisionCapability> {
        Some(self)
    }
}

impl VisionCapability for Native {
    fn vision_support(
        &self,
        _cx: &CallCx,
        _model: Option<&str>,
    ) -> Result<VisionSupport, PortError> {
        Ok(VisionSupport {
            images: self.inner.takes_images,
            tool_result_images: self.inner.takes_images,
            native_tool_result_images: self.inner.takes_images,
            max_images: None,
        })
    }
}

impl Inner {
    fn count(&self, text: &str) -> i64 {
        if text.is_empty() {
            0
        } else {
            estimate_tokens(text, &self.constants).max(1)
        }
    }

    /// Every image the request refers to. One that cannot be loaded is left out, and the dialect
    /// says so in its place: an unreadable attachment must not end the session.
    async fn images(&self, host: &Host, request: &LLMRequest) -> Result<Images, PortError> {
        let mut images = Images::new();
        if !self.takes_images {
            return Ok(images);
        }
        let references = request.messages.iter().flat_map(|message| {
            let shown = message_image_refs(message)
                .into_iter()
                .map(|image| image.blob_ref);
            let returned = message_tool_images(message)
                .into_iter()
                .filter(|image| image.data.is_none())
                .filter_map(|image| image.blob_ref);
            shown.chain(returned).collect::<Vec<_>>()
        });
        for reference in references {
            if images.contains_key(&reference) {
                continue;
            }
            match host
                .call((self.load_image)(host.clone(), reference.clone()))
                .await
            {
                Ok((data, media_type)) => {
                    images.insert(reference, (media_type, STANDARD.encode(data)));
                }
                Err(error @ (PortError::Cancelled(_) | PortError::Base(_))) => return Err(error),
                Err(error) => tracing::warn!("image {reference} could not be loaded: {error}"),
            }
        }
        Ok(images)
    }

    /// Sends `body` and gives back the answer whose beginning says that it was taken.
    async fn post(
        &self,
        host: &Host,
        body: &mut Map<String, Value>,
        constrained: bool,
    ) -> Result<reqwest::Response, PortError> {
        let name = &self.endpoint.provider;
        let mut headers = vec![("content-type".to_owned(), "application/json".to_owned())];
        headers.extend(self.dialect.headers(body));
        headers.extend(self.endpoint.headers.iter().cloned());
        if let Some(key) = self.endpoint.live_key.as_ref().and_then(|key| key()) {
            headers.retain(|(name, _)| name != "authorization");
            headers.push(("authorization".to_owned(), format!("Bearer {key}")));
        }
        let headers =
            request_header_map(&headers).map_err(|error| llm_port_error(&invalid(name, &error)))?;
        let url = format!(
            "{}{}",
            self.endpoint.base_url.trim_end_matches('/'),
            self.dialect.path()
        );
        loop {
            let payload = serde_json::to_vec(body)
                .map_err(|error| llm_port_error(&invalid(name, &error.to_string())))?;
            let request = with_headers(self.endpoint.client.post(&url), &headers).body(payload);
            let response = host
                .guarded(request.send())
                .await?
                .map_err(|error| llm_port_error(&transport_error(name, &error)))?;
            let status = i64::from(response.status().as_u16());
            if status < 300 {
                return Ok(response);
            }
            let headers = header_map(response.headers());
            let text = host
                .guarded(read_head(response, REFUSAL_LIMIT))
                .await?
                .unwrap_or_default();
            let text = String::from_utf8_lossy(&text);
            if status == 400 && self.dialect.relent(body, &text) {
                continue;
            }
            return Err(llm_port_error(&refusal(
                name,
                status,
                &text,
                &headers,
                constrained,
            )));
        }
    }
}

enum Phase {
    Fresh,
    Reading(reqwest::Response),
    Done,
}

/// One streamed reply. Lazy: nothing is sent before the first item is asked for, so a request can
/// still be given up for free.
struct NativeStream {
    inner: Arc<Inner>,
    request: LLMRequest,
    schema: Option<Map<String, Value>>,
    reader: Box<dyn Reader>,
    phase: Phase,
    queue: VecDeque<ProviderDelta>,
    events: Events,
    /// What the model wrote, to size a reply that was cut before its usage came.
    written: String,
}

impl NativeStream {
    async fn step_to_delta(&mut self, host: &Host) -> Result<Option<ProviderDelta>, PortError> {
        loop {
            if let Some(delta) = self.queue.pop_front() {
                return Ok(Some(delta));
            }
            let outcome = match std::mem::replace(&mut self.phase, Phase::Done) {
                Phase::Fresh => self.send(host).await,
                Phase::Reading(response) => self.read(host, response).await,
                Phase::Done => return Ok(None),
            };
            // `phase` stays `Done` when this fails: the stream is over and its response dropped.
            self.phase = outcome?;
        }
    }

    async fn send(&mut self, host: &Host) -> Result<Phase, PortError> {
        let inner = &self.inner;
        let images = inner.images(host, &self.request).await?;
        let mut body = inner.dialect.body(&self.request, &images);
        if let Some(schema) = &self.schema {
            inner.dialect.constrain(&mut body, schema);
        }
        let response = inner.post(host, &mut body, self.schema.is_some()).await?;
        Ok(Phase::Reading(response))
    }

    async fn read(
        &mut self,
        host: &Host,
        mut response: reqwest::Response,
    ) -> Result<Phase, PortError> {
        let inner = Arc::clone(&self.inner);
        let name = &inner.endpoint.provider;
        while let Some(event) = self.events.next() {
            match event {
                Event::Comment => self.queue.push_back(ProviderDelta::new(Kind::Progress)),
                Event::Data(data) => {
                    let Ok(Value::Object(event)) = serde_json::from_str(&data) else {
                        // `[DONE]` at servers that copy chat completions, or a line of noise.
                        continue;
                    };
                    let deltas = self
                        .reader
                        .event(&event)
                        .map_err(|error| llm_port_error(&stream_failure(name, error)))?;
                    for delta in deltas {
                        self.note(&delta);
                        self.queue.push_back(delta);
                    }
                }
            }
            if self.reader.finished() {
                self.queue.extend(self.reader.finish());
                tokio::spawn(tokio::time::timeout(DRAIN, async move {
                    while let Ok(Some(_)) = response.chunk().await {}
                }));
                return Ok(Phase::Done);
            }
            if !self.queue.is_empty() {
                return Ok(Phase::Reading(response));
            }
        }
        match host.guarded(response.chunk()).await? {
            Ok(Some(chunk)) => {
                self.events.push(&chunk);
                if self.events.pending() > EVENT_LIMIT {
                    return Err(llm_port_error(&invalid(
                        name,
                        &format!("an event of the stream passed {EVENT_LIMIT} bytes"),
                    )));
                }
                Ok(Phase::Reading(response))
            }
            Ok(None) => Err(llm_port_error(&cut(name, "it closed the connection"))),
            Err(error) => Err(llm_port_error(&cut(
                name,
                &transport_error(name, &error).message,
            ))),
        }
    }

    fn note(&mut self, delta: &ProviderDelta) {
        let piece = match delta.kind {
            Kind::Text | Kind::Thinking => delta.content.as_deref(),
            Kind::ToolUseInput => delta.tool_input_delta.as_deref(),
            _ => None,
        };
        self.written.push_str(piece.unwrap_or_default());
    }

    /// The usage of a reply the loop cut, whose own count never came: the prompt as the provider
    /// counted it when it says so up front (Anthropic does), what was written by estimate.
    fn cut_usage(&self) -> Option<Map<String, Value>> {
        if self.written.is_empty() {
            return None;
        }
        let mut usage = self.reader.usage().unwrap_or_else(|| {
            let prompt: i64 = self
                .request
                .messages
                .iter()
                .map(|message| {
                    let blocks = serde_json::to_string(&message.content_blocks);
                    self.inner.count(&blocks.unwrap_or_default())
                })
                .sum();
            usage_map(prompt, 0, 0, 0, 0)
        });
        let input = usage
            .get("input_tokens")
            .and_then(Value::as_i64)
            .unwrap_or(0);
        let output = self.inner.count(&self.written);
        usage.insert("output_tokens".into(), json!(output));
        usage.insert("total_tokens".into(), json!(input + output));
        Some(usage)
    }
}

impl PortStream<StreamItem> for NativeStream {
    fn next<'a>(&'a mut self, cx: &CallCx) -> PortFuture<'a, Option<StreamItem>> {
        host::run(Some(Arc::clone(cx.scope())), move |host| async move {
            Ok(self.step_to_delta(&host).await?.map(StreamItem::Delta))
        })
    }

    fn aclose<'a>(&'a mut self, _cx: &CallCx) -> PortFuture<'a, ()> {
        self.phase = Phase::Done;
        self.queue.clear();
        ready(Ok(()))
    }

    fn aclose_cut<'a>(
        &'a mut self,
        cx: &CallCx,
        notice: &'a mut StreamCutNotice,
    ) -> PortFuture<'a, ()> {
        // A reply read to its end has told its usage already.
        if matches!(self.phase, Phase::Reading(_))
            && let Some(usage) = self.cut_usage()
        {
            notice.usage = Some(usage);
            notice.estimated = true;
        }
        self.aclose(cx)
    }
}

/// A usage map as the loop reads it; `input` is the whole prompt.
pub(crate) fn usage_map(
    input: i64,
    output: i64,
    cache_read: i64,
    cache_write: i64,
    reasoning: i64,
) -> Map<String, Value> {
    let mut usage = Map::new();
    for (key, count) in [
        ("input_tokens", input),
        ("output_tokens", output),
        ("cache_read_tokens", cache_read),
        ("cache_read_input_tokens", cache_read),
        ("cache_creation_input_tokens", cache_write),
        ("reasoning_tokens", reasoning),
        ("total_tokens", input + output),
    ] {
        usage.insert(key.to_owned(), json!(count));
    }
    usage
}

/// The last two deltas of a reply.
pub(crate) fn closing(
    usage: Map<String, Value>,
    finish: FinishReason,
    reasoning_items: Option<Vec<Map<String, Value>>>,
) -> [ProviderDelta; 2] {
    let mut counted = ProviderDelta::new(Kind::Usage);
    counted.usage = Some(usage);
    let mut finished = ProviderDelta::new(Kind::Finish);
    finished.finish_reason = Some(finish);
    finished.reasoning_items = reasoning_items;
    [counted, finished]
}

/// A tool call being streamed: its arguments come in pieces that are no JSON until the last one.
pub(crate) struct OpenCall {
    pub id: String,
    pub name: String,
    pub arguments: String,
}

impl OpenCall {
    pub fn start(&self) -> ProviderDelta {
        let mut delta = ProviderDelta::new(Kind::ToolUseStart);
        delta.tool_call_id = Some(self.id.clone());
        delta.tool_name = Some(self.name.clone());
        delta
    }

    pub fn push(&mut self, piece: &str) -> Option<ProviderDelta> {
        if piece.is_empty() {
            return None;
        }
        self.arguments.push_str(piece);
        let mut delta = ProviderDelta::new(Kind::ToolUseInput);
        delta.tool_call_id = Some(self.id.clone());
        delta.tool_input_delta = Some(piece.to_owned());
        Some(delta)
    }

    /// The arguments, when they are the JSON object they should be.
    fn parsed(&self) -> Option<Map<String, Value>> {
        if self.arguments.trim().is_empty() {
            return Some(Map::new());
        }
        serde_json::from_str(&self.arguments).ok()
    }

    pub fn is_whole(&self) -> bool {
        self.parsed().is_some()
    }

    /// `capped` says the reply ran into its output limit. Arguments that are not whole are flagged
    /// and never guessed at: a file written from half a tool call is worse than a call made again.
    pub fn stop(&self, capped: bool) -> ProviderDelta {
        let parsed = self.parsed();
        let mut delta = ProviderDelta::new(Kind::ToolUseStop);
        delta.tool_call_id = Some(self.id.clone());
        delta.tool_name = Some(self.name.clone());
        delta.is_block_end = true;
        delta.args_partial_truncated = parsed.is_none();
        delta.truncated_by_output_cap = parsed.is_none() && capped;
        delta.tool_input_final = Some(parsed.unwrap_or_default());
        delta
    }
}

pub(crate) fn encode(data: &[u8]) -> String {
    STANDARD.encode(data)
}

pub(crate) fn content_delta(kind: Kind, content: &str) -> Option<ProviderDelta> {
    (!content.is_empty()).then(|| {
        let mut delta = ProviderDelta::new(kind);
        delta.content = Some(content.to_owned());
        delta
    })
}

/// The refusal of a request by the provider's own safety rules.
pub(crate) fn declined(provider: &str, why: &str) -> LlmError {
    LlmError::new(
        LlmErrorKind::Provider,
        format!("{provider}: the model declined this request{why}"),
        None,
        Some(ProviderFailure::new(
            Failure::ProviderPolicyBlocked,
            false,
            format!("the model declined this request{why}"),
        )),
    )
}

fn invalid(provider: &str, detail: &str) -> LlmError {
    LlmError::new(
        LlmErrorKind::Provider,
        format!("{provider}: {detail}"),
        None,
        Some(ProviderFailure::new(Failure::FormatError, false, detail)),
    )
}

fn cut(provider: &str, detail: &str) -> LlmError {
    LlmError::new(
        LlmErrorKind::Provider,
        format!("{provider}: the reply was cut off before its end: {detail}"),
        None,
        Some(ProviderFailure::new(
            Failure::Connection,
            true,
            "the reply was cut off before its end",
        )),
    )
}

fn stream_failure(provider: &str, error: StreamError) -> LlmError {
    match error {
        StreamError::Refused(error) => error,
        StreamError::Reported { status, error } => refusal(
            provider,
            status,
            &json!({ "error": error }).to_string(),
            &BTreeMap::new(),
            false,
        ),
    }
}

/// `protocore-openai`'s reading of a refusal, and what it cannot know of these APIs: a spending
/// limit that answers as a rate limit, and the provider's own word on whether to retry.
fn refusal(
    provider: &str,
    status: i64,
    text: &str,
    headers: &BTreeMap<String, String>,
    constrained: bool,
) -> LlmError {
    let mut error = error_for_response(provider, status, text, headers, constrained);
    if let Some(verdict) = &mut error.classified {
        if is_spent(text) {
            verdict.reason = Failure::Billing;
            verdict.retryable = false;
        } else if let Some(word) = headers.get("x-should-retry") {
            verdict.retryable = word == "true";
        }
        error.retryable = verdict.retryable;
    }
    error
}

/// Whether the account is out of money or past a limit someone set: waiting does not help.
fn is_spent(text: &str) -> bool {
    [
        "enforced_spend_limit_reached",
        "credit_balance_exhausted",
        "spend_limit_exceeded",
        "organization_usage_limit_exceeded",
        "credit balance is too low",
    ]
    .iter()
    .any(|marker| text.contains(marker))
}

/// The events of a body. Lines end at `\n` alone (with an optional `\r`): a server may put a
/// Unicode line separator inside the JSON of one.
#[derive(Default)]
struct Events {
    buffer: Vec<u8>,
    /// Where the unread part of `buffer` starts.
    read: usize,
    data: Vec<u8>,
}

#[derive(Debug, PartialEq)]
enum Event {
    Data(String),
    Comment,
}

impl Events {
    fn push(&mut self, chunk: &[u8]) {
        self.buffer.drain(..self.read);
        self.read = 0;
        self.buffer.extend_from_slice(chunk);
    }

    fn pending(&self) -> usize {
        self.buffer.len() - self.read + self.data.len()
    }

    fn next(&mut self) -> Option<Event> {
        loop {
            let rest = &self.buffer[self.read..];
            let end = rest.iter().position(|byte| *byte == b'\n')?;
            let line = rest[..end].strip_suffix(b"\r").unwrap_or(&rest[..end]);
            let mut event = None;
            if line.is_empty() {
                if !self.data.is_empty() {
                    event = Some(Event::Data(
                        String::from_utf8_lossy(&self.data).into_owned(),
                    ));
                    self.data.clear();
                }
            } else if line.starts_with(b":") {
                event = Some(Event::Comment);
            } else if let Some(data) = line.strip_prefix(b"data:") {
                if !self.data.is_empty() {
                    self.data.push(b'\n');
                }
                self.data
                    .extend_from_slice(data.strip_prefix(b" ").unwrap_or(data));
            }
            self.read += end + 1;
            if event.is_some() {
                return event;
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn events_survive_any_split_of_the_bytes() {
        let body = "event: x\r\ndata: {\"a\":\"é\u{2028}\"}\r\n\r\n: ping\n\ndata: 1\ndata: 2\n\n";
        for size in 1..body.len() {
            let mut events = Events::default();
            let mut read = Vec::new();
            for chunk in body.as_bytes().chunks(size) {
                events.push(chunk);
                while let Some(event) = events.next() {
                    read.push(event);
                }
            }
            assert_eq!(
                read,
                [
                    Event::Data("{\"a\":\"é\u{2028}\"}".into()),
                    Event::Comment,
                    Event::Data("1\n2".into())
                ],
                "in pieces of {size}"
            );
        }
    }

    #[test]
    fn an_account_out_of_money_is_not_retried() {
        let body = r#"{"error":{"type":"rate_limit_error","message":"limit","details":{"error_code":"enforced_spend_limit_reached"}}}"#;
        let error = refusal("p", 429, body, &BTreeMap::new(), false);
        assert!(!error.retryable);
        let plain = refusal("p", 429, r#"{"error":{}}"#, &BTreeMap::new(), false);
        assert!(plain.retryable);
    }

    #[test]
    fn the_provider_says_whether_to_retry() {
        let headers = BTreeMap::from([("x-should-retry".to_owned(), "false".to_owned())]);
        assert!(!refusal("p", 529, "{}", &headers, false).retryable);
    }

    #[test]
    fn half_a_tool_call_is_never_completed() {
        let call = OpenCall {
            id: "c".into(),
            name: "Write".into(),
            arguments: r#"{"path": "a", "text": "ha"#.into(),
        };
        let stop = call.stop(true);
        assert!(stop.args_partial_truncated && stop.truncated_by_output_cap);
        assert_eq!(stop.tool_input_final, Some(Map::new()));
    }
}
