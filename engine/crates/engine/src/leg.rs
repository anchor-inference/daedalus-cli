//! One drive of the core: from the history as it stands to the next point where something outside the
//! core must act.

use std::collections::HashMap;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex, OnceLock};
use std::time::{Duration, Instant};

use dae_providers::{NO_PAUSES, PromptCache, TokenUsage};
use protocore::contracts::llm::{
    LLMRequest, LLMResponse, LlmError, LlmErrorKind, ProviderDeltaKind, StreamCutNotice,
};
use protocore::contracts::types::{
    ContentBlock, Message, MessageRole, TextBlock, ToolDefinition, ToolResult, ToolResultBlock,
};
use protocore::ports::contract::ToolContext;
use protocore::ports::drive::{CallCx, DriveId, NativeDrive, PortStream};
use protocore::ports::llm::{LlmProvider, ProviderStream, StreamItem};
use protocore::ports::tools::{Tool, ToolRegistry as _};
use protocore::ports::{PortError, PortFuture, native};
use protocore::runtime::loop_strategies::llm_error_of;
use protocore::runtime::query_engine::snapshot::EngineSnapshot;
use protocore::runtime::query_engine::{EngineSeams, QueryEngine, QueryEngineConfig};
use protocore::runtime::tool_registry::{LexiconChoice, ToolRegistry};
use serde_json::{Map, Value, json};
use tokio::sync::Notify;
use tokio_util::sync::CancellationToken;

use crate::agent::{Agent, Choice, Finished};
use crate::compact;
use crate::host;
use crate::models::{self, Counted, Model, Opened};
use crate::protocol::{Problem, now_ms};
use crate::tools::dispatch;
use crate::tools::{self, Call, Hand, Outcome, call_tool, form};
use crate::trace::Trace;
use crate::transcript::{INTERRUPTED, interrupted, result_message, unanswered};
use crate::tuning;
use crate::usage::Spent;
use crate::warm::{self, Last};
use crate::weight;

/// A stream that says nothing for this long is dead. A model that thinks without showing it is
/// silent for minutes.
const SILENCE: Duration = Duration::from_secs(300);

/// Why the next request was not made, or came to nothing.
#[derive(Clone, Debug)]
pub enum Cut {
    /// Something waits to be put into the conversation, or the model was changed.
    Place,
    /// The conversation must be made smaller first.
    Room,
    /// The person asked for a summary, with this in focus.
    Summary(String),
    /// No further request may be made.
    Limit,
    /// A hook ended the turn.
    Halt,
    Fault(LlmError),
}

pub enum Ended {
    Done,
    Cut(Cut),
    Interrupted,
    /// The core itself gave up.
    Broken(Problem),
}

/// What the parts of a drive share.
struct Leg {
    agent: Arc<Agent>,
    model: Model,
    choice: Choice,
    counted: Counted,
    cache: Option<Arc<dyn PromptCache>>,
    /// The core's engine, for the history it builds. Taken out at the end: the engine holds the
    /// ports, and the ports hold this.
    engine: Mutex<Option<QueryEngine>>,
    /// Messages of the core's history that the conversation has.
    known: Mutex<usize>,
    cut: Mutex<Option<Cut>>,
    stop: Notify,
    /// Ends the running tools, with the reason their results give. The core's own cancellation does
    /// not reach a call that runs alone.
    halt: CancellationToken,
    halted: OnceLock<&'static str>,
    /// Results that are there before their message is: the core adds those of one reply together.
    results: Mutex<HashMap<String, ToolResultBlock>>,
    running: AtomicUsize,
}

impl Leg {
    /// Take over what the core added to the history.
    fn sync(&self) {
        let Some(engine) = self.engine.lock().unwrap().clone() else {
            return;
        };
        let history = engine.history();
        let mut known = self.known.lock().unwrap();
        for index in *known..history.len() {
            if let Some(message) = history.get_shared(index) {
                self.agent.stage.append(Arc::clone(message));
            }
        }
        *known = history.len().max(*known);
    }

    /// End the drive here. The core is never told why: its own recovery would rewrite the history.
    async fn cut<T>(&self, cut: Cut) -> T {
        *self.cut.lock().unwrap() = Some(cut);
        self.stop.notify_one();
        std::future::pending().await
    }

    fn gate(&self, request: &LLMRequest) -> Option<Cut> {
        if self.agent.halted.get().is_some() {
            return Some(Cut::Halt);
        }
        if let Some(cut) = self.agent.stage.waiting() {
            return Some(cut);
        }
        if self.agent.choice() != self.choice {
            return Some(Cut::Place);
        }
        let memory = self.agent.memory.lock().unwrap();
        let history = request
            .messages
            .iter()
            .filter(|m| m.role != MessageRole::System);
        let history: Vec<_> = history.cloned().collect();
        let used = weight::used(&memory, &self.agent.system, &request.tools, &history);
        if !self.agent.session.makes_room() {
            return None;
        }
        let window = self.model.context_window;
        let full = used > self.agent.session.compact_at(window);
        let half = used > (window as f64 * tuning::EVICT_ABOVE_SHARE) as i64;
        let room = full || half && compact::evictable(&history, window).is_some();
        (room && !memory.roomy).then_some(Cut::Room)
    }

    /// A request is about to go out: remember its shape.
    fn sending(&self, request: &LLMRequest) -> Sent {
        self.agent.latest.send_replace(None);
        let trace = Trace::of(request);
        let mut template = request.clone();
        template
            .messages
            .retain(|message| message.role == MessageRole::System);
        let mut memory = self.agent.memory.lock().unwrap();
        let cause = memory.cause.take();
        let before = memory.trace.clone();
        let miss = before
            .as_ref()
            .and_then(|before| trace.difference(before, cause));
        let messages = request.messages.len() - template.messages.len();
        memory.template = Some(template);
        Sent {
            trace,
            before,
            miss,
            messages,
            request: None,
            began: Instant::now(),
            whole: false,
        }
    }

    fn answered(&self, mut sent: Sent) {
        let tokens = match self.counted.take() {
            Some(tokens) => tokens,
            // A server that counts nothing was still asked.
            None if sent.whole => TokenUsage::default(),
            None => return,
        };
        if let (Some(request), Some(cache)) = (sent.request.take(), &self.cache) {
            let last = Last {
                request,
                choice: self.choice.clone(),
                model: self.model.clone(),
                cache: Arc::clone(cache),
                began: sent.began,
                tokens: tokens.clone(),
            };
            self.agent.latest.send_replace(Some(Arc::new(last)));
        }
        let used = tokens.prompt() + tokens.output;
        let miss = {
            let mut memory = self.agent.memory.lock().unwrap();
            let miss = sent
                .trace
                .counted(&tokens, sent.before.as_ref(), sent.miss.take());
            memory.trace = Some(sent.trace);
            // The reply itself will be the next message.
            memory.measured = (used > 0).then_some((used, sent.messages + 1));
            miss
        };
        let spent = Spent::new(
            &self.model,
            &tokens,
            sent.began.elapsed().as_millis() as i64,
            self.agent.stage.parent().is_none(),
        );
        self.agent
            .stage
            .spent(&spent, used, self.model.context_window, miss);
    }
}

struct LetGo<'a>(&'a Leg);

impl Drop for LetGo<'_> {
    fn drop(&mut self) {
        *self.0.engine.lock().unwrap() = None;
    }
}

/// Drive the core over the conversation until it is done or something stops it.
pub async fn run(agent: &Arc<Agent>, opened: Opened, choice: &Choice) -> Ended {
    let leg = Arc::new(Leg {
        agent: Arc::clone(agent),
        model: opened.model.clone(),
        choice: choice.clone(),
        counted: opened.counted.clone(),
        cache: opened.cache.clone(),
        engine: Mutex::default(),
        known: Mutex::default(),
        cut: Mutex::default(),
        stop: Notify::new(),
        halt: CancellationToken::new(),
        halted: OnceLock::new(),
        results: Mutex::default(),
        running: AtomicUsize::new(0),
    });
    // Also when this is dropped in the middle: a helper's conversation ends with the last owner.
    let _loop_broken = LetGo(&leg);
    match drive(&leg, opened, choice).await {
        Ok(ended) => ended,
        Err(message) => Ended::Broken(Problem::internal(message)),
    }
}

async fn drive(leg: &Arc<Leg>, opened: Opened, choice: &Choice) -> Result<Ended, String> {
    let agent = &leg.agent;
    let engine = engine(leg, opened, choice)?;
    let history = agent.stage.history();
    *leg.known.lock().unwrap() = history.len();
    engine.set_history(history.into_iter().collect());
    *leg.engine.lock().unwrap() = Some(engine.clone());

    let admitted = engine.admit(None).map_err(|error| error.to_string())?;
    let (scope, mut events) = NativeDrive::open();
    let cx = engine.call_cx(scope, DriveId::next());
    let mut work = engine.drive(cx, admitted);
    let mut refused = None;
    let halt = |why| {
        let _ = leg.halted.set(why);
        leg.halt.cancel();
        engine.stop();
    };
    let warm = warm::keep(agent);
    tokio::pin!(warm);
    let mut open = true;
    let result = loop {
        tokio::select! {
            biased;
            () = agent.cancel.cancelled(), if !leg.halt.is_cancelled() => halt(INTERRUPTED),
            () = leg.stop.notified() => engine.stop(),
            () = until_cut(leg), if !leg.halt.is_cancelled() => {
                *leg.cut.lock().unwrap() = Some(Cut::Place);
                halt("[stopped: the time limit was reached]");
            }
            never = &mut warm => match never {},
            event = events.next(), if open => match event {
                None => open = false,
                Some(event) => {
                    leg.sync();
                    if event.kind.as_str() == "error" {
                        refused = Some(event.payload);
                    }
                }
            },
            result = &mut work => break result,
        }
    };
    leg.sync();
    // Taken once: a cut that came with the interruption has nothing to say any more.
    let cut = leg.cut.lock().unwrap().take();
    let stopped = agent.cancel.is_cancelled();
    if stopped || leg.halt.is_cancelled() {
        settle(leg, leg.halted.get().unwrap_or(&INTERRUPTED));
    }
    if stopped {
        return Ok(Ended::Interrupted);
    }
    if let Some(cut) = cut {
        if let Cut::Fault(_) = cut {
            agent.stage.unsay();
        }
        return Ok(Ended::Cut(cut));
    }
    if let Some(payload) = refused {
        let message = payload.get("message").and_then(Value::as_str);
        return Err(message.unwrap_or("the turn failed").to_owned());
    }
    result.map_err(|error| error.to_string())?;
    Ok(Ended::Done)
}

/// Wait for the moment the stage's deadline asks for a cut: tools are cut for the last answer, a
/// reply that is being written only at the very end.
async fn until_cut(leg: &Leg) {
    let Some((last_answer, end)) = leg.agent.stage.deadlines() else {
        return std::future::pending().await;
    };
    loop {
        let now = now_ms();
        let tools = leg.running.load(Ordering::Relaxed) > 0 && !leg.agent.stage.closing();
        if now >= end || (now >= last_answer && tools) {
            return;
        }
        let next = if now < last_answer { last_answer } else { end };
        // Looked at again soon, because a tool may begin after the last answer is due.
        let pause = (next - now).clamp(1, 500) as u64;
        tokio::time::sleep(Duration::from_millis(pause)).await;
    }
}

/// Leave a conversation that can be gone on with: the words said so far stay, and every call has a
/// result.
fn settle(leg: &Leg, why: &str) {
    let stage = &leg.agent.stage;
    if let Some(text) = stage.cut_short() {
        let said = vec![ContentBlock::Text(TextBlock::new(text))];
        stage.append(Arc::new(Message::new(MessageRole::Assistant, said)));
    }
    let mut results = leg.results.lock().unwrap();
    for call in unanswered(&stage.history()) {
        let id = &call.tool_call_id;
        let result = results.remove(id).unwrap_or_else(|| interrupted(id, why));
        stage.append(result_message(result));
    }
}

fn engine(leg: &Arc<Leg>, opened: Opened, choice: &Choice) -> Result<QueryEngine, String> {
    let agent = &leg.agent;
    let registry = Arc::new(ToolRegistry::new(LexiconChoice::Off, None));
    let meter = Arc::new(Meter {
        inner: opened.llm,
        leg: Arc::clone(leg),
    });
    let ports = host::ports(meter, registry.clone());
    let mut config = QueryEngineConfig::new(
        &agent.run_id,
        "local",
        &agent.session_key,
        models::wire_name(&opened.model.id),
    );
    config.cache_key = Some(agent.session_key.clone());
    config.system_prompt_sections = vec![agent.system.clone()];
    config.rc = Arc::new(tuning::constants(&opened.model));
    let effort = choice.effort.as_ref();
    let effort = effort.or(opened.model.default_effort.as_ref());
    let off = effort.is_some_and(|effort| effort == "none");
    config.thinking_enabled = !opened.model.efforts.is_empty() && !off;
    if let (true, Some(effort)) = (config.thinking_enabled, effort) {
        config.reasoning_effort.clone_from(effort);
    }
    let engine = QueryEngine::new(config, ports).map_err(|error| error.to_string())?;
    engine.set_seams(EngineSeams {
        snapshot: Some(EngineSnapshot::shared()),
        ..EngineSeams::default()
    });
    let (scope, _events) = NativeDrive::open();
    let cx = engine.call_cx(scope, DriveId::next());
    for hand in agent.toolbox.offered(&opened.model) {
        let tool = LegTool {
            hand: Arc::clone(hand),
            leg: Arc::clone(leg),
        };
        registry
            .register(&cx, Arc::new(tool))
            .map_err(|error| error.to_string())?;
    }
    Ok(engine)
}

/// A tool as the core calls it.
struct LegTool {
    hand: Arc<dyn Hand>,
    leg: Arc<Leg>,
}

impl LegTool {
    /// Run `hand` with the hooks around it. Gives back the arguments as they were run.
    async fn run(&self, hand: &Arc<dyn Hand>, mut call: Call) -> (Outcome, Map<String, Value>) {
        let agent = Arc::clone(&self.leg.agent);
        let halt = &self.leg.halt;
        let stopped = || Outcome::error(*self.leg.halted.get().unwrap_or(&INTERRUPTED));
        if agent.stage.closing() {
            let text = "Not run: the limit is reached and only your answer is wanted.";
            return (Outcome::error(text), call.input);
        }
        let (id, limit) = (call.id.clone(), hand.ceiling());
        let repeats = agent.memory.lock().unwrap().repeats(format!(
            "{} {}",
            hand.definition().name,
            Value::Object(call.input.clone())
        ));
        let before = tokio::select! {
            biased;
            () = halt.cancelled() => Err(Box::new(stopped())),
            before = dispatch::before(hand, &mut call) => before,
        };
        let ended = dispatch::Ended::of(&call);
        let mut notes = match before {
            Ok(notes) => notes,
            Err(refused) => return (*refused, call.input),
        };
        let began = Instant::now();
        let (mut outcome, whole) = tokio::select! {
            biased;
            () = halt.cancelled() => (stopped(), false),
            outcome = hand.call(call) => (outcome, true),
        };
        let input = Value::Object(ended.input().clone());
        agent
            .check
            .lock()
            .unwrap()
            .observe(&input, outcome.meta.as_ref());
        if whole {
            let took = began.elapsed().as_millis() as u64;
            // What the tool did is done, whatever becomes of the hooks that are told of it.
            let mut told = outcome.clone();
            tokio::select! {
                biased;
                () = halt.cancelled() => {}
                () = dispatch::after(hand, &ended, &mut told, took, &mut notes) => outcome = told,
            }
        }
        let dir = agent.session.outputs();
        outcome.text = tools::cut(outcome.text, limit, dir.as_deref(), &id);
        if tuning::REPEAT_REMINDERS.contains(&repeats) {
            let nth = if repeats == 3 { "rd" } else { "th" };
            notes.push(format!(
                "This is the same call for the {repeats}{nth} time in a row. If the result is not what you need, do something else."
            ));
        }
        dispatch::noted(&mut outcome, &notes);
        (outcome, ended.input().clone())
    }
}

/// Counts a running tool for as long as its future lives.
struct Running<'a>(&'a AtomicUsize);

impl<'a> Running<'a> {
    fn new(count: &'a AtomicUsize) -> Self {
        count.fetch_add(1, Ordering::Relaxed);
        Self(count)
    }
}

impl Drop for Running<'_> {
    fn drop(&mut self) {
        self.0.fetch_sub(1, Ordering::Relaxed);
    }
}

impl Tool for LegTool {
    fn name(&self, _: &CallCx) -> Result<String, PortError> {
        Ok(self.hand.definition().name.clone())
    }
    fn definition(&self, _: &CallCx) -> Result<ToolDefinition, PortError> {
        Ok(self.hand.definition().clone())
    }
    fn is_concurrent_safe(&self, _: &CallCx) -> Result<bool, PortError> {
        Ok(self.hand.parallel())
    }
    fn always_load(&self) -> bool {
        true
    }

    fn invoke<'a>(
        &'a self,
        cx: &CallCx,
        context: ToolContext,
        mut input: Map<String, Value>,
    ) -> PortFuture<'a, ToolResult> {
        let cx = cx.fork();
        native(async move {
            let leg = &self.leg;
            let agent = &leg.agent;
            let id = context
                .metadata
                .get("tool_call_id")
                .and_then(|value| value.as_json());
            let id = id.and_then(Value::as_str).unwrap_or_default().to_owned();
            // The call is in the history by now and is shown before it is run.
            leg.sync();
            let _running = Running::new(&leg.running);
            let definition = self.hand.definition();
            let mut corrected = form::correct(&definition.parameters.properties, &mut input);
            let (mut name, shown) = call_tool::shown(&definition.name, &input);
            let began = Instant::now();
            let reached = match definition.name.as_str() {
                call_tool::NAME => call_tool::reach(agent, &mut input),
                _ => Ok(Arc::clone(&self.hand)),
            };
            let (outcome, shown) = match reached {
                Err(answer) => (*answer, shown),
                Ok(hand) => {
                    name.clone_from(&hand.definition().name);
                    let call = Call {
                        id: id.clone(),
                        input,
                        agent: Arc::clone(agent),
                        cx,
                        context,
                        hook: None,
                        asked: None,
                        granted: Vec::new(),
                    };
                    let (outcome, input) = self.run(&hand, call).await;
                    let ran = Value::Object(input);
                    corrected |= ran != shown;
                    (outcome, ran)
                }
            };
            agent.stage.finished(Finished {
                id: &id,
                name: &name,
                outcome: &outcome,
                duration_ms: began.elapsed().as_millis() as i64,
                input: corrected.then_some(shown),
            });
            let mut block = ToolResultBlock::new(&id, &outcome.text);
            block.is_error = outcome.is_error;
            block.images.clone_from(&outcome.images);
            leg.results.lock().unwrap().insert(id.clone(), block);
            let mut result = ToolResult::new(id, outcome.text);
            result.is_error = outcome.is_error;
            result.images = outcome.images;
            Ok(result)
        })
    }
}

/// A request on its way.
struct Sent {
    trace: Trace,
    before: Option<Trace>,
    miss: Option<Value>,
    messages: usize,
    /// The request as it went out, where its cache can be kept.
    request: Option<LLMRequest>,
    began: Instant,
    /// Whether the reply came to its end.
    whole: bool,
}

/// The model, with everything around a request that is the engine's: whether it may be made, what it
/// cost, what it said, and why it failed.
struct Meter {
    inner: Arc<dyn LlmProvider>,
    leg: Arc<Leg>,
}

impl LlmProvider for Meter {
    fn stream_with_tools<'a>(
        &'a self,
        cx: &CallCx,
        mut request: LLMRequest,
    ) -> PortFuture<'a, ProviderStream> {
        let cx = cx.fork();
        native(async move {
            let leg = &self.leg;
            if let Some(cut) = leg.gate(&request) {
                return leg.cut(cut).await;
            }
            let mut sent = leg.sending(&request);
            if leg.agent.who.is_some() || leg.agent.session.headless() {
                request.extra.insert(NO_PAUSES.into(), json!(true));
            }
            sent.request = leg.cache.is_some().then(|| request.clone());
            match self.inner.stream_with_tools(&cx, request).await {
                Ok(inner) => Ok(Box::new(Metered {
                    inner,
                    leg: Arc::clone(leg),
                    sent: Some(sent),
                }) as ProviderStream),
                Err(PortError::Cancelled(raised)) => Err(PortError::Cancelled(raised)),
                Err(error) => leg.cut(Cut::Fault(failure(&error))).await,
            }
        })
    }

    fn complete_structured<'a>(
        &'a self,
        cx: &CallCx,
        request: LLMRequest,
        response_schema: Map<String, Value>,
    ) -> PortFuture<'a, LLMResponse> {
        self.inner.complete_structured(cx, request, response_schema)
    }

    fn complete_text<'a>(
        &'a self,
        cx: &CallCx,
        request: LLMRequest,
    ) -> PortFuture<'a, LLMResponse> {
        self.inner.complete_text(cx, request)
    }

    fn count_tokens(&self, cx: &CallCx, text: &str, model: Option<&str>) -> Result<i64, PortError> {
        self.inner.count_tokens(cx, text, model)
    }
}

pub fn failure(error: &PortError) -> LlmError {
    llm_error_of(error).unwrap_or_else(|| {
        let message = error.raised().to_string();
        LlmError::new(LlmErrorKind::Base, message, Some(false), None)
    })
}

struct Metered {
    inner: ProviderStream,
    leg: Arc<Leg>,
    sent: Option<Sent>,
}

impl Metered {
    fn heard(&mut self, item: &StreamItem) {
        let StreamItem::Delta(delta) = item else {
            return;
        };
        let stage = &self.leg.agent.stage;
        let content = delta.content.as_deref().unwrap_or_default();
        match delta.kind {
            ProviderDeltaKind::Text if !content.is_empty() => stage.say("text", content),
            ProviderDeltaKind::Thinking if !content.is_empty() => stage.say("thinking", content),
            ProviderDeltaKind::Finish => {
                let mut memory = self.leg.agent.memory.lock().unwrap();
                memory.answered += 1;
                memory.roomy = false;
                if let Some(sent) = &mut self.sent {
                    sent.whole = true;
                }
            }
            _ => {}
        }
    }

    fn over(&mut self) {
        if let Some(sent) = self.sent.take() {
            self.leg.answered(sent);
        }
    }
}

impl Drop for Metered {
    /// What was counted of a reply that was cut off is paid for as well.
    fn drop(&mut self) {
        self.over();
    }
}

impl PortStream<StreamItem> for Metered {
    fn next<'a>(&'a mut self, cx: &CallCx) -> PortFuture<'a, Option<StreamItem>> {
        let cx = cx.fork();
        native(async move {
            let next = tokio::time::timeout(SILENCE, self.inner.next(&cx)).await;
            match next {
                Ok(Ok(Some(item))) => {
                    self.heard(&item);
                    Ok(Some(item))
                }
                Ok(Ok(None)) => {
                    self.over();
                    Ok(None)
                }
                Ok(Err(PortError::Cancelled(raised))) => Err(PortError::Cancelled(raised)),
                Ok(Err(error)) => self.leg.cut(Cut::Fault(failure(&error))).await,
                Err(_) => {
                    let message = "the model said nothing for five minutes";
                    let failure = LlmError::new(LlmErrorKind::StreamIdle, message, None, None);
                    self.leg.cut(Cut::Fault(failure)).await
                }
            }
        })
    }

    fn aclose<'a>(&'a mut self, cx: &CallCx) -> PortFuture<'a, ()> {
        self.over();
        self.inner.aclose(cx)
    }

    /// The provider settles what a reply cut here has cost while it closes.
    fn aclose_cut<'a>(
        &'a mut self,
        cx: &CallCx,
        notice: &'a mut StreamCutNotice,
    ) -> PortFuture<'a, ()> {
        let cx = cx.fork();
        native(async move {
            let closed = self.inner.aclose_cut(&cx, notice).await;
            self.over();
            closed
        })
    }
}
