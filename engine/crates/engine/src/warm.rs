//! Keeping the conversation in the provider's cache while a turn waits for its tools.
//!
//! A cache entry lives for minutes after its last use, and a build or a helper may take longer. The
//! next request would then pay for the whole conversation again, at the price of writing it. Reading
//! it once more before the entry ends costs a small part of that and lets its time begin anew, so the
//! last request is repeated, with no answer asked for, as long as that is the better bet.

use std::convert::Infallible;
use std::sync::Arc;
use std::time::Instant;

use dae_providers::{PromptCache, TokenUsage, cost};
use protocore::contracts::llm::LLMRequest;
use tokio::sync::watch;

use crate::agent::{Agent, Choice};
use crate::models::Model;
use crate::tuning::{self, CACHE_FLOOR_TOKENS};
use crate::usage::Spent;
use crate::weight;

/// An answered request. Its prefix is what the cache has, and what the next request begins with.
pub struct Last {
    pub request: LLMRequest,
    pub choice: Choice,
    pub model: Model,
    pub cache: Arc<dyn PromptCache>,
    pub began: Instant,
    pub tokens: TokenUsage,
}

pub type Latest = watch::Sender<Option<Arc<Last>>>;

/// Keep the cache of the agent's latest request until another one follows it. Whoever waits for
/// something drops this when the wait is over, and with it a refresh that is under way.
pub async fn keep(agent: &Agent) -> Infallible {
    let mut latest = agent.latest.subscribe();
    loop {
        let last = latest.borrow_and_update().clone();
        let refreshes = async {
            if let Some(last) = &last {
                refresh(agent, last).await;
            }
            std::future::pending().await
        };
        tokio::select! {
            biased;
            _ = latest.changed() => {}
            never = refreshes => match never {},
        }
    }
}

/// Repeat `last` before its entry ends, again and again, until that has cost as much as losing the
/// entry would. Nobody knows how long a command still takes, and with this bound the wrong guess
/// never costs more than twice the right one.
async fn refresh(agent: &Agent, last: &Last) {
    let Some((reading, mut worth)) = last.stakes(&agent.system) else {
        return;
    };
    let lifetime = last.cache.lifetime();
    let mut began = last.began;
    loop {
        // Counted from the start of the request before, as the provider counts. After a reply that
        // took minutes it is nearly time already, but most tools are done in a moment.
        let age = began.elapsed();
        let due = lifetime.mul_f64(tuning::REFRESH_AT_SHARE);
        let pause = due
            .saturating_sub(age)
            .max(lifetime.mul_f64(tuning::REFRESH_PAUSE_SHARE));
        if age + pause >= lifetime {
            return;
        }
        tokio::time::sleep(pause).await;
        let price = last.price(&reading);
        if price > worth || agent.choice() != last.choice || !agent.session.affords(price) {
            return;
        }
        began = Instant::now();
        let mut asked = Asked {
            agent,
            last,
            used: Some(reading.clone()),
        };
        let patience = lifetime.mul_f64(tuning::REFRESH_PATIENCE_SHARE);
        let request = last.cache.refresh(last.request.clone());
        match tokio::time::timeout(patience, request).await {
            Ok(Ok(used)) => {
                tracing::debug!(?used, "the cache was refreshed");
                // An answer that leaves its usage out must not make this go on for ever.
                worth -= price.max(last.price(&used));
                asked.used = Some(used);
            }
            // Without the refresh the entry is gone before the next one is due, and that one would
            // write it again at the full price.
            Ok(Err(problem)) => {
                tracing::debug!(problem = problem.message, "the cache was not refreshed");
                asked.used = None;
                return;
            }
            Err(_) => {
                tracing::debug!("the refresh of the cache took too long");
                return;
            }
        }
    }
}

impl Last {
    /// What a refresh reads, and the dollars that a lost entry costs the next request. `None` where
    /// it is not known or not worth a thought.
    fn stakes(&self, system: &str) -> Option<(TokenUsage, f64)> {
        self.model.price.as_ref()?;
        let cached = self.tokens.cache_read + self.tokens.cache_write;
        // The tools and the system prompt have entries of their own, which live for an hour or are
        // read by other conversations.
        let shared = weight::text(system) + weight::tools(&self.request.tools);
        let own = cached - shared;
        if own < CACHE_FLOOR_TOKENS {
            return None;
        }
        let reading = TokenUsage {
            input: self.tokens.input,
            cache_read: cached,
            ..TokenUsage::default()
        };
        let writing = TokenUsage {
            cache_read: shared,
            cache_write: own,
            ..reading.clone()
        };
        let worth = self.price(&writing) - self.price(&reading);
        Some((reading, worth))
    }

    fn price(&self, usage: &TokenUsage) -> f64 {
        let price = self.model.price.as_ref();
        price.map_or(0.0, |price| cost(price, usage))
    }
}

/// A refresh on its way, counted when it is over. One that is given up is counted as what it was to
/// read: the provider has the request by then, and a limit on the cost must not miss it.
struct Asked<'a> {
    agent: &'a Agent,
    last: &'a Last,
    /// `None` when the provider refused it.
    used: Option<TokenUsage>,
}

impl Drop for Asked<'_> {
    fn drop(&mut self) {
        if let Some(used) = &self.used {
            let spent = Spent::refresh(&self.last.model, used);
            self.agent.session.spend(&spent);
        }
    }
}
