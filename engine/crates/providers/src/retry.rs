//! What stands between the loop and a wire: the request put in the model's own terms, and retries.
//!
//! A request is sent again only while nothing of its reply was handed over. Once a word was, the
//! loop owns the half-written message and decides; it is told that the reply was cut.

use std::sync::Arc;
use std::time::Duration;

use futures::future::BoxFuture;
use protocore::contracts::llm::{
    FinishReason, LLMObservabilityContext, LLMRequest, LLMResponse, LlmError, LlmErrorKind,
    ProviderDelta, ProviderDeltaKind as Kind, ProviderFailureReason as Failure, StreamCutNotice,
};
use protocore::ports::drive::{CallCx, PortStream};
use protocore::ports::llm::{LlmProvider, ProviderStream, StreamItem, VisionCapability};
use protocore::ports::{PortError, PortFuture, ready};
use protocore_openai::host::{self, Host};
use protocore_openai::provider::{llm_error_of, llm_port_error};
use protocore_openai::util::truthy;
use protocore_openai::wire::ImageLoader;
use serde_json::{Map, Value, json};
use tokio::time::Instant;

use crate::price::TokenUsage;
use crate::problem::{ProviderProblem, Reason};
use crate::responses::PLAN_USED_UP;
use crate::wire::{Native, declined};

/// How often the loop hears from a request that waits for its next attempt. Its watchdog takes
/// silence for a dead stream.
const SIGN_OF_LIFE: Duration = Duration::from_secs(5);

/// When a request the provider did not take is sent again.
#[derive(Clone, Copy, Debug)]
pub struct Retries {
    /// How many times one request is sent at most, the first included.
    pub attempts: u32,
    /// The wait before the second attempt; each later one doubles it.
    pub first_wait: Duration,
    /// The longest wait between two attempts.
    pub longest_wait: Duration,
    /// A provider that asks for a longer wait than this gets its way at once: the request fails,
    /// and a person decides.
    pub patience: Duration,
}

impl Default for Retries {
    fn default() -> Self {
        Self {
            attempts: 8,
            first_wait: Duration::from_secs(1),
            longest_wait: Duration::from_secs(30),
            patience: Duration::from_secs(90),
        }
    }
}

impl Retries {
    /// Half of the wait is left to chance, so that the sessions of one machine, refused together,
    /// do not come back together.
    pub(crate) fn wait(&self, attempt: u32, asked: Option<Duration>) -> Duration {
        let doubled = self
            .first_wait
            .saturating_mul(1 << attempt.saturating_sub(1).min(16))
            .min(self.longest_wait);
        let chance = (uuid::Uuid::new_v4().as_u128() % 1_000) as f64 / 1_000.0;
        let wait = doubled.mul_f64(0.5 + chance / 2.0);
        asked.map_or(wait, |asked| asked + wait.min(asked / 10))
    }
}

/// A request that is about to be sent again.
#[derive(Clone, Debug)]
pub struct Retry {
    /// The attempt that failed, from 1.
    pub attempt: u32,
    /// The most attempts there will be.
    pub max: u32,
    /// How long until the next one.
    pub wait: Duration,
    /// Why this one failed.
    pub problem: ProviderProblem,
}

/// What the engine hears of its requests besides their replies.
#[derive(Clone, Default)]
pub struct Callbacks {
    /// Before the wait of every retry.
    pub on_retry: Option<Arc<dyn Fn(Retry) + Send + Sync>>,
    /// Once for every request that cost something, with what the loop's own usage leaves out: the
    /// price the provider reported and the cache writes that are kept for longer.
    pub on_usage: Option<Arc<dyn Fn(TokenUsage) + Send + Sync>>,
    /// A failure handed to the loop, which may still try again by itself.
    pub on_failure: Option<Arc<dyn Fn(ProviderProblem) + Send + Sync>>,
    /// Reads an image by the reference its message holds. `data:` URLs need none.
    pub load_image: Option<ImageLoader>,
}

/// A provider's prompt cache that can be kept by reading it.
pub trait PromptCache: Send + Sync {
    /// How long an entry lives after the start of the last request that used it.
    fn lifetime(&self) -> Duration;
    /// Has the provider read the prompt of `request`, as it was sent before, and answer nothing. It
    /// is tried once, and no callback hears of it: what it used is in the answer alone.
    fn refresh(&self, request: LLMRequest) -> BoxFuture<'_, Result<TokenUsage, ProviderProblem>>;
}

/// The cache behind a model: a request for it is prepared as every other one is, since a different
/// effort or model name would be another entry.
struct Kept {
    guard: Arc<Guard>,
    native: Native,
    lifetime: Duration,
}

impl PromptCache for Kept {
    fn lifetime(&self) -> Duration {
        self.lifetime
    }

    fn refresh(
        &self,
        mut request: LLMRequest,
    ) -> BoxFuture<'_, Result<TokenUsage, ProviderProblem>> {
        self.guard.prepare(&mut request);
        Box::pin(async move {
            let provider = self.guard.provider.as_str();
            match self.native.refresh(&request).await {
                Ok(usage) => Ok(TokenUsage::from_map(&usage)),
                Err(error) => Err(match llm_error_of(&error) {
                    Some(known) => ProviderProblem::from_llm(provider, known),
                    None => {
                        let message = error.raised().to_string();
                        ProviderProblem::new(Reason::Internal, provider, message)
                    }
                }),
            }
        })
    }
}

/// A model behind its wire.
pub(crate) struct Guarded {
    inner: Arc<Guard>,
}

pub(crate) struct Guard {
    pub llm: Arc<dyn LlmProvider>,
    pub provider: String,
    /// The provider's own name for the model.
    pub model: String,
    pub session_key: String,
    pub max_output_tokens: i64,
    pub efforts: Vec<String>,
    pub default_effort: Option<String>,
    /// Whether the model can be told not to think without an effort `none`, as Claude can. Others
    /// behind the same API refuse that, MiniMax's among them.
    pub wire_turns_thinking_off: bool,
    pub retries: Retries,
    pub callbacks: Callbacks,
}

impl Guarded {
    pub fn new(guard: Guard) -> Self {
        Self {
            inner: Arc::new(guard),
        }
    }

    /// The cache of `native`, the wire behind this, when it can be kept.
    pub fn cache(&self, native: Native) -> Option<Arc<dyn PromptCache>> {
        let lifetime = native.cache_lifetime()?;
        Some(Arc::new(Kept {
            guard: Arc::clone(&self.inner),
            native,
            lifetime,
        }))
    }
}

const LEVELS: [&str; 7] = ["none", "minimal", "low", "medium", "high", "xhigh", "max"];

fn rank(effort: &str) -> Option<usize> {
    LEVELS.iter().position(|level| *level == effort)
}

/// The level of `efforts` nearest to `wanted`, the higher of two equally near. `none` is never the
/// answer to a level: whoever asked for thinking gets some.
pub(crate) fn nearest_effort<'a>(efforts: &'a [String], wanted: &str) -> Option<&'a str> {
    if let Some(same) = efforts.iter().find(|effort| *effort == wanted) {
        return Some(same);
    }
    let wanted = rank(wanted)?;
    efforts
        .iter()
        .filter(|effort| *effort != "none")
        .filter_map(|effort| Some((rank(effort)?, effort.as_str())))
        .min_by_key(|(level, _)| (level.abs_diff(wanted), std::cmp::Reverse(*level)))
        .map(|(_, effort)| effort)
}

impl Guard {
    fn prepare(&self, request: &mut LLMRequest) {
        request.model.clone_from(&self.model);
        request.max_tokens = if request.max_tokens > 0 {
            request.max_tokens.min(self.max_output_tokens)
        } else {
            self.max_output_tokens
        };
        let context = request
            .observability
            .get_or_insert_with(LLMObservabilityContext::default);
        if context.cache_key.is_none() {
            context.cache_key = Some(self.session_key.clone());
        }
        let extra = &mut request.extra;
        if self.efforts.is_empty() {
            extra.remove("reasoning_effort");
            if !self.wire_turns_thinking_off {
                // The loop says "no thinking" of a model without levels. Some think whatever is asked,
                // and refuse to be told otherwise; what nobody chose is left to the provider.
                extra.remove("enable_thinking");
            }
            return;
        }
        // Models that reason refuse a temperature or pass over it.
        request.temperature = None;
        let wanted = extra
            .get("reasoning_effort")
            .and_then(Value::as_str)
            .or(self.default_effort.as_deref())
            .map(str::to_owned);
        let off = extra
            .get("enable_thinking")
            .is_some_and(|flag| !flag.is_null() && !truthy(flag))
            || matches!(wanted.as_deref(), Some("none" | "off"));
        let has_none = self.efforts.iter().any(|effort| effort == "none");
        let (thinks, effort) = if !off {
            let effort = wanted.and_then(|wanted| nearest_effort(&self.efforts, &wanted));
            (true, effort)
        } else if has_none || self.wire_turns_thinking_off {
            (false, has_none.then_some("none"))
        } else {
            (true, nearest_effort(&self.efforts, "minimal"))
        };
        extra.insert("enable_thinking".into(), json!(thinks));
        match effort {
            Some(effort) => extra.insert("reasoning_effort".into(), json!(effort)),
            None => extra.remove("reasoning_effort"),
        };
    }

    /// After a failed attempt: the wait before the next one, or the error to end with.
    fn after(&self, error: PortError, attempt: u32, heard: bool) -> Result<Duration, PortError> {
        let Some(known) = llm_error_of(&error) else {
            // A cancellation, or something of the host's that broke.
            return Err(error);
        };
        let mut known = known.clone();
        read_again(&mut known);
        let problem = ProviderProblem::from_llm(&self.provider, &known);
        if known.retryable && !heard && known.kind != LlmErrorKind::ContextWindowExceeded {
            let asked = problem.retry_after;
            let wait = self.retries.wait(attempt, asked);
            if attempt < self.retries.attempts && asked.unwrap_or_default() <= self.retries.patience
            {
                if let Some(tell) = &self.callbacks.on_retry {
                    tell(Retry {
                        attempt,
                        max: self.retries.attempts,
                        wait,
                        problem,
                    });
                }
                return Ok(wait);
            }
            // The loop retries too what it is told can be. This was tried enough.
            known.retryable = false;
            if let Some(verdict) = &mut known.classified {
                verdict.retryable = false;
            }
        }
        Err(self.failed(&known))
    }

    fn failed(&self, error: &LlmError) -> PortError {
        if let Some(tell) = &self.callbacks.on_failure {
            tell(ProviderProblem::from_llm(&self.provider, error));
        }
        llm_port_error(error)
    }

    fn used(&self, usage: &Map<String, Value>) {
        if let Some(tell) = &self.callbacks.on_usage {
            tell(TokenUsage::from_map(usage));
        }
    }

    /// The whole reply of a request, its attempts made here.
    async fn complete(
        &self,
        cx: &CallCx,
        host: &Host,
        mut request: LLMRequest,
        schema: Option<Map<String, Value>>,
    ) -> Result<LLMResponse, PortError> {
        self.prepare(&mut request);
        let mut attempt = 1;
        loop {
            let call = match &schema {
                Some(schema) => self
                    .llm
                    .complete_structured(cx, request.clone(), schema.clone()),
                None => self.llm.complete_text(cx, request.clone()),
            };
            match host.call(call).await {
                Ok(response) => {
                    let usage = serde_json::to_value(&response.usage).unwrap_or_default();
                    if let Value::Object(mut usage) = usage {
                        if let Some(cost) = response.usage.response_cost_usd {
                            usage.insert("cost_usd".into(), json!(cost));
                        }
                        self.used(&usage);
                    }
                    return Ok(response);
                }
                Err(error) => {
                    let wait = self.after(error, attempt, false)?;
                    host.guarded(tokio::time::sleep(wait)).await?;
                    attempt += 1;
                }
            }
        }
    }
}

/// All that OpenRouter's message says when the host behind it refused. A limit of its own it names.
const UPSTREAM: &str = "Provider returned error";

/// Some providers answer a wrong key as a malformed request, and a plan that is used up as too many
/// requests for the moment.
pub(crate) fn read_again(error: &mut LlmError) {
    if error.message.contains(PLAN_USED_UP) {
        error.retryable = false;
        error.message = "the ChatGPT plan gives no more for now; \
                         see https://chatgpt.com/settings/usage"
            .to_owned();
        if let Some(verdict) = &mut error.classified {
            verdict.retryable = false;
        }
    }
    if error.kind == LlmErrorKind::RateLimit && error.message.contains(UPSTREAM) {
        error.message = error.message.replace(
            UPSTREAM,
            "the model's host takes no more requests for the moment; \
             try again in a minute, or choose another model with /model",
        );
    }
    if error.message.contains("does not yet include access") {
        // Z.AI answers 429 for a model the plan does not have: no wait changes that.
        error.retryable = false;
        if let Some(verdict) = &mut error.classified {
            verdict.retryable = false;
        }
    }
    if let Some(verdict) = &mut error.classified
        && verdict.reason == Failure::FormatError
        && verdict.provider_message.to_lowercase().contains("api key")
    {
        verdict.reason = Failure::Auth;
    }
}

impl LlmProvider for Guarded {
    fn stream_with_tools<'a>(
        &'a self,
        cx: &CallCx,
        mut request: LLMRequest,
    ) -> PortFuture<'a, ProviderStream> {
        self.inner.prepare(&mut request);
        let stream: ProviderStream = Box::new(GuardedStream {
            guard: Arc::clone(&self.inner),
            cx: cx.fork(),
            request,
            stream: None,
            attempt: 1,
            heard: false,
            send_at: None,
            done: false,
        });
        ready(Ok(stream))
    }

    fn complete_structured<'a>(
        &'a self,
        cx: &CallCx,
        request: LLMRequest,
        response_schema: Map<String, Value>,
    ) -> PortFuture<'a, LLMResponse> {
        let cx = cx.fork();
        host::run(Some(Arc::clone(cx.scope())), move |host| async move {
            self.inner
                .complete(&cx, &host, request, Some(response_schema))
                .await
        })
    }

    fn complete_text<'a>(
        &'a self,
        cx: &CallCx,
        request: LLMRequest,
    ) -> PortFuture<'a, LLMResponse> {
        let cx = cx.fork();
        host::run(Some(Arc::clone(cx.scope())), move |host| async move {
            self.inner.complete(&cx, &host, request, None).await
        })
    }

    fn count_tokens(&self, cx: &CallCx, text: &str, model: Option<&str>) -> Result<i64, PortError> {
        self.inner.llm.count_tokens(cx, text, model)
    }

    fn vision(&self) -> Option<&dyn VisionCapability> {
        self.inner.llm.vision()
    }
}

struct GuardedStream {
    guard: Arc<Guard>,
    /// The witness the attempts are made with: the one of a `next` lives only for its call.
    cx: CallCx,
    request: LLMRequest,
    /// The attempt being read.
    stream: Option<ProviderStream>,
    attempt: u32,
    /// Whether the loop was given any of the reply.
    heard: bool,
    /// When the next attempt is due.
    send_at: Option<Instant>,
    done: bool,
}

impl GuardedStream {
    async fn next_item(&mut self, host: &Host) -> Result<Option<StreamItem>, PortError> {
        loop {
            if self.done {
                return Ok(None);
            }
            if let Some(due) = self.send_at {
                let left = due.saturating_duration_since(Instant::now());
                host.guarded(tokio::time::sleep(left.min(SIGN_OF_LIFE)))
                    .await?;
                if left > SIGN_OF_LIFE {
                    return Ok(Some(StreamItem::Delta(ProviderDelta::new(Kind::Progress))));
                }
                self.send_at = None;
            }
            let stream = match &mut self.stream {
                Some(stream) => stream,
                none => none.insert(
                    host.call(
                        self.guard
                            .llm
                            .stream_with_tools(&self.cx, self.request.clone()),
                    )
                    .await?,
                ),
            };
            match host.call(stream.next(&self.cx)).await {
                Ok(Some(StreamItem::Delta(delta))) => {
                    if let Some(usage) = &delta.usage {
                        self.guard.used(usage);
                    }
                    if delta.finish_reason == Some(FinishReason::ContentFilter) {
                        // The loop has no words for it; the person should be given some.
                        self.done = true;
                        let error = declined(&self.guard.provider, " (content filter)");
                        return Err(self.guard.failed(&error));
                    }
                    self.heard |= delta.kind != Kind::Progress;
                    return Ok(Some(StreamItem::Delta(delta)));
                }
                Ok(item) => {
                    self.done = item.is_none();
                    return Ok(item);
                }
                Err(error) => {
                    self.stream = None;
                    match self.guard.after(error, self.attempt, self.heard) {
                        Ok(wait) => {
                            self.attempt += 1;
                            self.send_at = Some(Instant::now() + wait);
                        }
                        Err(error) => {
                            self.done = true;
                            return Err(error);
                        }
                    }
                }
            }
        }
    }
}

impl PortStream<StreamItem> for GuardedStream {
    fn next<'a>(&'a mut self, cx: &CallCx) -> PortFuture<'a, Option<StreamItem>> {
        host::run(Some(Arc::clone(cx.scope())), move |host| async move {
            self.next_item(&host).await
        })
    }

    fn aclose<'a>(&'a mut self, cx: &CallCx) -> PortFuture<'a, ()> {
        self.done = true;
        match &mut self.stream {
            Some(stream) => stream.aclose(cx),
            None => ready(Ok(())),
        }
    }

    fn aclose_cut<'a>(
        &'a mut self,
        cx: &CallCx,
        notice: &'a mut StreamCutNotice,
    ) -> PortFuture<'a, ()> {
        self.done = true;
        host::run(Some(Arc::clone(cx.scope())), move |host| async move {
            if let Some(stream) = &mut self.stream {
                host.call(stream.aclose_cut(&self.cx, notice)).await?;
                if let Some(usage) = &notice.usage {
                    self.guard.used(usage);
                }
            }
            Ok(())
        })
    }
}

/// The problem of a request that cannot be sent for want of a key.
pub(crate) fn no_key(provider: &str, label: &str, env: &[String]) -> ProviderProblem {
    let how = match env.first() {
        Some(name) => format!("; give one or set {name}"),
        None => String::new(),
    };
    ProviderProblem::new(
        Reason::Unauthorized,
        provider,
        format!("{label} has no API key{how}"),
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    fn efforts(levels: &[&str]) -> Vec<String> {
        levels.iter().map(|level| (*level).to_owned()).collect()
    }

    #[test]
    fn a_level_the_model_lacks_is_the_nearest_it_has() {
        let deepseek = efforts(&["none", "low", "high", "max"]);
        for (wanted, sent) in [
            ("medium", "high"),
            ("minimal", "low"),
            ("xhigh", "max"),
            ("high", "high"),
        ] {
            assert_eq!(nearest_effort(&deepseek, wanted), Some(sent), "{wanted}");
        }
        assert_eq!(nearest_effort(&deepseek, "turbo"), None);
        assert_eq!(nearest_effort(&[], "low"), None);
    }

    #[test]
    fn the_wait_doubles_and_stays_under_the_longest() {
        let retries = Retries::default();
        for attempt in 1..40 {
            let wait = retries.wait(attempt, None);
            let full = Duration::from_secs(1 << (attempt - 1).min(5)).min(retries.longest_wait);
            assert!(
                wait >= full / 2 && wait <= full,
                "attempt {attempt}: {wait:?}"
            );
        }
        let asked = Duration::from_secs(20);
        let wait = retries.wait(1, Some(asked));
        assert!(wait >= asked && wait <= asked * 11 / 10);
    }
}
