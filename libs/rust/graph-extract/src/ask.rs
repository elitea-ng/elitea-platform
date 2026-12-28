//! Asking a model until it answers with JSON.
//!
//! The loop of the Inventory engine's `ask_json`, without its types: the
//! model call, the sorting of a failure and the wait between attempts are
//! closures of the caller, so the crate does no I/O and needs no runtime. A
//! caller that has an async runtime waits in its `pause` closure; a test
//! returns at once.

use crate::json::parse_model_json;
use serde_json::{Map, Value};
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

/// The items of an answer that wrapped its list in one object: `{"entities":
/// [...]}`, or the same inside a copy of the schema (`{"type": "object",
/// "properties": {"entities": [...]}}`). Only an answer of exactly one
/// object that is not an item itself (`is_item`) is unwrapped, and only
/// when exactly one of `keys` holds a list, at the top or, when none of
/// `keys` is at the top, inside `properties`. Any other answer, an
/// ambiguous one included, is returned as it is.
#[must_use]
pub fn unwrap_list(
    answer: Vec<Value>,
    keys: &[&str],
    is_item: impl Fn(&Value) -> bool,
) -> Vec<Value> {
    if answer.len() != 1 || is_item(&answer[0]) {
        return answer;
    }
    let Value::Object(object) = &answer[0] else {
        return answer;
    };
    if let Some(list) = only_list(object, keys) {
        return list;
    }
    if keys.iter().any(|key| object.contains_key(*key)) {
        return answer;
    }
    if let Some(Value::Object(inner)) = object.get("properties")
        && let Some(list) = only_list(inner, keys)
    {
        return list;
    }
    answer
}

/// The list under the one of `keys` that `fields` has (`null` is an empty
/// list); `None` when it has none, more than one, or a value that is neither
/// (a string, an object: the wrong form).
fn only_list(fields: &Map<String, Value>, keys: &[&str]) -> Option<Vec<Value>> {
    let mut present = keys.iter().filter_map(|key| fields.get(*key));
    let first = present.next()?;
    if present.next().is_some() {
        return None;
    }
    match first {
        Value::Array(list) => Some(list.clone()),
        // `null` for a list is nothing, as it is in an answer's own lists.
        Value::Null => Some(Vec::new()),
        _ => None,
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
    ask_checked(model, prompt, attempts, Ok).await
}

/// [`ask_json`], and the answer must also have the form the caller expects.
///
/// `check` gets the answer as a list ([`as_list`]) and gives the items to
/// use, or the reason the form is wrong. A wrong form is a failed attempt
/// like an answer that is not JSON: the prompt is sent again while attempts
/// are left, and when none is, the result is [`Unanswered::Persistent`]
/// with the reason. An empty list is an honest answer; whether it passes is
/// up to `check`.
///
/// # Errors
///
/// [`Unanswered`] when no attempt gave an answer of the right form, or at
/// once when a failure is classified as ending the run.
pub async fn ask_checked<E, A, AF, C, P, PF, K>(
    model: &Model<A, C, P>,
    prompt: &str,
    attempts: u32,
    check: K,
) -> Result<Vec<Value>, Unanswered<E>>
where
    A: Fn(String) -> AF,
    AF: Future<Output = Result<String, E>>,
    C: Fn(E) -> Unanswered<E>,
    P: Fn(u32) -> PF,
    PF: Future<Output = Result<(), E>>,
    K: Fn(Vec<Value>) -> Result<Vec<Value>, String>,
{
    let mut last = Unanswered::Persistent(String::new());
    for attempt in 1..=attempts.max(1) {
        match (model.ask)(prompt.to_owned()).await {
            Ok(text) => match parse_model_json(&text) {
                Some(value) => match check(as_list(value)) {
                    Ok(items) => return Ok(items),
                    Err(reason) => {
                        last = Unanswered::Persistent(format!(
                            "the answer has the wrong form: {reason}"
                        ));
                    }
                },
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
