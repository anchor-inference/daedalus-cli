//! Questions that do not stop the work.
//!
//! An agent picks up small questions on its way that are the person's to settle and block nothing:
//! which of two names reads better, whether an old script may go. `AskUser` holds the turn until it is
//! answered, which is right for what the agent cannot go on without and wrong for these. They are left
//! in a list, the person answers when they like, and the answers come to the agent as one message.
//!
//! The list is a record of the session file, like the plan: a conversation that is taken up again, or
//! copied, has its questions, and one that is deleted or rewound loses them with everything else.

use serde::{Deserialize, Serialize};
use serde_json::{Value, json};

use crate::tuning;

#[derive(Clone, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct Question {
    pub id: String,
    pub question: String,
    /// What hangs on it, or what the agent assumes until it is answered.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub why: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub options: Vec<String>,
    pub at: i64,
    /// The turn it was asked in: it goes with the turn when the person stops that one.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub run: String,
    /// What the person said. It stays in the file until the agent has read it, so that the end of the
    /// program between the two loses nothing.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub reply: Option<Reply>,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Reply {
    Said(String),
    /// The agent is to choose.
    Decide,
    /// Put aside: nobody wants to spend a turn on it.
    Dismissed,
}

#[derive(Clone, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct Questions {
    pub items: Vec<Question>,
    /// How many were ever asked, for the name of the next one.
    pub asked: u32,
}

/// The person's answer to one of them.
#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub struct Answer {
    pub id: String,
    pub selected: Vec<String>,
    pub text: String,
    pub decide: bool,
    pub dismiss: bool,
}

impl Answer {
    fn reply(&self) -> Option<Reply> {
        if self.dismiss {
            return Some(Reply::Dismissed);
        }
        if self.decide {
            return Some(Reply::Decide);
        }
        let chosen = self.selected.join(", ");
        let said = match (chosen.trim(), self.text.trim()) {
            ("", text) => text.to_owned(),
            (chosen, "") => chosen.to_owned(),
            (chosen, text) => format!("{chosen}: {text}"),
        };
        (!said.is_empty()).then_some(Reply::Said(said))
    }
}

fn one_line(text: &str) -> String {
    text.split_whitespace().collect::<Vec<_>>().join(" ")
}

impl Questions {
    /// Those the person has not answered.
    pub fn open(&self) -> impl Iterator<Item = &Question> {
        self.items.iter().filter(|it| it.reply.is_none())
    }

    fn listed(&self) -> String {
        let lines = self.open().map(|it| format!("[{}] {}", it.id, it.question));
        lines.collect::<Vec<_>>().join("\n")
    }

    /// Add one. The error says what the agent should do instead.
    pub fn ask(
        &mut self,
        question: &str,
        why: &str,
        options: &[String],
        run: &str,
        at: i64,
    ) -> Result<String, String> {
        let (question, why) = (one_line(question), why.trim());
        if question.is_empty() {
            return Err("`question` is missing".to_owned());
        }
        let long = |text: &str, most: usize| text.chars().count() > most;
        if long(&question, tuning::QUESTION_CHARS) {
            let most = tuning::QUESTION_CHARS;
            return Err(format!(
                "keep the question to {most} characters and put the background into `why`"
            ));
        }
        if long(why, tuning::QUESTION_WHY_CHARS) {
            let most = tuning::QUESTION_WHY_CHARS;
            return Err(format!("`why` may have {most} characters"));
        }
        let mut offered: Vec<String> = Vec::new();
        for option in options.iter().map(|option| one_line(option)) {
            if !option.is_empty() && !offered.contains(&option) {
                offered.push(option);
            }
        }
        let (most, chars) = (tuning::QUESTION_OPTIONS, tuning::QUESTION_OPTION_CHARS);
        if offered.len() > most || offered.iter().any(|option| long(option, chars)) {
            return Err(format!("at most {most} options of {chars} characters each"));
        }
        let same = |it: &&Question| it.question.to_lowercase() == question.to_lowercase();
        if let Some(same) = self.open().find(same) {
            return Err(format!("that question waits already as [{}]", same.id));
        }
        // A handful is what a person answers between two other things. More is an agent that asks about
        // everything instead of deciding.
        if self.open().count() >= tuning::OPEN_QUESTIONS {
            return Err(format!(
                "{} questions wait already. Take back those you have settled with DropSideQuestion, or decide this one yourself:\n{}",
                tuning::OPEN_QUESTIONS,
                self.listed()
            ));
        }
        self.asked += 1;
        let id = format!("q{}", self.asked);
        self.items.push(Question {
            id: id.clone(),
            question,
            why: why.to_owned(),
            options: offered,
            at,
            run: run.to_owned(),
            reply: None,
        });
        Ok(id)
    }

    /// Take back those named, and say what became of each.
    pub fn withdraw(&mut self, ids: &[String]) -> Result<String, String> {
        let mut gone = Vec::new();
        let mut lines = Vec::new();
        for id in ids {
            let id = id.trim().trim_matches(['[', ']']).to_lowercase();
            match self.items.iter().position(|it| it.id == id) {
                Some(at) if self.items[at].reply.is_none() => {
                    self.items.remove(at);
                    gone.push(format!("[{id}]"));
                }
                Some(_) => lines.push(format!("[{id}] was answered; you will read it in a moment")),
                None => lines.push(format!("[{id}] does not wait")),
            }
        }
        if gone.is_empty() && lines.is_empty() {
            return Err("name the questions by their ids, such as q1".to_owned());
        }
        if !gone.is_empty() {
            lines.insert(0, format!("taken back: {}", gone.join(", ")));
        }
        let text = lines.join("\n");
        if gone.is_empty() { Err(text) } else { Ok(text) }
    }

    /// Those a turn left open that the person has stopped. They ended the work the question was about,
    /// and it would go on asking them about it.
    pub fn withdraw_run(&mut self, run: &str) -> Vec<Question> {
        let of_it = |it: &Question| it.reply.is_none() && !it.run.is_empty() && it.run == run;
        let (gone, kept) = std::mem::take(&mut self.items).into_iter().partition(of_it);
        self.items = kept;
        gone
    }

    /// Put the person's answers in, and give back the questions they answer. One that was taken back
    /// in the meantime is passed over; an error when that is all there was.
    pub fn answer(&mut self, answers: &[Answer]) -> Result<Vec<Question>, String> {
        let mut answered = Vec::new();
        for answer in answers {
            let waiting = |it: &&mut Question| it.id == answer.id && it.reply.is_none();
            if let Some(question) = self.items.iter_mut().find(waiting)
                && let Some(reply) = answer.reply()
            {
                question.reply = Some(reply);
                answered.push(question.clone());
            }
        }
        if answered.is_empty() {
            return Err("this question no longer waits for an answer".to_owned());
        }
        Ok(answered)
    }

    /// What the agent is told when it may have forgotten what it asked.
    pub fn told(&self) -> Option<String> {
        let listed = self.listed();
        (!listed.is_empty()).then(|| {
            format!("Side questions of yours that still wait for the person's answer:\n{listed}")
        })
    }
}

/// The message that carries answers to the agent. Each question stands beside its answer, so that it
/// can be read without a memory of having asked.
pub fn answers_told(answered: &[Question]) -> String {
    let mut lines = vec!["The person's answers to your side questions:".to_owned()];
    for question in answered {
        let said = match &question.reply {
            Some(Reply::Said(said)) => format!("Answer: {said}"),
            Some(Reply::Decide) => {
                "They leave it to you. Decide, and say at the end what you chose.".to_owned()
            }
            Some(Reply::Dismissed) => {
                "They put it aside without an answer. Decide yourself if you must.".to_owned()
            }
            None => continue,
        };
        lines.push(format!("[{}] {}\n{said}", question.id, question.question));
    }
    lines.join("\n\n")
}

/// Whether answers are worth a turn of their own: something was said. What is only put aside is told
/// with the next message.
pub fn wake(answered: &[Question]) -> bool {
    let dismissed = |it: &Question| it.reply == Some(Reply::Dismissed);
    !answered.iter().all(dismissed)
}

/// The same for the screen, live and in a replayed history: nothing when all were put aside.
pub fn answers_shown(answered: &[Question]) -> Option<Value> {
    let shown: Vec<Value> = answered
        .iter()
        .filter_map(|it| {
            let answer = match it.reply.as_ref()? {
                Reply::Said(said) => said.as_str(),
                Reply::Decide => "You decide",
                Reply::Dismissed => return None,
            };
            Some(json!({"id": it.id, "question": it.question, "answer": answer}))
        })
        .collect();
    (!shown.is_empty()).then(|| json!({"answers": shown}))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn asked(questions: &mut Questions, text: &str) -> Result<String, String> {
        questions.ask(text, "", &[], "run", 1)
    }

    #[test]
    fn a_few_wait_at_once_and_none_twice() {
        let mut questions = Questions::default();
        for number in 1..=tuning::OPEN_QUESTIONS {
            let id = asked(&mut questions, &format!("Question {number}?")).unwrap();
            assert_eq!(id, format!("q{number}"));
        }
        assert!(
            asked(&mut questions, "question  2?")
                .unwrap_err()
                .contains("[q2]")
        );
        let full = asked(&mut questions, "One more?").unwrap_err();
        assert!(full.contains("[q6] Question 6?"), "{full}");
        let gone = questions.withdraw(&["[q2]".into(), "q9".into()]).unwrap();
        assert_eq!(gone, "taken back: [q2]\n[q9] does not wait");
        // A name is never used again: an answer could reach the wrong question.
        assert_eq!(asked(&mut questions, "One more?").unwrap(), "q7");
    }

    #[test]
    fn answers_are_told_beside_their_questions() {
        let mut questions = Questions::default();
        for text in ["Which name?", "May it go?", "Which colour?"] {
            asked(&mut questions, text).unwrap();
        }
        let answers: Vec<Answer> = serde_json::from_value(json!([
            {"id": "q1", "selected": ["--here"], "text": "as in git"},
            {"id": "q2", "decide": true}, {"id": "q3", "dismiss": true}, {"id": "q8", "text": "x"},
        ]))
        .unwrap();
        let answered = questions.answer(&answers).unwrap();
        let told = answers_told(&answered);
        assert!(told.contains("[q1] Which name?\nAnswer: --here: as in git"));
        assert!(told.contains("[q2] May it go?\nThey leave it to you"));
        assert!(wake(&answered) && !wake(&answered[2..]));
        let shown = answers_shown(&answered).unwrap();
        assert_eq!(shown["answers"].as_array().unwrap().len(), 2);
        assert_eq!(questions.open().count(), 0);
        assert!(questions.answer(&answers).is_err(), "they are answered");
    }

    #[test]
    fn a_stopped_turn_takes_its_own_questions_along() {
        let mut questions = Questions::default();
        questions.ask("Old?", "", &[], "first", 1).unwrap();
        questions.ask("New?", "", &[], "second", 2).unwrap();
        let gone = questions.withdraw_run("second");
        assert_eq!(
            (gone.len(), questions.told().unwrap().contains("Old?")),
            (1, true)
        );
    }
}
