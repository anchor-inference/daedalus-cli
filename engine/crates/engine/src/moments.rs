//! The moments of a session that hooks hear of, beside the tool calls (`tools/dispatch.rs`).
//!
//! What a hook adds for the model goes into the conversation as a note, never into the system prompt:
//! the beginning of a request stays the bytes it was.

use std::path::PathBuf;
use std::sync::Arc;
use std::sync::atomic::Ordering;

use dae_extend::{AgentMode, HookEvent, Hooks, Moment, Outcome};
use serde_json::json;

use crate::agent::Agent;
use crate::session::Session;
use crate::transcript::last_answer;
use crate::tuning;

impl Session {
    /// Call the hooks of a moment and show the person how each went.
    pub async fn hook(
        &self,
        hooks: &Arc<Hooks>,
        agent: Option<(String, String)>,
        mode: Option<AgentMode>,
        what: HookEvent,
    ) -> Outcome {
        if !hooks.any(what.event()) {
            return Outcome::default();
        }
        let (guard, prompt_id, choice, transcript_path) = self.at_the_moment();
        let guard = mode.map_or(&*guard, |mode| mode.within(&guard));
        let moment = Moment {
            session_id: self.id.clone(),
            transcript_path,
            cwd: PathBuf::from(&self.cwd),
            permission_mode: permission_mode(guard).to_owned(),
            prompt_id,
            effort: choice.effort,
            agent,
        };
        let outcome = self.cleaned(hooks.run(&moment, &what).await).await;
        for report in &outcome.reports {
            self.emit("hook", json!(report));
        }
        outcome
    }

    /// What hooks said, without the person's secrets. The arguments a hook puts in place of the
    /// model's are left alone: they are run, not read.
    async fn cleaned(&self, mut outcome: Outcome) -> Outcome {
        let messages = outcome.reports.iter_mut();
        let messages: Vec<Option<String>> = messages.map(|report| report.message.take()).collect();
        let said = (
            outcome.blocked.take(),
            outcome.updated_output.take(),
            std::mem::take(&mut outcome.context),
            outcome.halt.take(),
            outcome.session_title.take(),
            messages,
        );
        let silent = said.0.is_none() && said.1.is_none() && said.2.is_empty();
        if silent && said.3.is_none() && said.4.is_none() && said.5.iter().all(Option::is_none) {
            return outcome;
        }
        // Whatever becomes of its words, a hook that said no is obeyed.
        let unsaid = || Some("a hook, whose reason cannot be shown".to_owned());
        let (blocked, halted) = (said.0.is_some(), said.3.is_some());
        match self.clean(said).await {
            Ok((blocked, output, context, halt, title, messages)) => {
                outcome.blocked = blocked;
                outcome.updated_output = output;
                outcome.context = context;
                outcome.halt = halt;
                outcome.session_title = title;
                for (report, message) in outcome.reports.iter_mut().zip(messages) {
                    report.message = message;
                }
            }
            Err(_) => {
                outcome.blocked = blocked.then(unsaid).flatten();
                outcome.halt = halted.then(unsaid).flatten();
            }
        }
        outcome
    }

    /// The conversation begins, or goes on with less in it.
    pub async fn began(&self, source: &str) {
        let what = HookEvent::SessionStart {
            source: source.to_owned(),
            model: self.choice_now().model,
        };
        let outcome = self.hook(&self.extensions.hooks(), None, None, what).await;
        for text in outcome.context {
            self.note(text);
        }
        if let Some(title) = outcome.session_title {
            self.entitle_by_hook(title);
        }
        if let Some(why) = outcome.halt {
            self.emit("notice", json!({"level": "warning", "text": why}));
        }
    }

    /// `hook.run`: a moment only the client sees.
    pub async fn hook_of_client(
        &self,
        params: &serde_json::Value,
    ) -> Result<serde_json::Value, String> {
        let what = HookEvent::of_client(params)?;
        let outcome = self.hook(&self.extensions.hooks(), None, None, what).await;
        Ok(outcome.for_client())
    }
}

/// The guard in the words hooks were written for.
fn permission_mode(guard: &str) -> &str {
    match guard {
        "plan" => "plan",
        "accept-edits" => "acceptEdits",
        "bypass" => "bypassPermissions",
        _ => "default",
    }
}

impl Agent {
    /// The guard its calls are judged by.
    pub fn guard(&self) -> String {
        let (guard, ..) = self.session.at_the_moment();
        self.mode
            .map_or(&*guard, |mode| mode.within(&guard))
            .to_owned()
    }

    pub async fn hook(&self, what: HookEvent) -> Outcome {
        let session = &self.session;
        let who = self.who.clone();
        let outcome = session.hook(&self.hooks, who, self.mode, what).await;
        if let Some(why) = &outcome.halt {
            self.halt(why);
        }
        outcome
    }

    /// End the turn at the next request. The person reads why; the model does not.
    pub fn halt(&self, why: &str) {
        if self.halted.set(why.to_owned()).is_ok() && self.who.is_none() {
            let text = format!("A hook ended the turn: {why}");
            self.session
                .emit("notice", json!({"level": "warning", "text": text}));
        }
    }

    /// The model has finished: what a hook wants done before the turn may end.
    pub async fn not_yet(&self) -> Option<String> {
        let rounds = self.stopped.load(Ordering::Relaxed);
        let last_message = last_answer(&self.stage.history()).unwrap_or_default();
        let again = rounds > 0;
        let what = match &self.who {
            None => HookEvent::Stop {
                again,
                last_message,
            },
            Some((id, agent)) => HookEvent::SubagentStop {
                id: id.clone(),
                agent: agent.clone(),
                again,
                last_message,
                // The conversation of a helper is not kept.
                transcript_path: PathBuf::new(),
            },
        };
        let outcome = self.hook(what).await;
        let why = outcome.blocked.filter(|_| outcome.halt.is_none())?;
        if rounds >= tuning::STOP_HOOK_ROUNDS {
            let text = format!(
                "A hook kept the turn from ending {rounds} times in a row; it ends now. The hook said: {why}"
            );
            self.session
                .emit("notice", json!({"level": "warning", "text": text}));
            return None;
        }
        self.stopped.store(rounds + 1, Ordering::Relaxed);
        Some(why)
    }

    /// Before a summary: what hooks want minded in it, or why there must be none.
    pub async fn before_summary(&self, trigger: &str, focus: &str) -> Result<String, String> {
        let what = HookEvent::PreCompact {
            trigger: trigger.to_owned(),
            focus: focus.to_owned(),
        };
        let outcome = self.hook(what).await;
        if let Some(why) = outcome.blocked.or(outcome.halt) {
            return Err(why);
        }
        let parts = [focus.to_owned()].into_iter().chain(outcome.context);
        let parts: Vec<String> = parts.filter(|part| !part.trim().is_empty()).collect();
        Ok(parts.join("\n"))
    }
}
