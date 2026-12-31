//! How a Teams tool fails, in words the model can act on.

use adk_core::{AdkError, ErrorCategory, ErrorComponent, RetryHint};

use crate::toolkits::DelegatedAuthorizationRequirement;
use crate::toolkits::families::microsoft_graph_common::GraphError;

#[derive(Debug)]
enum Cause {
    /// Graph refused the request, or did not answer a read.
    Graph(GraphError),
    /// The arguments cannot be used as they are.
    Input(String),
    /// No such team, channel, chat or person.
    NotFound(String),
    /// The change was sent and Graph gave no clear answer.
    Unclear(String),
    /// A read took longer than its limit.
    TooSlow,
}

#[derive(Debug)]
pub(super) struct TeamsError {
    cause: Cause,
    note: String,
}

pub(super) type TeamsResult<T> = Result<T, TeamsError>;

impl TeamsError {
    const fn of(cause: Cause) -> Self {
        Self {
            cause,
            note: String::new(),
        }
    }

    pub(super) fn input(message: impl Into<String>) -> Self {
        Self::of(Cause::Input(message.into()))
    }

    pub(super) fn not_found(message: impl Into<String>) -> Self {
        Self::of(Cause::NotFound(message.into()))
    }

    pub(super) fn unclear(message: impl Into<String>) -> Self {
        Self::of(Cause::Unclear(message.into()))
    }

    pub(super) const fn too_slow() -> Self {
        Self::of(Cause::TooSlow)
    }

    /// Add a sentence the caller knows and the failed call does not.
    pub(super) fn with_note(mut self, note: &str) -> Self {
        self.note = format!("{} {note}", self.note);
        self
    }

    /// The HTTP status Graph refused the request with.
    pub(super) const fn status(&self) -> Option<u16> {
        match &self.cause {
            Cause::Graph(error) => error.status(),
            _ => None,
        }
    }

    fn sentence(&self, text: &str) -> String {
        if self.note.is_empty() {
            text.to_owned()
        } else {
            format!("{}.{}", text.trim_end().trim_end_matches('.'), self.note)
        }
    }

    /// The error the tool raises. A rejected token is the sign-in request.
    pub(super) fn into_adk(
        self,
        requirement: &DelegatedAuthorizationRequirement,
        changes: bool,
    ) -> AdkError {
        let mut error = match &self.cause {
            Cause::Graph(graph) => {
                let mut error = graph.clone().into_adk(Some(requirement));
                if error.component != ErrorComponent::Tool {
                    return error;
                }
                error.message = self.sentence(&error.message);
                error
            }
            Cause::Input(text) => tool_error(
                ErrorCategory::InvalidInput,
                "teams.invalid_input",
                &self.sentence(text),
            ),
            Cause::NotFound(text) => tool_error(
                ErrorCategory::NotFound,
                "teams.not_found",
                &self.sentence(text),
            ),
            Cause::Unclear(text) => tool_error(
                ErrorCategory::Internal,
                "teams.outcome_unknown",
                &self.sentence(text),
            ),
            Cause::TooSlow => tool_error(
                ErrorCategory::Timeout,
                "teams.too_slow",
                "Microsoft Teams took too long to answer. Ask for less: a smaller limit, a shorter period or a chat ID in place of a name.",
            ),
        };
        if changes {
            // The model may decide to try again; the runtime never does.
            error.retry = RetryHint {
                should_retry: false,
                retry_after_ms: error.retry.retry_after_ms,
                max_attempts: Some(1),
            };
        }
        error
    }
}

fn tool_error(category: ErrorCategory, code: &'static str, message: &str) -> AdkError {
    AdkError::new(ErrorComponent::Tool, category, code, message).with_retry(RetryHint {
        should_retry: false,
        retry_after_ms: None,
        max_attempts: Some(1),
    })
}

impl From<GraphError> for TeamsError {
    fn from(error: GraphError) -> Self {
        Self::of(Cause::Graph(error))
    }
}
