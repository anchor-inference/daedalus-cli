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
use crate::usage::Spent;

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
    request: LLMRequest,
    purpose: &str,
) -> Result<String, LlmError> {
    let (text, _) = priced(session, opened, request, purpose).await?;
    Ok(text)
}

/// The same, with what it cost where that is known.
pub async fn priced(
    session: &Session,
    opened: &Opened,
    mut request: LLMRequest,
    purpose: &str,
) -> Result<(String, Option<f64>), LlmError> {
    let about = request
        .observability
        .get_or_insert_with(LLMObservabilityContext::default);
    about.call_purpose = Some(purpose.to_owned());
    if about.session_id.is_none() {
        about.session_id = Some(session.id.clone());
    }
    let cx = host::outside();
    let began = Instant::now();
    let mut text = String::new();
    let mut stream = opened
        .llm
        .stream_with_tools(&cx, request)
        .await
        .map_err(|error| failure(&error))?;
    let result = loop {
        match stream.next(&cx).await {
            Ok(Some(StreamItem::Delta(delta))) if delta.kind == ProviderDeltaKind::Text => {
                text.push_str(&delta.content.unwrap_or_default());
            }
            Ok(Some(_)) => {}
            Ok(None) => break Ok(text),
            Err(error) => break Err(failure(&error)),
        }
    };
    let cost = pay(session, opened, began);
    result.map(|text| (text, cost))
}

fn pay(session: &Session, opened: &Opened, began: Instant) -> Option<f64> {
    let took = began.elapsed().as_millis() as i64;
    let used = opened.counted.take().unwrap_or_default();
    let spent = Spent::new(&opened.model, &used, took, false);
    session.spend(&spent);
    spent.cost_usd
}

/// The model as the core's own summariser may use it, with the cost counted.
pub fn counted(agent: &Agent, opened: &Opened) -> Arc<dyn LlmProvider> {
    Arc::new(Counted {
        session: Arc::clone(&agent.session),
        opened: Opened {
            llm: Arc::clone(&opened.llm),
            model: opened.model.clone(),
            counted: opened.counted.clone(),
            cache: None,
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
            pay(&self.session, &self.opened, began);
            Ok(response)
        })
    }
    fn count_tokens(&self, cx: &CallCx, text: &str, model: Option<&str>) -> Result<i64, PortError> {
        self.opened.llm.count_tokens(cx, text, model)
    }
}
