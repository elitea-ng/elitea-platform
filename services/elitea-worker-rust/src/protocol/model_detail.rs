//! The model whose provider answered in a format the platform could not read
//! (issue #4114).
//!
//! A model answer the facade cannot parse (a malformed Anthropic stream, a
//! malformed `OpenAI` SSE stream, a response of the wrong type) ends with the
//! registered `ModelResponseUnreadable` sentence. The person needs to know
//! WHICH model, because the fix is a different model or a provider setting,
//! and a run can call several models (nested agents, pipeline nodes). The
//! name is the run's own configuration, never provider text.
//!
//! The facade that raised the failure knows the name. It travels two ways:
//!
//! - on the error itself (`details.metadata`), for a nested agent's failure
//!   that its parent model reads as data;
//! - in a slot keyed by the run's execution id, for the run's terminal, whose
//!   failure is a `Copy` kind by the time the frame is built (the same shape
//!   as [`super::terminal_detail`]).
//!
//! The name rides after the registered sentence and [`SEPARATOR`]; Main
//! admits exactly that shape (`outputapp.SafeMessageAdmitted`). Either way it
//! is a courtesy: whatever cannot be read leaves the registered sentence alone.

use std::collections::VecDeque;
use std::sync::{Mutex, OnceLock};

use adk_rust::{AdkError, LlmResponseStream};

/// What follows the registered sentence, before the model name. Main's
/// `ModelNameDetailSeparator` is the same text.
pub const SEPARATOR: &str = "\n\nModel: ";

/// The most characters of a model name a failure carries. Main's
/// `MaxModelNameDetailRunes` is the same number.
pub const MAX_MODEL_CHARS: usize = 200;

/// The error metadata key the facade names the model under.
const MODEL_METADATA_KEY: &str = "elitea.model";

/// The upstream codes of an answer the platform could not read: the native
/// Anthropic stream and the OpenAI-compatible stream that do not parse.
pub(crate) const UNREADABLE_CODES: [&str; 3] = [
    "anthropic_gateway.invalid_stream",
    "model_gateway.invalid_sse",
    "model_gateway.response_type",
];

/// How many runs may wait for their terminal at once; the oldest is dropped.
const MAX_WAITING_RUNS: usize = 256;

fn registry() -> &'static Mutex<VecDeque<(String, String)>> {
    static REGISTRY: OnceLock<Mutex<VecDeque<(String, String)>>> = OnceLock::new();
    REGISTRY.get_or_init(|| Mutex::new(VecDeque::new()))
}

/// The model name as bounded single-line text, or `None` when nothing is left.
#[must_use]
pub fn bounded(raw: &str) -> Option<String> {
    let clean: String = raw.chars().filter(|c| !c.is_control()).collect();
    let kept: String = clean.trim().chars().take(MAX_MODEL_CHARS).collect();
    // Cut at the bound, the name can end in a space Main refuses.
    let kept = kept.trim_end();
    (!kept.is_empty()).then(|| kept.to_owned())
}

/// Remember the model whose answer could not be read in this run, replacing
/// what was remembered: the latest unreadable answer is the one that ended it.
pub fn note(execution_id: &str, model: &str) {
    let Some(model) = bounded(model) else {
        return;
    };
    if let Ok(mut waiting) = registry().lock() {
        waiting.retain(|(run, _)| run != execution_id);
        while waiting.len() >= MAX_WAITING_RUNS {
            waiting.pop_front();
        }
        waiting.push_back((execution_id.to_owned(), model));
    }
}

/// The model this run's unreadable answer came from, if one was noted, left
/// in the slot. Production reads it once, with [`take`].
#[cfg(test)]
#[must_use]
pub fn noted(execution_id: &str) -> Option<String> {
    let waiting = registry().lock().ok()?;
    waiting
        .iter()
        .find(|(run, _)| run == execution_id)
        .map(|(_, model)| model.clone())
}

/// The model this run's unreadable answer came from, removed from the slot so
/// a later failure of the same run is never labelled with it.
#[must_use]
pub fn take(execution_id: &str) -> Option<String> {
    let mut waiting = registry().lock().ok()?;
    let position = waiting.iter().position(|(run, _)| run == execution_id)?;
    waiting.remove(position).map(|(_, model)| model)
}

/// The registered sentence with the model name after it.
#[must_use]
pub fn with_model(sentence: &str, model: &str) -> String {
    format!("{sentence}{SEPARATOR}{model}")
}

/// The model name when `message` is `sentence` followed by it, as Main admits
/// it: the exact separator, then non-empty bounded single-line text.
#[must_use]
pub fn model_of<'a>(message: &'a str, sentence: &str) -> Option<&'a str> {
    let model = message.strip_prefix(sentence)?.strip_prefix(SEPARATOR)?;
    (!model.trim().is_empty()
        && model.trim() == model
        && model.chars().count() <= MAX_MODEL_CHARS
        && !model.chars().any(char::is_control))
    .then_some(model)
}

/// Name `model` on an unreadable-answer `error` of run `execution_id`: on the
/// error and in the run's slot. Any other error passes through untouched.
pub(crate) fn name_unreadable(mut error: AdkError, execution_id: &str, model: &str) -> AdkError {
    if UNREADABLE_CODES.contains(&error.code)
        && let Some(name) = bounded(model)
    {
        note(execution_id, &name);
        error.details.metadata.insert(
            MODEL_METADATA_KEY.to_owned(),
            serde_json::Value::String(name),
        );
    }
    error
}

/// Name `model` on the unreadable-answer error a facade call or its stream
/// ends with ([`name_unreadable`]).
pub(crate) fn named(
    result: Result<LlmResponseStream, AdkError>,
    execution_id: &str,
    model: &str,
) -> Result<LlmResponseStream, AdkError> {
    use adk_rust::futures::StreamExt as _;
    let stream = result.map_err(|error| name_unreadable(error, execution_id, model))?;
    let execution_id = execution_id.to_owned();
    let model = model.to_owned();
    Ok(Box::pin(stream.map(move |item| {
        item.map_err(|error| name_unreadable(error, &execution_id, &model))
    })))
}

/// The model an unreadable-answer error names, if the facade named one.
#[must_use]
pub(crate) fn model_in(error: &AdkError) -> Option<String> {
    error
        .details
        .metadata
        .get(MODEL_METADATA_KEY)
        .and_then(serde_json::Value::as_str)
        .and_then(bounded)
}

#[cfg(test)]
mod tests {
    use super::*;
    use adk_rust::{ErrorCategory, ErrorComponent};

    #[test]
    fn a_name_is_cleaned_and_bounded() {
        assert_eq!(
            bounded(" global.anthropic.\u{1b}claude-haiku-5-5\n").as_deref(),
            Some("global.anthropic.claude-haiku-5-5")
        );
        assert_eq!(bounded(" \n "), None);
        assert_eq!(
            bounded(&"m".repeat(500)).unwrap().chars().count(),
            MAX_MODEL_CHARS
        );
        // Cut at the bound right after a space: the name never ends in one.
        let cut = bounded(&format!("{} tail", "m".repeat(MAX_MODEL_CHARS - 1))).unwrap();
        assert_eq!(cut, "m".repeat(MAX_MODEL_CHARS - 1));
        let message = with_model("S.", &cut);
        assert_eq!(model_of(&message, "S."), Some(cut.as_str()));
    }

    #[test]
    fn the_shape_round_trips_and_nothing_else_does() {
        let sentence = "The sentence.";
        let message = with_model(sentence, "gpt-6-luna");
        assert_eq!(model_of(&message, sentence), Some("gpt-6-luna"));
        assert_eq!(model_of(sentence, sentence), None);
        assert_eq!(model_of(&with_model(sentence, " "), sentence), None);
        assert_eq!(model_of(&with_model(sentence, "a\nb"), sentence), None);
        assert_eq!(model_of(&with_model("Other.", "m"), sentence), None);
        assert_eq!(
            model_of(
                &with_model(sentence, &"m".repeat(MAX_MODEL_CHARS + 1)),
                sentence
            ),
            None
        );
    }

    #[test]
    fn only_an_unreadable_answer_is_named() {
        let unreadable = AdkError::new(
            ErrorComponent::Model,
            ErrorCategory::Unavailable,
            "anthropic_gateway.invalid_stream",
            "the native Anthropic stream is malformed",
        );
        let named = name_unreadable(unreadable, "run-4114", "global.anthropic.claude-haiku-5-5");
        assert_eq!(
            model_in(&named).as_deref(),
            Some("global.anthropic.claude-haiku-5-5")
        );
        assert_eq!(
            noted("run-4114").as_deref(),
            Some("global.anthropic.claude-haiku-5-5")
        );
        assert_eq!(
            take("run-4114").as_deref(),
            Some("global.anthropic.claude-haiku-5-5")
        );
        assert_eq!(noted("run-4114"), None, "taking clears the run's slot");

        let other = AdkError::new(
            ErrorComponent::Model,
            ErrorCategory::Unavailable,
            "model_gateway.transport",
            "the model gateway transport failed",
        );
        let passed = name_unreadable(other, "run-4114-other", "gpt-6-luna");
        assert_eq!(model_in(&passed), None);
        assert_eq!(noted("run-4114-other"), None);
    }
}
