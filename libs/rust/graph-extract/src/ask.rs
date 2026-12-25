//! Asking a model until it answers with JSON.
//!
//! The loop of the Inventory engine's `ask_json`, without its types: the
//! model call, the sorting of a failure and the wait between attempts are
//! closures of the caller, so the crate does no I/O and needs no runtime. A
//! caller that has an async runtime waits in its `pause` closure; a test
//! returns at once.

use crate::json::parse_model_json;
use serde_json::Value;
use std::future::Future;

/// Why a model call gave no usable answer after every attempt.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Unanswered<E> {
    /// A stop, or a refusal that ends the whole run: no attempt is made after
    /// it, and the caller passes the error on.
    Ended(E),
    /// The last attempt failed in a way a later run may not meet (a timeout,
    /// a busy model). The caller counts the chunk and reads it again later.
    Transient(String),
    /// The last attempt failed in a way a later run would meet too (an
    /// answer that is not JSON, a refused request): the chunk gives nothing
    /// and is not read again.
    Persistent(String),
}

/// The three closures of the caller that [`ask_json`] runs on.
///
/// * `ask` sends one prompt and gives the model's text. A caller that has a
///   stop flag checks it at the start of `ask` and answers with its stop
///   error.
/// * `classify` sorts a failed call into [`Unanswered`]; an
///   [`Unanswered::Ended`] it returns stops the loop at once.
/// * `pause` waits `attempt` attempts' worth of delay before the next try.
///   An `Err` from it ends the loop with [`Unanswered::Ended`] (a stop that
///   came during the wait).
#[derive(Debug, Clone, Copy)]
pub struct Model<A, C, P> {
    pub ask: A,
    pub classify: C,
    pub pause: P,
}

/// The model's answer as a list: an array as it is, `null` and an empty
/// object as nothing, anything else as one item.
#[must_use]
pub fn as_list(value: Value) -> Vec<Value> {
    match value {
        Value::Array(items) => items,
        Value::Null => Vec::new(),
        Value::Object(fields) if fields.is_empty() => Vec::new(),
        other => vec![other],
    }
}

/// Ask until a parsable answer or the attempts run out (at least one attempt
/// is always made). The prompt is sent as it is on every attempt.
///
/// # Errors
///
/// [`Unanswered`] when no attempt gave JSON, or at once when a failure is
/// classified as ending the run.
pub async fn ask_json<E, A, AF, C, P, PF>(
    model: &Model<A, C, P>,
    prompt: &str,
    attempts: u32,
) -> Result<Vec<Value>, Unanswered<E>>
where
    A: Fn(String) -> AF,
    AF: Future<Output = Result<String, E>>,
    C: Fn(E) -> Unanswered<E>,
    P: Fn(u32) -> PF,
    PF: Future<Output = Result<(), E>>,
{
    let mut last = Unanswered::Persistent(String::new());
    for attempt in 1..=attempts.max(1) {
        match (model.ask)(prompt.to_owned()).await {
            Ok(text) => match parse_model_json(&text) {
                Some(value) => return Ok(as_list(value)),
                None => last = Unanswered::Persistent("the answer is not JSON".to_owned()),
            },
            Err(error) => match (model.classify)(error) {
                ended @ Unanswered::Ended(_) => return Err(ended),
                other => last = other,
            },
        }
        if attempt < attempts
            && let Err(error) = (model.pause)(attempt).await
        {
            return Err(Unanswered::Ended(error));
        }
    }
    Err(last)
}
