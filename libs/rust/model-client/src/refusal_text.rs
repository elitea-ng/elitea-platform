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

use crate::transport::{BudgetScope, FinalRefusal, admission_refusal, final_refusal};
use elitea_engine_core::errors::EngineError;
use elitea_faults::{Code, codes};
use std::sync::Arc;
use std::sync::atomic::{AtomicU32, Ordering};
use std::time::Duration;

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

/// Words a client of the gateway writes into an error before any upstream
/// text: the model of the call (`for model '…'`), the kind of call
/// (`… inference …`), the busy and timeout wordings. Whatever follows such
/// words may be an upstream body, which can quote anything, so a refusal is
/// not read after them.
const CLIENT_WORDS: [&str; 5] = [
    "model '",
    " inference ",
    "The model service",
    "model gateway",
    "(HTTP ",
];

/// The tails of `message` a refusal may start at: the whole message, and
/// after each `": "` while the text before it is the engine's own (what it
/// was doing: `Embedding the repository with m failed`), never past a word
/// the gateway client wrote ([`CLIENT_WORDS`]), where an upstream body could
/// begin.
fn candidate_tails(message: &str) -> impl Iterator<Item = &str> {
    std::iter::once(message).chain(
        message
            .match_indices(": ")
            .take(MAX_WRAPS)
            .take_while(move |(at, _)| {
                let before = &message[..*at];
                !CLIENT_WORDS.iter().any(|word| before.contains(word))
            })
            .filter_map(move |(at, separator)| message.get(at + separator.len()..)),
    )
}

/// The [`FinalRefusal`] an error holds, also when the engine wrapped it
/// (`<what it was doing> failed: <the client's message>`). The client's own
/// wording is read at the start of the message and after each `": "` of the
/// engine's own text, a few levels deep, and never in text after the
/// client's words: an upstream body that quotes one of our sentences is not
/// a refusal.
///
/// An error that carries the registry code of a refusal (the end of an
/// [`AdmissionStreak`]) is that refusal.
#[must_use]
pub fn refusal_within(error: &EngineError) -> Option<FinalRefusal> {
    if error.code == Some(codes::RUNTIME_MODEL_ACCESS_DENIED.as_str()) {
        return Some(FinalRefusal::Credential);
    }
    candidate_tails(error.message.as_str())
        .find_map(|tail| final_refusal(&EngineError::new(error.error_type, tail)))
}

/// Whether `error` holds the model service's refusal of this workload's own
/// certificate ([`admission_refusal`]), read as
/// [`refusal_within`] reads.
#[must_use]
pub fn admission_within(error: &EngineError) -> bool {
    candidate_tails(error.message.as_str())
        .any(|tail| admission_refusal(&EngineError::new(error.error_type, tail)))
}

/// How many admission refusals in a row end the use of the model service.
pub const ADMISSION_LIMIT: u32 = 3;

/// How long a caller waits after an admission refusal before it asks again.
pub const ADMISSION_DELAY: Duration = Duration::from_secs(5);

/// What a caller does with an error, given the admission refusals before it.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum AdmissionStep {
    /// Not an admission refusal: the caller handles the error as it does.
    Other,
    /// An admission refusal below the limit: wait [`ADMISSION_DELAY`], ask
    /// again.
    Again,
    /// The limit is reached: the error as a final refusal (registry code and
    /// sentence), which [`halts`] reads.
    Final(EngineError),
}

/// The admission refusals in a row, one per model service a caller uses.
/// Clones share the count.
#[derive(Debug, Clone)]
pub struct AdmissionStreak {
    count: Arc<AtomicU32>,
    delay: Duration,
}

impl Default for AdmissionStreak {
    fn default() -> Self {
        Self::with_delay(ADMISSION_DELAY)
    }
}

impl AdmissionStreak {
    /// A streak whose caller waits `delay` between two asks (tests wait none).
    #[must_use]
    pub fn with_delay(delay: Duration) -> Self {
        Self {
            count: Arc::default(),
            delay,
        }
    }

    /// How long the caller waits before it asks again.
    #[must_use]
    pub const fn delay(&self) -> Duration {
        self.delay
    }

    /// A call went through: the run of refusals is over.
    pub fn succeeded(&self) {
        self.count.store(0, Ordering::SeqCst);
    }

    /// What `error` means for the caller. Any answer that is not an
    /// admission refusal ends the run of them.
    #[must_use]
    pub fn failed(&self, error: &EngineError) -> AdmissionStep {
        if !admission_within(error) {
            self.succeeded();
            return AdmissionStep::Other;
        }
        if self.count.fetch_add(1, Ordering::SeqCst) + 1 < ADMISSION_LIMIT {
            return AdmissionStep::Again;
        }
        tracing::warn!(
            detail = %error.message,
            "the model service did not admit this workload {ADMISSION_LIMIT} times in a row"
        );
        AdmissionStep::Final(
            EngineError::new(
                error.error_type,
                codes::RUNTIME_MODEL_ACCESS_DENIED.sentence(),
            )
            .with_code(codes::RUNTIME_MODEL_ACCESS_DENIED.as_str()),
        )
    }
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

    /// Every sentence of ours an upstream body can quote.
    fn quotations() -> Vec<String> {
        let mut quoted: Vec<String> = kinds()
            .into_iter()
            .map(|(error, _, _)| error.message)
            .collect();
        quoted.push(
            "The model service at h did not admit this engine's client certificate: x".into(),
        );
        quoted.push(
            "Chat inference refused: the model service at h did not admit this engine's client certificate: x"
                .into(),
        );
        quoted
    }

    #[test]
    fn an_upstream_failure_that_quotes_our_sentences_stays_temporary() {
        for quoted in quotations() {
            for heads in [
                "Chat completion inference failed: HTTP 502 for model 'm'",
                "Embedding inference failed: HTTP 500 for model 'm' after 3 attempts",
                "The model service is busy: HTTP 503 for model 'm'",
                "Chat completion inference failed: cannot reach the model gateway at h after 3 attempt(s)",
            ] {
                let direct = EngineError::new(ErrorType::Runtime, format!("{heads}: {quoted}"));
                assert!(!halts(&direct), "{direct}");
                assert!(!admission_within(&direct), "{direct}");
                assert_eq!(in_plain_words(direct.clone()), direct);
                assert_eq!(described(&direct), direct.message);
                let wrapped = EngineError::new(
                    ErrorType::Runtime,
                    format!(
                        "Embedding the repository with m failed: Page generation failed for Setup: {heads}: {quoted}"
                    ),
                );
                assert!(!halts(&wrapped), "{wrapped}");
                assert!(!admission_within(&wrapped), "{wrapped}");
            }
        }
    }

    #[test]
    fn a_head_the_client_does_not_write_is_not_a_budget_refusal() {
        let odd = EngineError::new(
            ErrorType::Value,
            "Look: HTTP 402 for model 'm': The member model budget is exhausted",
        );
        assert!(!halts(&odd));
    }

    fn admission() -> EngineError {
        EngineError::new(
            ErrorType::Runtime,
            "Chat completion inference refused: the model service at gw did not admit this engine's client certificate: PermissionDenied",
        )
    }

    #[test]
    fn an_admission_refusal_is_temporary_until_three_in_a_row() {
        let error = admission();
        assert!(!halts(&error), "no refusal that no retry can change");
        assert!(admission_within(&error));
        let streak = AdmissionStreak::default();
        assert_eq!(streak.failed(&error), AdmissionStep::Again);
        assert_eq!(streak.failed(&error), AdmissionStep::Again);
        let AdmissionStep::Final(last) = streak.failed(&error) else {
            panic!("the third in a row is final");
        };
        assert!(halts(&last));
        assert_eq!(
            last.message,
            sentence(FinalRefusal::Credential),
            "the registry sentence"
        );
    }

    #[test]
    fn an_answer_in_between_ends_the_run_of_admission_refusals() {
        let streak = AdmissionStreak::default();
        assert_eq!(streak.failed(&admission()), AdmissionStep::Again);
        assert_eq!(streak.failed(&admission()), AdmissionStep::Again);
        streak.succeeded();
        assert_eq!(streak.failed(&admission()), AdmissionStep::Again);
        assert_eq!(streak.failed(&admission()), AdmissionStep::Again);
        let other = EngineError::new(ErrorType::Runtime, "Chat inference failed: HTTP 502");
        assert_eq!(streak.failed(&other), AdmissionStep::Other);
        assert_eq!(streak.failed(&admission()), AdmissionStep::Again);
    }

    #[test]
    fn a_403_ends_the_use_of_one_model_not_the_streak_of_another() {
        // The refusal of one model is the error of that call; another
        // service's streak is its own.
        let forbidden = EngineError::new(
            ErrorType::Runtime,
            "Chat inference refused: the gateway rejected the credential for model 'a' (HTTP 403)",
        );
        let chat = AdmissionStreak::default();
        let embeddings = AdmissionStreak::default();
        assert_eq!(chat.failed(&forbidden), AdmissionStep::Other);
        assert_eq!(embeddings.failed(&admission()), AdmissionStep::Again);
        assert_eq!(refusal_within(&forbidden), Some(FinalRefusal::Forbidden));
    }

    #[test]
    fn a_worded_error_is_not_worded_twice() {
        let once = in_plain_words(budget("The member model budget is exhausted"));
        assert_eq!(in_plain_words(once.clone()), once);
        assert!(!halts(&once));
    }
}
