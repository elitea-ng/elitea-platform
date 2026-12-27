//! The errors of the tool.

/// What went wrong.
#[derive(Debug, thiserror::Error)]
pub enum Error {
    /// The tool refuses the name or the address: it writes only to a test
    /// collection at an address that was named.
    #[error("refused: {0}")]
    Refused(String),
    /// The input is not a graph the layout can hold.
    #[error("invalid input: {0}")]
    Invalid(String),
    /// Qdrant, or the client, failed.
    #[error("qdrant {call} failed: {message}")]
    Qdrant {
        /// The call that failed.
        call: &'static str,
        /// The client's message.
        message: String,
    },
}

impl Error {
    pub(crate) fn qdrant(call: &'static str, error: &impl std::fmt::Display) -> Self {
        Self::Qdrant {
            call,
            message: error.to_string(),
        }
    }
}
