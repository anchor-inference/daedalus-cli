//! What went wrong with a provider, in the words of the client protocol.

use std::time::Duration;

use protocore::contracts::llm::{LlmError, LlmErrorKind, ProviderFailureReason as Failure};
use protocore::ports::PortError;
use protocore_openai::provider::llm_error_of;
use serde::Serialize;

/// The protocol's `data.reason`, as far as a provider can cause it.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Reason {
    /// No key, a refused one, or an account that may not (or cannot pay to) use the model.
    Unauthorized,
    /// Too many requests or tokens.
    RateLimited,
    /// The provider has no capacity, or broke.
    Overloaded,
    /// The conversation does not fit the model.
    ContextTooLong,
    /// No answer: no connection, a timeout, a stream cut short.
    Unreachable,
    /// No such model, or no such provider.
    UnknownModel,
    /// The provider will not answer this request as it is, its own safety rules included.
    Invalid,
    /// Anything else.
    Internal,
}

impl Reason {
    /// The word the protocol uses.
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Unauthorized => "unauthorized",
            Self::RateLimited => "rate_limited",
            Self::Overloaded => "overloaded",
            Self::ContextTooLong => "context_too_long",
            Self::Unreachable => "unreachable",
            Self::UnknownModel => "unknown_model",
            Self::Invalid => "invalid",
            Self::Internal => "internal",
        }
    }
}

/// A failure of a provider.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
#[error("{message}")]
pub struct ProviderProblem {
    /// Which of the protocol's reasons it is.
    pub reason: Reason,
    /// The provider's id.
    pub provider: String,
    /// What a person reads. Holds no key.
    pub message: String,
    /// How long the provider asked to be left alone.
    pub retry_after: Option<Duration>,
}

impl ProviderProblem {
    /// A problem of `provider` that came with no wait.
    pub fn new(reason: Reason, provider: impl Into<String>, message: impl Into<String>) -> Self {
        Self {
            reason,
            provider: provider.into(),
            message: message.into(),
            retry_after: None,
        }
    }

    /// The problem behind an error a provider of this crate raised.
    pub fn from_llm(provider: &str, error: &LlmError) -> Self {
        let verdict = error.classified.as_ref();
        let reason = match error.kind {
            LlmErrorKind::ContextWindowExceeded => Reason::ContextTooLong,
            kind => match verdict.map(|verdict| verdict.reason) {
                Some(
                    Failure::Auth | Failure::AuthPermanent | Failure::Billing | Failure::Budget,
                ) => Reason::Unauthorized,
                Some(Failure::RateLimit) => Reason::RateLimited,
                Some(Failure::Overloaded | Failure::ServerError) => Reason::Overloaded,
                Some(Failure::ContextOverflow) => Reason::ContextTooLong,
                Some(Failure::Connection | Failure::Timeout) => Reason::Unreachable,
                Some(Failure::ModelNotFound) => Reason::UnknownModel,
                Some(
                    Failure::FormatError
                    | Failure::ImageTooLarge
                    | Failure::PayloadTooLarge
                    | Failure::ProviderPolicyBlocked
                    | Failure::ThinkingSignature,
                ) => Reason::Invalid,
                _ => match kind {
                    LlmErrorKind::RateLimit => Reason::RateLimited,
                    LlmErrorKind::Timeout | LlmErrorKind::StreamIdle => Reason::Unreachable,
                    _ => Reason::Internal,
                },
            },
        };
        Self {
            reason,
            provider: provider.to_owned(),
            message: error.message.clone(),
            retry_after: verdict
                .and_then(|verdict| verdict.retry_after_seconds)
                .and_then(|seconds| Duration::try_from_secs_f64(seconds).ok()),
        }
    }

    /// The problem behind an error that came through protocore's port.
    pub fn from_port(provider: &str, error: &PortError) -> Self {
        match llm_error_of(error) {
            Some(error) => Self::from_llm(provider, error),
            None => Self::new(Reason::Internal, provider, error.to_string()),
        }
    }
}
