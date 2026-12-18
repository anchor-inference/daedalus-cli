//! Every number that decides what is sent to a model and how often. They are in one place because
//! they are guesses to be measured, and a measurement needs to find them.

use protocore::contracts::runtime_constants::{LoopConstants, ToolDeferralMode};

use crate::models::Model;

/// The share of the window that stays free for the answer and for the summary request itself.
const FREE_SHARE: f64 = 0.15;
const FREE_AT_LEAST: i64 = 16_000;
/// A small local window cannot spare sixteen thousand tokens.
const FREE_AT_MOST_SHARE: f64 = 0.4;

/// Old tool results are put out of the conversation above this share of the window…
pub const EVICT_ABOVE_SHARE: f64 = 0.5;
/// …at least this many at once, and only when they give back this share of the window: every
/// eviction makes the provider read the rest of the conversation anew, so it must be rare.
pub const EVICT_AT_LEAST: usize = 4;
pub const EVICT_WORTH_SHARE: f64 = 0.1;
/// The newest results stay: the agent is working with them.
pub const EVICT_KEEP_RECENT: usize = 6;
/// A result smaller than this costs less to keep than to mention.
pub const EVICT_MIN_TOKENS: i64 = 400;

/// What stays word for word after a summary.
const TAIL_SHARE: f64 = 0.1;
const TAIL_MIN: i64 = 10_000;
const TAIL_MAX: i64 = 25_000;
/// The person's own messages, kept beside the summary.
pub const KEPT_PROMPTS_CHARS: usize = 24_000;
pub const KEPT_FILES: usize = 60;

/// The most characters of a tool result a model reads (about ten thousand tokens). It binds what
/// the engine runs itself, MCP and web above all.
pub const RESULT_CHARS: usize = 40_000;
/// The same for the client's tools, which cut their own results where the meaning is known.
pub const CLIENT_RESULT_CHARS: usize = 160_000;

/// The list of skills in the system prompt. Descriptions are shortened to fit, names go last.
pub const SKILL_INDEX_CHARS: usize = 8_000;
/// The description of one agent in the list of them.
pub const AGENT_CHARS: usize = 400;
/// Tools outside the list are announced with a line on what each does, up to this many; more of them
/// by name alone, because `ToolSearch` finds them by what they do.
pub const DESCRIBED_TOOLS: usize = 30;
/// The most names an answer lists when a tool was not found.
pub const NAMED_TOOLS: usize = 40;

/// A `Stop` hook that wants more work is heard this many times in a row. One that never looks at
/// `stop_hook_active` would keep the turn going, and paid for, for ever.
pub const STOP_HOOK_ROUNDS: usize = 8;

/// An answer that does not fit the schema it must have is asked for again this often in a turn.
pub const ANSWER_CORRECTIONS: usize = 3;

/// The next prompt is predicted only when that costs at most this share of what the turn cost.
pub const SUGGESTION_SHARE: f64 = 0.02;
/// What it is predicted from: the beginning of the last prompt and the end of the answer, where the
/// agent says what comes next. The whole conversation, even read from the cache, would cost more than
/// the share in all but the dearest turns.
pub const SUGGESTION_PROMPT_CHARS: usize = 400;
pub const SUGGESTION_ANSWER_CHARS: usize = 1_200;
/// What such an answer is expected to take, for a model that thinks first and for one that does not.
pub const SUGGESTION_OUTPUT_TOKENS: [i64; 2] = [300, 25];
/// Anything longer is no prompt somebody would have typed.
pub const SUGGESTION_CHARS: usize = 120;

/// Agents of one conversation that can still be written to. Each keeps all it has read in memory.
pub const KEPT_HELPERS: usize = 20;

/// Session files that are searched before it is asked for the first time whether that is enough.
pub const SEARCH_FILES: usize = 32;
/// What a search shows of one conversation.
pub const SEARCH_PIECES: usize = 3;
pub const SEARCH_PIECE_CHARS: usize = 240;
/// What is read of a past conversation at once, and of one message among several.
pub const READ_CHARS: usize = 24_000;
pub const READ_MESSAGE_CHARS: usize = 3_000;

/// Side questions one conversation may have waiting, and how long each part of one may be.
pub const OPEN_QUESTIONS: usize = 6;
pub const QUESTION_CHARS: usize = 600;
pub const QUESTION_WHY_CHARS: usize = 1_500;
pub const QUESTION_OPTIONS: usize = 6;
pub const QUESTION_OPTION_CHARS: usize = 120;

/// What one goal may use before it pauses, where the person set nothing else: turns, minutes, dollars,
/// and turns in a row that called no tool. Twenty turns are a long afternoon's work for one goal; one
/// still going after them is more often going in circles than nearly there. An agent that only talks
/// comes no nearer, and the judge, which reads words, can be talked into one more turn.
pub const GOAL_TURNS: i64 = 20;
pub const GOAL_MINUTES: f64 = 180.0;
pub const GOAL_COST_USD: f64 = 5.0;
pub const GOAL_QUIET_TURNS: i64 = 3;
/// A goal rides in the conversation and in every request to the judge.
pub const GOAL_CHARS: usize = 4_000;
/// How long the judge waits for a command in the background to end. One that still runs then is most
/// likely a server, and is not waited for again.
pub const GOAL_COMMAND_PATIENCE_MS: i64 = 300_000;
/// What the judge reads of the conversation, from its end: of everything, of one text, of one result
/// and of one call's arguments.
pub const GOAL_READS_CHARS: usize = 30_000;
pub const GOAL_TEXT_CHARS: usize = 4_000;
pub const GOAL_RESULT_CHARS: usize = 2_000;
pub const GOAL_CALL_CHARS: usize = 500;

/// Remind the model at these counts of the same call in a row.
pub const REPEAT_REMINDERS: [usize; 3] = [3, 5, 8];

/// How often a model request is tried again, and how long to wait at most.
pub const RETRIES: u32 = 8;
const RETRY_FIRST_MS: u64 = 1_000;
const RETRY_MOST_MS: u64 = 60_000;

/// Shares of a limit at which the model is told how much remains.
pub const LIMIT_NOTICES: [f64; 3] = [0.5, 0.25, 0.1];
/// Kept back from a deadline for the last answer.
pub const LAST_ANSWER_MS: i64 = 30_000;
/// …but never more than this share of the whole time.
pub const LAST_ANSWER_SHARE: f64 = 0.1;

/// The output of a subagent's tool kept in the session file, for the screen only.
pub const CHILD_OUTPUT_CHARS: usize = 4_000;

/// A cached prefix shorter than this is not worth reporting as lost: providers do not cache it.
pub const CACHE_FLOOR_TOKENS: i64 = 2_048;

/// While a tool runs the cache is refreshed at this share of its entry's life: four minutes of five,
/// as Anthropic advises…
pub const REFRESH_AT_SHARE: f64 = 0.8;
/// …never sooner than this share after the wait began (ten seconds)…
pub const REFRESH_PAUSE_SHARE: f64 = 1.0 / 30.0;
/// …and given up after this one (half a minute).
pub const REFRESH_PATIENCE_SHARE: f64 = 0.1;

/// The fill at which the conversation is made smaller; `at` is the person's own choice, a share of the
/// window or a number of tokens. A number is kept for every model, and may be more than this one has.
pub fn compact_at(window: i64, at: Option<f64>) -> i64 {
    match at {
        Some(share) if share <= 1.0 => return (window as f64 * share) as i64,
        Some(tokens) => return (tokens as i64).min(compact_at(window, None)),
        None => {}
    }
    let free = ((window as f64 * FREE_SHARE) as i64)
        .max(FREE_AT_LEAST)
        .min((window as f64 * FREE_AT_MOST_SHARE) as i64);
    window - free
}

pub fn tail_tokens(window: i64) -> i64 {
    ((window as f64 * TAIL_SHARE) as i64)
        .clamp(TAIL_MIN, TAIL_MAX)
        .min(window / 4)
}

/// The pause before attempt `attempt` (the first retry is 1); what the server asked for wins.
pub fn backoff_ms(attempt: u32, asked: Option<u64>) -> u64 {
    let own = RETRY_FIRST_MS.saturating_mul(1 << attempt.saturating_sub(1).min(16));
    own.min(RETRY_MOST_MS)
        .max(asked.unwrap_or(0).min(10 * RETRY_MOST_MS))
}

/// The core's settings for an interactive coding agent.
///
/// The core was made to finish unattended runs: it caps tool calls, winds a run down, hides tools
/// and rewrites old messages to save room. Here the person decides when it is enough, and the
/// conversation must stay the bytes it was, so all of that is off. The engine makes room itself,
/// between two requests (`compact.rs`), and tries failed requests again itself (`agent.rs`).
pub fn constants(model: &Model) -> LoopConstants {
    const NEVER: i64 = 1_000_000_000;
    let window = model.context_window.max(8_000);
    let mut rc = LoopConstants::default();

    rc.model_context_window = window;
    rc.llm_output_max_tokens_ratio =
        (model.max_output_tokens as f64 / window as f64).clamp(0.001, 1.0);
    rc.llm_output_min_tokens = rc.llm_output_min_tokens.min(model.max_output_tokens.max(1));

    rc.max_turns_per_run = NEVER;
    rc.run_max_output_tokens_budget = 0;
    rc.leader_tool_call_soft_cap = 0;
    rc.subagent_tool_call_soft_cap = 0;
    rc.max_tool_calls_per_turn = 0;
    rc.max_total_tokens_per_tree = 0;
    rc.max_consecutive_tool_errors = NEVER;
    rc.tool_dispatch_consecutive_error_cap = NEVER;
    rc.tool_dispatch_string_type_terminal_cap = NEVER;
    // A tool may wait for the person, or be a test run of an hour; its own side keeps the clock.
    rc.tool_timeout_seconds = NEVER;

    rc.soft_stop_enabled = false;
    rc.agent_finalize_tool_as_terminal = false;
    rc.finalize_prose_gate_enabled = false;
    rc.delegated_answer_narration_split_enabled = false;
    rc.longfile_convergence_enabled = false;
    rc.loop_guard_enabled = false;
    rc.background_tasks_enabled = false;
    rc.rules_discovery_enabled = false;
    rc.llm_transient_error_retry_max_attempts = 0;

    rc.tool_deferral_mode = ToolDeferralMode::Off;
    rc.tool_surface_forced_pins = Vec::new();
    rc.tool_definitions_ratio = 1.0;
    rc.system_prompt_max_ratio = 1.0;

    rc.compaction_per_iteration_enabled = false;
    rc.compaction_emergency_proactive_enabled = false;
    rc.compaction_trigger_ratio = 1.0;
    rc.compaction_emergency_ratio = 1.0;
    rc.tool_result_truncation_ratio = 1.0;
    rc.tool_result_image_keep = None;
    rc
}
