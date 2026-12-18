//! The goal of a session: when its judge is asked, and what its verdict does.

use super::*;

use dae_extend::GoalLimits;

use crate::goal::{self, Goal, Limits as GoalsLimits, Verdict};

/// What a session knows of its goal beside the session file.
#[derive(Default)]
pub(super) struct Pursuit {
    /// The judge at work, or the wait before it.
    weighing: Option<CancellationToken>,
    /// What happens while no turn runs: `waiting` or `judging`.
    phase: &'static str,
    /// The client's commands in the background that still run.
    commands: BTreeMap<String, String>,
    /// Those that were waited for long enough.
    outlasted: BTreeSet<String>,
    /// Turns in a row that the goal began and that called no tool.
    quiet: i64,
    /// The running turn was begun by the goal.
    pub(super) stepped: bool,
    /// The running turn called a tool.
    pub(super) acted: bool,
    /// The model was told what the goal is and how it is worked toward.
    pub(super) told: bool,
}

/// Otherwise the model would go on with it whatever the person asks next.
const PAUSED: &str = "The goal is paused. Finish what you have in hand, then stop: until the person lets the goal go on, do only what they ask.";

fn runs(state: &State) -> bool {
    state.transcript.goal.as_ref().is_some_and(Goal::runs)
}

/// The line the message of a goal is shown as.
fn line(text: &str) -> String {
    format!("/goal {text}")
}

/// The goal was set while a turn runs, and its message still waits in the queue.
fn unheard(state: &State) -> bool {
    let Some(goal) = state.transcript.goal.as_ref().filter(|goal| goal.runs()) else {
        return false;
    };
    let line = line(&goal.text);
    let mut waiting = state.queue.iter();
    waiting.any(|queued| queued.display.as_ref() == Some(&line))
}

/// The goal as the client sees it.
fn shown(state: &State) -> Value {
    let Some(goal) = &state.transcript.goal else {
        return Value::Null;
    };
    let mut value = json!(goal);
    value
        .as_object_mut()
        .expect("a goal is an object")
        .remove("since");
    if goal.runs() {
        value["phase"] = json!(match state.pursuit.weighing {
            Some(_) => state.pursuit.phase,
            None => "working",
        });
    }
    value
}

impl Session {
    // What the person does.

    /// Other limits for the goal there is.
    pub fn limit_goal(&self, limits: &GoalLimits) -> Result<Value, Problem> {
        let mut state = self.state.lock().unwrap();
        if state.transcript.goal.is_none() {
            return Err(Problem::invalid("there is no goal"));
        }
        let set = |goal: &mut Goal| goal.limits = goal.limits.clone().with(limits);
        self.change(&mut state, set, None);
        Ok(self.goal_answer(&state))
    }

    /// Set a goal, the text of the message `sent`, and begin.
    pub fn set_goal(&self, limits: &GoalLimits, mut sent: SendParams) -> Result<Value, Problem> {
        let text = sent.text.trim().to_owned();
        if text.chars().count() > tuning::GOAL_CHARS {
            let most = tuning::GOAL_CHARS;
            return Err(Problem::invalid(format!(
                "a goal has at most {most} characters: put the details into a file and name it"
            )));
        }
        let mut state = self.state.lock().unwrap();
        let most = self.usual_limits().with(limits);
        let mut goal = Goal::new(text.clone(), most, now_ms());
        // The turn that runs takes the goal in as any message, and is the first one toward it.
        goal.used.turns = i64::from(state.running.is_some());
        stop_weighing(&mut state);
        state.pursuit.quiet = 0;
        state.pursuit.told = true;
        self.keep_goal(&mut state, Some(goal), None);
        drop(state);
        sent.text = prompt::goal(&text);
        let typed = Typed {
            line: line(&text),
            skill: None,
        };
        self.send(sent, Some(typed))?;
        Ok(self.goal_answer(&self.state.lock().unwrap()))
    }

    /// No turn follows the one that runs.
    pub fn pause_goal(&self) -> Result<Value, Problem> {
        let mut state = self.state.lock().unwrap();
        if !runs(&state) {
            return Err(Problem::invalid("no goal is running"));
        }
        self.halt(&mut state, "Paused by you".to_owned());
        Ok(self.goal_answer(&state))
    }

    pub fn resume_goal(&self) -> Result<Value, Problem> {
        let mut state = self.state.lock().unwrap();
        let goal = state.transcript.goal.as_ref();
        let goal = goal.ok_or_else(|| Problem::invalid("there is no goal"))?;
        match goal.state {
            goal::State::Running => return Err(Problem::invalid("the goal is running already")),
            goal::State::Reached => {
                return Err(Problem::invalid("the goal is reached: set a new one"));
            }
            _ => {}
        }
        let step = match &goal.verdict {
            // A limit stood between the judge's word and the turn.
            Some(Verdict::Continue { next_step, .. }) => next_step.clone(),
            _ => "Go on working toward the goal.".to_owned(),
        };
        self.go_on(&mut state);
        let text = format!("The person lets the goal go on.\n{step}");
        state.notes.push(Note {
            text,
            event: None,
            wakes: true,
        });
        if state.running.is_none() {
            self.start(&mut state, None);
        }
        Ok(self.goal_answer(&state))
    }

    pub fn clear_goal(&self) -> Value {
        let mut state = self.state.lock().unwrap();
        if runs(&state) {
            let text = "The person took the goal back. Finish what you have in hand, then do only what they ask.";
            state.notes.push(quiet_note(text));
        }
        stop_weighing(&mut state);
        if state.transcript.goal.is_some() {
            self.keep_goal(&mut state, None, None);
        }
        self.goal_answer(&state)
    }

    /// The limits of a goal that names none.
    pub(super) fn usual_limits(&self) -> GoalsLimits {
        GoalsLimits::default().with(&self.extensions.config().goal)
    }

    fn goal_answer(&self, state: &State) -> Value {
        json!({"goal": shown(state)})
    }

    // What the session does.

    pub(super) fn goal_of(&self, state: &State) -> Value {
        shown(state)
    }

    pub(super) fn goal_runs(&self, state: &State) -> bool {
        runs(state)
    }

    /// Write the goal down as it is now and show it; `note` is a line of the conversation's own.
    fn keep_goal(&self, state: &mut State, goal: Option<Goal>, note: Option<Value>) {
        let events = self.keep(state, Record::Goal { goal, note });
        for event in events {
            self.emit(&event.kind, event.payload);
        }
        self.goal_changed(state);
    }

    pub(super) fn goal_changed(&self, state: &State) {
        self.emit("goal.changed", json!({"goal": shown(state)}));
    }

    /// Change the goal, with its clock put right first.
    fn change(
        &self,
        state: &mut State,
        change: impl FnOnce(&mut Goal),
        note: Option<(&str, &str, &str)>,
    ) {
        let Some(mut goal) = state.transcript.goal.clone() else {
            return;
        };
        goal.clock(now_ms());
        change(&mut goal);
        let note = note.map(|(state, text, next_step)| {
            let mut note = json!({
                "state": state, "text": text, "turns": goal.used.turns, "ms": goal.used.ms,
                "cost_usd": goal.used.cost_usd, "cost_known": goal.cost_known, "at": goal.at,
            });
            if !next_step.is_empty() {
                note["next_step"] = json!(next_step);
            }
            note
        });
        self.keep_goal(state, Some(goal), note);
    }

    /// Pause the goal, and say why.
    fn halt(&self, state: &mut State, reason: String) {
        if !runs(state) {
            return;
        }
        stop_weighing(state);
        state.notes.push(quiet_note(PAUSED));
        let note = ("paused", reason.as_str(), "");
        let pause = |goal: &mut Goal| {
            goal.state = goal::State::Paused;
            goal.reason.clone_from(&reason);
        };
        self.change(state, pause, Some(note));
    }

    /// The person lets the goal run: what it may use is counted from here.
    pub(super) fn go_on(&self, state: &mut State) {
        state.pursuit.quiet = 0;
        state.notes.retain(|note| note.text != PAUSED);
        self.change(
            state,
            |goal| {
                goal.state = goal::State::Running;
                goal.reason.clear();
                goal.since = goal.used.clone();
            },
            None,
        );
    }

    /// The person's message answers what the judge asked.
    pub(super) fn answered(&self, state: &mut State) {
        let goal = state.transcript.goal.as_ref();
        if goal.is_some_and(|goal| goal.state == goal::State::Asking) {
            self.go_on(state);
        }
    }

    /// A turn begins: it counts, and whatever the judge was about to say is out of date.
    pub(super) fn goal_turn(&self, state: &mut State) {
        stop_weighing(state);
        state.pursuit.stepped = false;
        state.pursuit.acted = false;
        if runs(state) {
            self.change(state, |goal| goal.used.turns += 1, None);
        }
    }

    /// A turn is over. An interrupted or failed one pauses the goal: the person wanted it to stop, or
    /// the same would happen again.
    pub(super) fn goal_turn_ended(&self, state: &mut State, end: &End) {
        if !runs(state) || self.closed.is_cancelled() {
            return;
        }
        let quiet = state.pursuit.stepped && !state.pursuit.acted;
        state.pursuit.quiet = if quiet { state.pursuit.quiet + 1 } else { 0 };
        let over = state
            .transcript
            .goal
            .as_ref()
            .and_then(|goal| goal.over(now_ms()));
        match end {
            End::Completed => {}
            // The turn was not yet about this goal. Its message begins the next one, the first.
            End::Interrupted if unheard(state) => {
                self.change(state, |goal| goal.used.turns = 0, None);
            }
            // Its own limit ended the turn: what it came to may still be the goal.
            End::Limit if over.is_some() => {}
            End::Limit => self.halt(state, "A limit of this run is reached".to_owned()),
            End::Interrupted => self.halt(state, "Interrupted".to_owned()),
            End::Failed(problem) => {
                self.halt(state, format!("The turn failed: {}", problem.message));
            }
        }
    }

    /// A goal found running in a session that is taken up again does not start spending by itself.
    pub(super) fn rest(&self, state: &mut State) {
        let Some(goal) = state.transcript.goal.as_mut().filter(|goal| goal.runs()) else {
            return;
        };
        // Nothing ran since the last word of it.
        goal.at = now_ms();
        self.halt(state, "The conversation was opened again".to_owned());
    }

    /// The person took the conversation back to an earlier point.
    pub(super) fn goal_rewound(&self, state: &mut State) {
        self.halt(state, "The conversation was taken back".to_owned());
    }

    /// Something else begins, and the judge is asked after it.
    pub(super) fn call_off_judge(&self, state: &mut State) {
        stop_weighing(state);
    }

    /// The person took a message out of the queue. Without its own the agent does not know the goal.
    pub(super) fn goal_withdrawn(&self, state: &mut State, withdrawn: &Queued) {
        let goal = state.transcript.goal.as_ref().filter(|goal| goal.runs());
        if goal.is_some_and(|goal| withdrawn.display.as_ref() == Some(&line(&goal.text))) {
            self.keep_goal(state, None, None);
        }
    }

    /// Pause the goal for an interruption; false when none runs. One that was set during the turn
    /// and not heard yet is what the person wants instead of that turn, so it goes on.
    pub(super) fn interrupt_goal(&self, state: &mut State) -> bool {
        let goal = runs(state);
        if unheard(state) {
            return goal;
        }
        self.halt(state, "Interrupted".to_owned());
        goal
    }

    /// A command of the client runs in the background, or ended. The judge that waits for it is not
    /// woken here: an end the agent is told of begins a turn, and what came of it is judged.
    pub(super) fn command_changed(&self, id: &str, running: Option<&str>) {
        let commands = &mut self.state.lock().unwrap().pursuit.commands;
        match running {
            Some(command) => drop(commands.insert(id.to_owned(), command.to_owned())),
            None => drop(commands.remove(id)),
        }
    }

    /// Nothing runs: ask the judge, if a goal does.
    pub(super) fn weigh(&self) {
        let mut state = self.state.lock().unwrap();
        let busy = state.running.is_some() || state.pursuit.weighing.is_some();
        if busy || !runs(&state) || self.closed.is_cancelled() {
            return;
        }
        let cancel = self.closed.child_token();
        state.pursuit.weighing = Some(cancel.clone());
        state.pursuit.phase = "judging";
        drop(state);
        let session = self.arc();
        tokio::spawn(async move {
            tokio::select! {
                () = cancel.cancelled() => {}
                () = session.judge(&cancel) => {}
            }
        });
    }

    async fn judge(&self, cancel: &CancellationToken) {
        self.settle().await;
        let (goal, commands, history, model) = {
            let mut state = self.state.lock().unwrap();
            state.pursuit.phase = "judging";
            self.goal_changed(&state);
            let Some(goal) = state.transcript.goal.clone() else {
                return;
            };
            let commands: Vec<String> = state.pursuit.commands.values().cloned().collect();
            let history = state.transcript.history.clone();
            (goal, commands, history, state.choice.model.clone())
        };
        let commands: Vec<&String> = commands.iter().collect();
        let question = goal::question(&goal, &commands, &history);
        let verdict = self.verdict(&model, question, cancel).await;
        let mut state = self.state.lock().unwrap();
        // Under the lock: whoever began a turn or changed the goal has called it off.
        if cancel.is_cancelled() {
            return;
        }
        state.pursuit.weighing = None;
        match verdict {
            Ok(verdict) => self.follow(&mut state, verdict),
            Err(why) => self.halt(&mut state, format!("No verdict came: {why}")),
        }
    }

    /// Wait for what still works in the background: helpers as long as they take, commands for a
    /// while, since a server never ends. What comes back begins a turn, which calls this off.
    async fn settle(&self) {
        let began = now_ms();
        loop {
            let returned = self.returned.notified();
            tokio::pin!(returned);
            returned.as_mut().enable();
            let left = {
                let mut state = self.state.lock().unwrap();
                let pursuit = &state.pursuit;
                let running = pursuit.commands.keys();
                let awaited: Vec<String> = running
                    .filter(|id| !pursuit.outlasted.contains(*id))
                    .cloned()
                    .collect();
                let helpers = !state.background.is_empty();
                if !helpers && awaited.is_empty() {
                    return;
                }
                let goal = state.transcript.goal.as_ref();
                let patience = (!helpers).then_some(began + tuning::GOAL_COMMAND_PATIENCE_MS);
                let until = goal.and_then(Goal::ends).into_iter().chain(patience).min();
                let left = until.map(|until| until - now_ms());
                if left.is_some_and(|left| left <= 0) {
                    state.pursuit.outlasted.extend(awaited);
                    return;
                }
                if state.pursuit.phase != "waiting" {
                    state.pursuit.phase = "waiting";
                    self.goal_changed(&state);
                }
                left
            };
            let time = std::time::Duration::from_millis(left.unwrap_or(0) as u64);
            tokio::select! {
                () = returned => {}
                () = tokio::time::sleep(time), if left.is_some() => {}
            }
        }
    }

    /// One small request, and one more when its answer cannot be read.
    async fn verdict(
        &self,
        model: &str,
        question: String,
        cancel: &CancellationToken,
    ) -> Result<Verdict, String> {
        let small = self.small_model(model);
        let small = small.unwrap_or_else(|| model.to_owned());
        let key = format!("{}-goal", self.id);
        let opened = models::open(self.catalogue.as_ref(), &small, &key, None);
        let opened = opened.map_err(|problem| problem.message)?;
        let system = Message::text_message(MessageRole::System, prompt::GOAL_JUDGE.trim());
        let name = models::wire_name(&opened.model.id);
        let messages = vec![system, user_message(question)];
        let mut request = protocore::contracts::llm::LLMRequest::new(name, messages);
        let thinks = !opened.model.efforts.is_empty();
        let most = if thinks { 8_000 } else { 1_500 };
        request.max_tokens = opened.model.max_output_tokens.min(most);
        let agent = self.arc().agent(new_id(), cancel.clone());
        let mut why = String::new();
        for _ in 0..2 {
            match side::ask(&agent, &opened, request.clone(), "goal").await {
                Ok(answer) => match Verdict::read(&answer) {
                    Some(verdict) => return Ok(verdict),
                    None => "the judge's answer could not be read".clone_into(&mut why),
                },
                Err(failure) => {
                    why = models::problem_of(&failure, &opened.model.provider).message;
                }
            }
        }
        Err(why)
    }

    fn follow(&self, state: &mut State, verdict: Verdict) {
        use goal::State as To;
        let (to, name, said) = match &verdict {
            Verdict::Done { summary } => (To::Reached, "reached", summary),
            Verdict::Impossible { reason } => (To::Impossible, "impossible", reason),
            Verdict::Ask { question } => (To::Asking, "asking", question),
            Verdict::Continue { progress, .. } => (To::Running, "continue", progress),
        };
        let step = match &verdict {
            Verdict::Continue { next_step, .. } => next_step.as_str(),
            _ => "",
        };
        let keep = |goal: &mut Goal| {
            goal.state = to;
            if to != To::Running {
                goal.reason.clone_from(said);
            }
            goal.verdict = Some(verdict.clone());
        };
        self.change(state, keep, Some((name, said, step)));
        if step.is_empty() {
            return;
        }
        // Only here: a goal reached with the last of what it may use is reached.
        let spent = state.limits.gone(state.transcript.usage.cost_usd);
        let spent = spent.then(|| "A limit of this run is reached".to_owned());
        let goal = state.transcript.goal.as_ref();
        let stops = goal.and_then(|goal| goal.stops(now_ms(), state.pursuit.quiet));
        if let Some(why) = stops.or(spent) {
            self.halt(state, why);
            return;
        }
        state.notes.push(Note {
            text: format!("Goal step, from the judge:\n{step}"),
            event: None,
            wakes: true,
        });
        self.start(state, None);
        state.pursuit.stepped = true;
    }
}

fn stop_weighing(state: &mut State) {
    if let Some(weighing) = state.pursuit.weighing.take() {
        weighing.cancel();
    }
}

/// A fact that is told with the next request and begins none.
fn quiet_note(text: &str) -> Note {
    Note {
        text: text.to_owned(),
        event: None,
        wakes: false,
    }
}
