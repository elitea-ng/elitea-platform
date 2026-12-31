//! What a person reads when the gateway refused a model call for good.
//!
//! [`final_refusal`] tells a refusal no retry can change (a budget that is
//! spent, a credential or a policy the gateway refused) from any other
//! failure. This module words it: the sentence of each kind is the one the
//! fault registry holds for the same refusal in the worker
//! (`runtime.model_budget_exhausted.*`, `runtime.model_access_denied`), so
//! the chat, the apps and the engines say one thing. An engine calls
//! [`in_plain_words`] where an error leaves it for a person, and
//! [`halts`] where it would otherwise try the next call.
//!
//! The technical text of the refusal (the status, the model, the upstream
//! words) is logged once and never shown.

use crate::transport::{BudgetScope, FinalRefusal, final_refusal};
use elitea_engine_core::errors::EngineError;
use elitea_faults::{Code, codes};

/// How many `": "` boundaries of a wrapped message are tried. An engine
/// puts what it was doing in front of the refusal (`Embedding the
/// repository with m failed: The member model budget is exhausted: …`), a
/// few levels at most.
const MAX_WRAPS: usize = 8;

/// The registry code whose sentence words `refusal`.
#[must_use]
pub const fn fault_code(refusal: FinalRefusal) -> Code {
    match refusal {
        FinalRefusal::Budget(BudgetScope::Member) => codes::RUNTIME_MODEL_BUDGET_EXHAUSTED_MEMBER,
        FinalRefusal::Budget(BudgetScope::Project) => codes::RUNTIME_MODEL_BUDGET_EXHAUSTED_PROJECT,
        FinalRefusal::Budget(BudgetScope::Provider) => {
            codes::RUNTIME_MODEL_BUDGET_EXHAUSTED_PROVIDER
        }
        FinalRefusal::Budget(BudgetScope::Unscoped) => {
            codes::RUNTIME_MODEL_BUDGET_EXHAUSTED_UNKNOWN
        }
        FinalRefusal::Credential | FinalRefusal::Forbidden => codes::RUNTIME_MODEL_ACCESS_DENIED,
    }
}

/// The sentence a person reads for `refusal`, from the fault registry.
#[must_use]
pub const fn sentence(refusal: FinalRefusal) -> &'static str {
    fault_code(refusal).sentence()
}

/// The [`FinalRefusal`] an error holds, also when the engine wrapped it
/// (`<what it was doing> failed: <the client's message>`). The client's own
/// wording is searched at the start of the message and after each `": "`,
/// a few levels deep.
#[must_use]
pub fn refusal_within(error: &EngineError) -> Option<FinalRefusal> {
    let message = error.message.as_str();
    std::iter::once(message)
        .chain(
            message
                .match_indices(": ")
                .take(MAX_WRAPS)
                .filter_map(|(at, separator)| message.get(at + separator.len()..)),
        )
        .find_map(|tail| final_refusal(&EngineError::new(error.error_type, tail)))
}

/// Whether `error` is a refusal no retry can change. A caller that makes
/// many calls in a row stops at the first one instead of asking again.
#[must_use]
pub fn halts(error: &EngineError) -> bool {
    refusal_within(error).is_some()
}

/// `error` as a person should read it: the registry sentence of the refusal
/// in place of the technical message; the same error type and code. Any
/// other error, a stop included, is returned as it is, and so is an error
/// that was worded already.
#[must_use]
pub fn in_plain_words(error: EngineError) -> EngineError {
    let Some(refusal) = refusal_within(&error) else {
        return error;
    };
    let code = fault_code(refusal);
    tracing::warn!(
        code = code.as_str(),
        detail = %error.message,
        "a model call was refused and no retry can change that"
    );
    EngineError {
        message: code.sentence().to_owned(),
        ..error
    }
}

/// The message of `error` as a person should read it, for a place that
/// writes the text into a result instead of returning the error.
#[must_use]
pub fn described(error: &EngineError) -> String {
    refusal_within(error).map_or_else(
        || error.wire_message().to_owned(),
        |refusal| sentence(refusal).to_owned(),
    )
}

#[cfg(test)]
mod tests {
    use super::*;
    use elitea_engine_core::errors::ErrorType;

    fn budget(head: &str) -> EngineError {
        EngineError::new(
            ErrorType::Value,
            format!("{head}: HTTP 402 for model 'm': spent"),
        )
    }

    fn kinds() -> Vec<(EngineError, FinalRefusal, &'static str)> {
        vec![
            (
                budget("The member model budget is exhausted"),
                FinalRefusal::Budget(BudgetScope::Member),
                "runtime.model_budget_exhausted.member",
            ),
            (
                budget("The project model budget is exhausted"),
                FinalRefusal::Budget(BudgetScope::Project),
                "runtime.model_budget_exhausted.project",
            ),
            (
                budget("The provider model quota is exhausted"),
                FinalRefusal::Budget(BudgetScope::Provider),
                "runtime.model_budget_exhausted.provider",
            ),
            (
                budget("The model budget is exhausted"),
                FinalRefusal::Budget(BudgetScope::Unscoped),
                "runtime.model_budget_exhausted.unknown",
            ),
            (
                EngineError::new(
                    ErrorType::Runtime,
                    "Chat inference refused: the gateway rejected the credential for model 'm' (HTTP 401)",
                ),
                FinalRefusal::Credential,
                "runtime.model_access_denied",
            ),
            (
                EngineError::new(
                    ErrorType::Runtime,
                    "Chat inference refused: the gateway rejected the credential for model 'm' (HTTP 403)",
                ),
                FinalRefusal::Forbidden,
                "runtime.model_access_denied",
            ),
        ]
    }

    #[test]
    fn every_kind_reads_as_its_registry_sentence() {
        for (error, refusal, code) in kinds() {
            assert_eq!(refusal_within(&error), Some(refusal), "{error}");
            assert_eq!(fault_code(refusal).as_str(), code);
            let said = in_plain_words(error.clone());
            let registered = Code::lookup(code).map(Code::sentence);
            assert_eq!(Some(said.message.as_str()), registered, "{code}");
            assert_eq!(said.error_type, error.error_type, "the type is kept");
            assert!(
                !said.message.contains("HTTP") && !said.message.contains("model 'm'"),
                "no technical text: {}",
                said.message
            );
            assert!(halts(&error));
            assert_eq!(described(&error), said.message);
        }
    }

    #[test]
    fn the_member_project_and_provider_sentences_differ() {
        let said: Vec<String> = kinds().into_iter().map(|(e, _, _)| described(&e)).collect();
        for (at, one) in said.iter().take(4).enumerate() {
            for other in said.iter().take(4).skip(at + 1) {
                assert_ne!(one, other);
            }
        }
    }

    #[test]
    fn a_wrapped_refusal_is_found_and_worded() {
        let wrapped = EngineError::new(
            ErrorType::Value,
            "Embedding the repository with qwen:7b failed: Page generation failed for Setup: The project model budget is exhausted: HTTP 402 for model 'm': spent",
        );
        assert_eq!(
            refusal_within(&wrapped),
            Some(FinalRefusal::Budget(BudgetScope::Project))
        );
        assert_eq!(
            in_plain_words(wrapped).message,
            sentence(FinalRefusal::Budget(BudgetScope::Project))
        );
    }

    #[test]
    fn any_other_failure_keeps_its_text() {
        for error in [
            EngineError::new(ErrorType::Runtime, "Chat inference failed: HTTP 502"),
            EngineError::new(ErrorType::Value, "a: b: c"),
            EngineError::cancelled(),
        ] {
            assert!(!halts(&error), "{error}");
            assert_eq!(in_plain_words(error.clone()), error);
            assert_eq!(described(&error), error.message);
        }
    }

    #[test]
    fn a_worded_error_is_not_worded_twice() {
        let once = in_plain_words(budget("The member model budget is exhausted"));
        assert_eq!(in_plain_words(once.clone()), once);
        assert!(!halts(&once));
    }
}
