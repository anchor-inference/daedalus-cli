//! A goal the person set: what is kept of it, and the judge that says after every turn whether it is
//! reached.
//!
//! The judge is a model of its own, not the agent: one that says it is finished is the reader least
//! able to see that it is not. It is asked in a request of its own, so the conversation's cached
//! beginning stays as it was. `session/goal.rs` decides when it is asked and does what it says.

use std::sync::Arc;

use dae_extend::GoalLimits;
use protocore::contracts::types::{Message, MessageRole};
use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::compact;
use crate::transcript::{calls, results};
use crate::tuning;

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum State {
    Running,
    Paused,
    /// Only the person can answer what is asked; their next message goes on with the goal.
    Asking,
    Reached,
    Impossible,
}

/// What a goal may use before it pauses; 0 is no limit.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct Limits {
    pub turns: i64,
    pub minutes: f64,
    pub cost_usd: f64,
    pub quiet_turns: i64,
}

impl Default for Limits {
    fn default() -> Self {
        Self {
            turns: tuning::GOAL_TURNS,
            minutes: tuning::GOAL_MINUTES,
            cost_usd: tuning::GOAL_COST_USD,
            quiet_turns: tuning::GOAL_QUIET_TURNS,
        }
    }
}

impl Limits {
    /// These, with what `chosen` names in their place.
    #[must_use]
    pub fn with(self, chosen: &GoalLimits) -> Self {
        let most = |chosen: Option<f64>, own: f64| chosen.map_or(own, |chosen| chosen.max(0.0));
        Self {
            turns: most(chosen.turns, self.turns as f64) as i64,
            minutes: most(chosen.minutes, self.minutes),
            cost_usd: most(chosen.cost_usd, self.cost_usd),
            quiet_turns: most(chosen.quiet_turns, self.quiet_turns as f64) as i64,
        }
    }
}

/// What was used up to a moment.
#[derive(Clone, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct Used {
    pub turns: i64,
    /// Time in which the goal ran.
    pub ms: i64,
    pub cost_usd: f64,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct Goal {
    pub text: String,
    pub state: State,
    /// When it was set.
    pub started: i64,
    #[serde(flatten)]
    pub used: Used,
    /// The moment `ms` was counted up to; while the goal runs the clock goes on from there.
    pub at: i64,
    /// False once a model without a known price was asked: the cost is then less than was paid.
    pub cost_known: bool,
    pub limits: Limits,
    /// What was used when the person set the goal or let it go on: the limits count from there, so
    /// that one who lets a goal go on after a limit has not to raise it first.
    pub since: Used,
    /// Why it does not run.
    pub reason: String,
    pub verdict: Option<Verdict>,
}

impl Goal {
    pub fn new(text: String, limits: Limits, now: i64) -> Self {
        Self {
            text,
            state: State::Running,
            started: now,
            used: Used::default(),
            at: now,
            cost_known: true,
            limits,
            since: Used::default(),
            reason: String::new(),
            verdict: None,
        }
    }

    pub fn runs(&self) -> bool {
        self.state == State::Running
    }

    pub fn pay(&mut self, cost: Option<f64>) {
        self.used.cost_usd += cost.unwrap_or(0.0);
        self.cost_known &= cost.is_some();
    }

    /// Count the time up to `now`.
    pub fn clock(&mut self, now: i64) {
        if self.runs() {
            self.used.ms += (now - self.at).max(0);
        }
        self.at = now;
    }

    /// When the time is up.
    pub fn ends(&self) -> Option<i64> {
        let most = (self.limits.minutes * 60_000.0) as i64;
        (most > 0).then(|| self.at + most - (self.used.ms - self.since.ms))
    }

    /// The limit of time or money that is used up. These two also end a turn, since one turn can use
    /// all there is.
    pub fn over(&self, now: i64) -> Option<String> {
        if !self.runs() {
            return None;
        }
        let (most, cost) = (
            self.limits.cost_usd,
            self.used.cost_usd - self.since.cost_usd,
        );
        if most > 0.0 && cost >= most {
            return Some(format!("The limit of ${most:.2} is reached"));
        }
        let late = self.ends().is_some_and(|ends| now >= ends);
        late.then(|| {
            let minutes = self.limits.minutes;
            format!("The limit of {minutes} minutes is reached")
        })
    }

    /// What forbids one more turn, after `quiet` turns in a row without a tool call.
    pub fn stops(&self, now: i64, quiet: i64) -> Option<String> {
        let over = self.over(now);
        let Limits {
            turns, quiet_turns, ..
        } = self.limits;
        over.or_else(|| {
            let passed = turns > 0 && self.used.turns - self.since.turns >= turns;
            passed.then(|| format!("The limit of {turns} turns is reached"))
        })
        .or_else(|| {
            let stalled = quiet_turns > 0 && quiet >= quiet_turns;
            stalled.then(|| format!("{quiet} turns in a row called no tool"))
        })
    }
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(tag = "verdict", rename_all = "snake_case")]
pub enum Verdict {
    Continue {
        next_step: String,
        #[serde(default)]
        progress: String,
    },
    Done {
        #[serde(default)]
        summary: String,
    },
    Impossible {
        reason: String,
    },
    Ask {
        question: String,
    },
}

impl Verdict {
    /// The judge's answer as a verdict. What is unknown or lacks its text is none, and is not guessed
    /// at: no verdict pauses the goal, which is always safe.
    pub fn read(answer: &str) -> Option<Self> {
        // A thinking model may put its verdict into a fence or say something before it.
        let (from, to) = (answer.find('{')?, answer.rfind('}')?);
        let verdict = serde_json::from_str(answer.get(from..=to)?).ok()?;
        let said = match &verdict {
            Self::Continue { next_step, .. } => next_step,
            Self::Done { summary } => summary,
            Self::Impossible { reason } => reason,
            Self::Ask { question } => question,
        };
        (!said.trim().is_empty()).then_some(verdict)
    }
}

/// What the judge reads: the goal first, so that every line is read against it, then how far it is,
/// then the end of the conversation.
pub fn question(goal: &Goal, commands: &[&String], history: &[Arc<Message>]) -> String {
    let turns = goal.used.turns;
    let mut text = format!(
        "The goal:\n<goal>\n{}\n</goal>\n\nTurns made toward it so far: {turns}.",
        goal.text
    );
    if !commands.is_empty() {
        text.push_str("\n\nCommands still running in the background:");
        for command in commands {
            text.push_str(&format!("\n- {}", cut(command, tuning::GOAL_CALL_CHARS)));
        }
    }
    let end = end_of(history);
    format!(
        "{text}\n\nThe end of the conversation:\n<conversation>\n{end}\n</conversation>\n\nYour verdict, as one JSON object:"
    )
}

fn end_of(history: &[Arc<Message>]) -> String {
    let mut parts = Vec::new();
    let mut left = tuning::GOAL_READS_CHARS;
    for message in history.iter().rev() {
        let part = line(message);
        let length = part.chars().count();
        if length > left && !parts.is_empty() {
            break;
        }
        left = left.saturating_sub(length);
        if !part.is_empty() {
            parts.push(part);
        }
    }
    parts.reverse();
    parts.join("\n\n")
}

fn line(message: &Message) -> String {
    let text = message.text();
    let text = text.trim();
    let mut lines = Vec::new();
    match message.role {
        MessageRole::User => {
            let words = message.metadata.get(compact::WORDS).and_then(Value::as_str);
            let (who, said) = match words {
                Some(words) => ("Person: ", words),
                // A goal's step, the report of a helper, the end of a command, a summary.
                None => ("", text),
            };
            let said = said
                .trim_start_matches("<note>")
                .trim_end_matches("</note>");
            lines.push(format!(
                "{who}{}",
                cut(said.trim(), tuning::GOAL_TEXT_CHARS)
            ));
        }
        MessageRole::Assistant => {
            if !text.is_empty() {
                lines.push(format!("Agent: {}", cut(text, tuning::GOAL_TEXT_CHARS)));
            }
            lines.extend(calls(message).map(|call| {
                let input = cut(&call.arguments_json, tuning::GOAL_CALL_CHARS);
                format!("Agent called {}: {input}", call.name)
            }));
        }
        MessageRole::Tool => lines.extend(results(message).map(|result| {
            let failed = if result.is_error { " (error)" } else { "" };
            let output = cut(result.content.trim(), tuning::GOAL_RESULT_CHARS);
            format!("Result{failed}: {output}")
        })),
        MessageRole::System => {}
    }
    lines.join("\n")
}

/// The beginning and the end: how a command went stands in its last lines.
fn cut(text: &str, most: usize) -> String {
    let length = text.chars().count();
    if length <= most {
        return text.to_owned();
    }
    let half = most / 2;
    let head: String = text.chars().take(half).collect();
    let tail: String = text.chars().skip(length - half).collect();
    format!("{head} […] {tail}")
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_verdict_is_read_or_not_guessed_at() {
        let go_on =
            "Let me see.\n```json\n{\"verdict\": \"continue\", \"next_step\": \"Run it.\"}\n```";
        assert_eq!(
            Verdict::read(go_on),
            Some(Verdict::Continue {
                next_step: "Run it.".into(),
                progress: String::new()
            })
        );
        for wrong in [
            "",
            "It is done.",
            "} {",
            "{\"verdict\": \"done\"}",
            "{\"verdict\": \"perhaps\", \"summary\": \"x\"}",
            "{\"verdict\": \"continue\", \"progress\": \"half\"}",
            "{\"verdict\": \"ask\", \"question\": \" \"}",
        ] {
            assert_eq!(Verdict::read(wrong), None, "{wrong}");
        }
    }

    #[test]
    fn limits_count_from_the_last_time_the_person_let_it_go_on() {
        let mut goal = Goal::new("g".into(), Limits::default(), 1_000);
        goal.used.turns = tuning::GOAL_TURNS;
        assert!(goal.stops(1_000, 0).unwrap().contains("20 turns"));
        goal.clock(61_000);
        assert_eq!(goal.used.ms, 60_000);
        goal.since = goal.used.clone();
        assert_eq!(goal.stops(61_000, 0), None);
        assert!(goal.stops(61_000, 3).unwrap().contains("no tool"));
        goal.pay(Some(5.0));
        assert!(goal.over(61_000).unwrap().contains("$5.00"));
        goal.pay(None);
        assert!(!goal.cost_known);
        goal.limits.cost_usd = 0.0;
        let hours = 180 * 60_000;
        assert_eq!(goal.over(61_000 + hours - 1), None);
        assert!(goal.over(61_000 + hours).unwrap().contains("180 minutes"));
    }

    #[test]
    fn the_judge_reads_the_end_with_results_cut() {
        let mut messages = Vec::new();
        for n in 0..40 {
            let text = format!("<note>\nGoal step {n}\n{}\n</note>", "x".repeat(3_000));
            messages.push(Arc::new(crate::transcript::user_message(text)));
        }
        let goal = Goal::new("Make it fast".into(), Limits::default(), 0);
        let text = question(&goal, &[&"npm run dev".to_owned()], &messages);
        assert!(text.contains("Goal step 39") && !text.contains("Goal step 5\n"));
        assert!(text.contains("Make it fast") && text.contains("- npm run dev"));
        assert!(text.chars().count() < tuning::GOAL_READS_CHARS + 1_000);
    }
}
