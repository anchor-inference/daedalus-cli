//! The limits a caller may set: what the model is told of them, and when they end a turn.

use crate::prompt;
use crate::protocol::{OpenParams, now_ms};
use crate::tuning;

#[derive(Debug, Default)]
pub struct Limits {
    pub steps: Option<i64>,
    cost: Option<f64>,
    /// When the session opened, and the moment it must be done.
    time: Option<(i64, i64)>,
    /// How many of the notices were given, for time and for cost.
    told: (usize, usize),
    /// The dearest request so far: the last answer will cost about as much.
    dearest: f64,
}

impl Limits {
    pub fn new(params: &OpenParams) -> Self {
        Self {
            steps: params.max_turns.filter(|steps| *steps > 0),
            cost: params.max_cost_usd.filter(|cost| *cost > 0.0),
            time: params.deadline_ms.map(|end| (now_ms(), end)),
            ..Self::default()
        }
    }

    pub fn paid(&mut self, cost: f64) {
        self.dearest = self.dearest.max(cost);
    }

    /// When tools are cut for the last answer, and when everything ends.
    pub fn deadlines(&self) -> Option<(i64, i64)> {
        let (began, end) = self.time?;
        let share = ((end - began) as f64 * tuning::LAST_ANSWER_SHARE) as i64;
        Some((end - share.clamp(0, tuning::LAST_ANSWER_MS), end))
    }

    /// Whether `more` can be paid after `cost` and still leave enough for a last answer.
    pub fn affords(&self, cost: f64, more: f64) -> bool {
        self.cost
            .is_none_or(|most| cost + more + self.dearest < most)
    }

    /// Which limit is used up altogether.
    pub fn passed(&self, steps: i64, cost: f64) -> bool {
        self.steps.is_some_and(|most| steps >= most)
            || self.cost.is_some_and(|most| cost >= most)
            || self.time.is_some_and(|(_, end)| now_ms() >= end)
    }

    /// Whether money or time do not last for another turn.
    pub fn gone(&self, cost: f64) -> bool {
        !self.affords(cost, 0.0) || self.deadlines().is_some_and(|(last, _)| now_ms() >= last)
    }

    /// The request for a last answer, when the next one must be that.
    pub fn last_answer(&self, steps: i64, cost: f64) -> Option<String> {
        let limit = if self.steps.is_some_and(|most| steps + 1 >= most) {
            "The limit on the number of steps is reached"
        } else if self.cost.is_some_and(|most| cost + self.dearest >= most) {
            "The cost limit is reached"
        } else if self.deadlines().is_some_and(|(last, _)| now_ms() >= last) {
            "The time limit is reached"
        } else {
            return None;
        };
        Some(prompt::LAST_ANSWER.trim().replace("{limit}", limit))
    }

    /// Whether a share of time or money was passed that was not told yet.
    pub fn due(&self, cost: f64) -> bool {
        let (time, money) = self.counts(cost);
        time > self.told.0 || money > self.told.1
    }

    fn counts(&self, cost: f64) -> (usize, usize) {
        let passed = |left: f64| {
            tuning::LIMIT_NOTICES
                .iter()
                .filter(|at| left <= **at)
                .count()
        };
        let time = self.time.map_or(0, |(began, end)| {
            passed((end - now_ms()) as f64 / (end - began).max(1) as f64)
        });
        let money = self.cost.map_or(0, |most| passed(1.0 - cost / most));
        (time, money)
    }

    /// The notice that is due, marked as given.
    pub fn notice(&mut self, cost: f64) -> Option<String> {
        if !self.due(cost) {
            return None;
        }
        let (time, money) = self.counts(cost);
        let mut told = Vec::new();
        if let (true, Some((began, end))) = (time > self.told.0, self.time) {
            let left = (end - now_ms()).max(0) / 1000;
            told.push(format!("{left} s of {} s remain.", (end - began) / 1000));
        }
        if let (true, Some(most)) = (money > self.told.1, self.cost) {
            told.push(format!(
                "${:.2} of ${most:.2} remain.",
                (most - cost).max(0.0)
            ));
        }
        self.told = (time.max(self.told.0), money.max(self.told.1));
        Some(format!(
            "{} Plan the rest so that the most important part is done and checked before that.",
            told.join(" ")
        ))
    }
}
