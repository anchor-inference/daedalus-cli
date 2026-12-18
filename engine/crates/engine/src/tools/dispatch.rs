//! What happens around a tool call, whoever does the work: the hooks before and after it, the rights
//! a skill in use brings, and the instructions that come with a file it touched.

use std::sync::Arc;
use std::time::Instant;

use dae_extend::{Event, HookEvent};
use serde_json::{Map, Value, json};

use super::{Call, Hand, Outcome};
use crate::agent::Agent;
use crate::prompt;

/// Everything but the interruption and the ceiling of a result, which are the turn's.
pub async fn run(hand: &Arc<dyn Hand>, mut call: Call) -> Outcome {
    let mut notes = match before(hand, &mut call).await {
        Ok(notes) => notes,
        Err(refused) => return *refused,
    };
    let began = Instant::now();
    let ended = Ended::of(&call);
    let mut outcome = hand.call(call).await;
    after(
        hand,
        &ended,
        &mut outcome,
        began.elapsed().as_millis() as u64,
        &mut notes,
    )
    .await;
    noted(&mut outcome, &notes);
    outcome
}

/// Ask the hooks. What they add for the model is given back; an error is what it reads in place of
/// the tool's answer.
pub async fn before(hand: &Arc<dyn Hand>, call: &mut Call) -> Result<Vec<String>, Box<Outcome>> {
    let name = &hand.definition().name;
    let agent = &call.agent;
    {
        let brought = agent.brought.lock().unwrap();
        if brought
            .refused
            .iter()
            .any(|rule| dae_extend::covers(rule, name))
        {
            let text = format!("Not run: the skill in use does without {name}.");
            return Err(Box::new(Outcome::error(text)));
        }
        call.granted.extend(brought.granted.iter().cloned());
    }
    if !agent.hooks.any(Event::PreToolUse) {
        return Ok(Vec::new());
    }
    let asked = HookEvent::PreToolUse {
        name: name.clone(),
        input: call.input.clone(),
        call_id: call.id.clone(),
    };
    let said = agent.hook(asked).await;
    if let Some(why) = said.blocked.or(said.halt) {
        let mut refused = Outcome::error(why);
        noted(&mut refused, &said.context);
        return Err(Box::new(refused));
    }
    call.hook = said.permission;
    if let Some(input) = said.updated_input
        && input != call.input
    {
        call.asked = Some(std::mem::replace(&mut call.input, input));
    }
    Ok(said.context)
}

/// What is still to be known of a call that was given away to its tool.
pub struct Ended {
    id: String,
    input: Map<String, Value>,
    agent: Arc<Agent>,
}

impl Ended {
    pub fn of(call: &Call) -> Self {
        Self {
            id: call.id.clone(),
            input: call.input.clone(),
            agent: Arc::clone(&call.agent),
        }
    }

    pub fn input(&self) -> &Map<String, Value> {
        &self.input
    }
}

/// Tell the hooks how it went, and look what comes with the files.
pub async fn after(
    hand: &Arc<dyn Hand>,
    ended: &Ended,
    outcome: &mut Outcome,
    duration_ms: u64,
    notes: &mut Vec<String>,
) {
    let Ended { id, input, agent } = ended;
    let name = &hand.definition().name;
    if outcome.is_error {
        if agent.hooks.any(Event::PostToolUseFailure) {
            let told = HookEvent::PostToolUseFailure {
                name: name.clone(),
                input: input.clone(),
                call_id: id.clone(),
                error: outcome.text.clone(),
                interrupted: false,
                duration_ms,
            };
            notes.extend(agent.hook(told).await.context);
        }
        return;
    }
    if agent.hooks.any(Event::PostToolUse) {
        let told = HookEvent::PostToolUse {
            name: name.clone(),
            input: input.clone(),
            call_id: id.clone(),
            response: response(outcome),
            duration_ms,
        };
        let said = agent.hook(told).await;
        if let Some(output) = said.updated_output {
            outcome.text = match output {
                Value::String(text) => text,
                other => other.to_string(),
            };
        }
        notes.extend(said.blocked.map(|why| format!("A hook objects: {why}")));
        notes.extend(said.context);
    }
    if hand.touches_files() {
        for path in super::files(input, outcome.meta.as_ref()) {
            agent.stage.touched(path.as_ref());
        }
    }
}

/// The result as a hook reads it: what the tool says beside it, with the text under the two names
/// hooks look for.
fn response(outcome: &Outcome) -> Value {
    let mut response = match &outcome.meta {
        Some(Value::Object(meta)) => meta.clone(),
        _ => Map::new(),
    };
    response.insert("output".into(), json!(outcome.text));
    response.insert("stdout".into(), json!(outcome.text));
    Value::Object(response)
}

/// Put notes behind a result, where its ceiling does not reach them.
pub fn noted(outcome: &mut Outcome, notes: &[String]) {
    if !notes.is_empty() {
        let notes = prompt::note(&notes.join("\n\n"));
        outcome.text = format!("{}\n\n{notes}", outcome.text.trim_end());
    }
}
