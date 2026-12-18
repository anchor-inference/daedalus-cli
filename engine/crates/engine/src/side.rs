//! Requests beside the conversation: a summary, a title, a question on the side.

use std::sync::Arc;
use std::time::Instant;

use protocore::contracts::llm::{
    LLMObservabilityContext, LLMRequest, LLMResponse, LlmError, ProviderDeltaKind,
};
use protocore::ports::drive::CallCx;
use protocore::ports::llm::{LlmProvider, ProviderStream, StreamItem};
use protocore::ports::{PortError, PortFuture, native};
use serde_json::{Map, Value};

use crate::agent::Agent;
use crate::host;
use crate::leg::failure;
use crate::models::{Opened, problem_of};
use crate::session::Session;
use crate::usage::{Spent, Tokens};

/// Ask with the agent's patience: a failure that may pass is waited out.
pub async fn ask(
    agent: &Agent,
    opened: &Opened,
    request: LLMRequest,
    purpose: &str,
) -> Result<String, LlmError> {
    let mut attempt = 0;
    loop {
        match once(&agent.session, opened, request.clone(), purpose).await {
            Ok(text) => return Ok(text),
            Err(failure) => {
                attempt += 1;
                let problem = problem_of(&failure, &opened.model.provider);
                if !agent.try_again(&failure, &problem, attempt).await {
                    return Err(failure);
                }
            }
        }
    }
}

/// One request, its answer's text. A tool the model calls all the same is not run.
pub async fn once(
    session: &Session,
    opened: &Opened,
    mut request: LLMRequest,
    purpose: &str,
) -> Result<String, LlmError> {
    let about = request
        .observability
        .get_or_insert_with(LLMObservabilityContext::default);
    about.call_purpose = Some(purpose.to_owned());
    if about.session_id.is_none() {
        about.session_id = Some(session.id.clone());
    }
    let cx = host::outside();
    let began = Instant::now();
    let mut tokens = Tokens::default();
    let mut text = String::new();
    let mut stream = opened
        .llm
        .stream_with_tools(&cx, request)
        .await
        .map_err(|error| failure(&error))?;
    let result = loop {
        match stream.next(&cx).await {
            Ok(Some(StreamItem::Delta(delta))) => match (delta.kind, delta.content, delta.usage) {
                (ProviderDeltaKind::Text, Some(more), _) => text.push_str(&more),
                (ProviderDeltaKind::Usage, _, Some(usage)) => tokens = Tokens::of_core(&usage),
                _ => {}
            },
            Ok(Some(StreamItem::Event(_))) => {}
            Ok(None) => break Ok(text),
            Err(error) => break Err(failure(&error)),
        }
    };
    pay(session, opened, tokens, began);
    result
}

fn pay(session: &Session, opened: &Opened, tokens: Tokens, began: Instant) {
    let took = began.elapsed().as_millis() as i64;
    let price = opened.model.price.as_ref();
    session.spend(&Spent::new(&opened.model.id, price, tokens, took, false));
}

/// The model as the core's own summariser may use it, with the cost counted.
pub fn counted(agent: &Agent, opened: &Opened) -> Arc<dyn LlmProvider> {
    Arc::new(Counted {
        session: Arc::clone(&agent.session),
        opened: Opened {
            llm: Arc::clone(&opened.llm),
            model: opened.model.clone(),
        },
    })
}

struct Counted {
    session: Arc<Session>,
    opened: Opened,
}

impl LlmProvider for Counted {
    fn stream_with_tools<'a>(
        &'a self,
        cx: &CallCx,
        request: LLMRequest,
    ) -> PortFuture<'a, ProviderStream> {
        self.opened.llm.stream_with_tools(cx, request)
    }
    fn complete_structured<'a>(
        &'a self,
        cx: &CallCx,
        request: LLMRequest,
        response_schema: Map<String, Value>,
    ) -> PortFuture<'a, LLMResponse> {
        self.opened
            .llm
            .complete_structured(cx, request, response_schema)
    }
    fn complete_text<'a>(
        &'a self,
        cx: &CallCx,
        request: LLMRequest,
    ) -> PortFuture<'a, LLMResponse> {
        let asked = self.opened.llm.complete_text(cx, request);
        native(async move {
            let began = Instant::now();
            let response = asked.await?;
            let usage = serde_json::to_value(&response.usage).unwrap_or_default();
            if let Value::Object(usage) = usage {
                pay(&self.session, &self.opened, Tokens::of_core(&usage), began);
            }
            Ok(response)
        })
    }
    fn count_tokens(&self, cx: &CallCx, text: &str, model: Option<&str>) -> Result<i64, PortError> {
        self.opened.llm.count_tokens(cx, text, model)
    }
}
