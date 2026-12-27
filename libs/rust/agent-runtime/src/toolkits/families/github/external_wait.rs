//! `wait_for_ci` (ADR-0045 Amendment 1, A1.1): a run waits for the CI checks
//! of a pull request or ref instead of polling them.
//!
//! The tool does not call GitHub. It asks the platform to admit the wait
//! ([`ExternalWaitHost::admit`]) and acts on the answer:
//!
//! * finished or refused: the platform's result is the tool's result and the
//!   run goes on;
//! * admitted: the tool records the wait in the run's [`ExternalWaitState`]
//!   and answers a placeholder. The run must then end paused. A tool cannot
//!   pause a run itself (ADK's loop turns a tool error into data for the next
//!   model turn), so the host's pause agent watches the state: it holds back
//!   the placeholder, lets the other calls of the model turn finish, and
//!   closes the stream with a confirmation-shaped pause for this call, the
//!   way `ask_user` ends. On resume the platform's result answers the call.
//!
//! A response has at most one wait: once one is admitted, another call of
//! this tool answers a refusal and does not reach the platform.
//!
//! The tool is only built when the run's authority lends an
//! [`ExternalWaitAuthority`]: the desktop's direct toolkit runtime and
//! pipeline nodes lend none, and a nested agent's pinned copy lends none yet
//! ([`ExternalWaitAuthority`] needs C0 #4112 for a child's wait to park the
//! root).

use std::sync::{Arc, Mutex, MutexGuard};

use adk_core::{AdkError, ErrorCategory, ErrorComponent, Tool, ToolContext};
use async_trait::async_trait;
use elitea_object_ids::ToolkitId;
use serde_json::{Map, Value, json};

use crate::host::{
    CI_CHECKS_COMPLETED, ExternalWaitHost, ExternalWaitOutcome, ExternalWaitRequest, HostErrorCode,
};

use super::client::validate_repository;

/// The reason of a governed wait that names another repository than its
/// toolkit's (the platform answers the same word).
pub const REPOSITORY_NOT_ALLOWED: &str = "repository_not_allowed";

/// The tool's name.
pub const WAIT_FOR_CI: &str = "wait_for_ci";

/// The refusal reason of a second wait in one response.
pub const ONE_WAIT_PER_RESPONSE: &str = "one_wait_per_response";

/// The most bytes of the spec the platform admits (A1.1: `external_waits.spec`).
const MAX_SPEC_BYTES: usize = 4 * 1_024;
const MAX_CHECK_NAMES: usize = 20;
const MAX_CHECK_NAME_CHARS: usize = 200;
/// The longest ref Main accepts (externalwait.validRef).
const MAX_REF_BYTES: usize = 255;
const MAX_REPOSITORY_BYTES: usize = 512;
const MAX_TIMEOUT_MINUTES: u64 = 2_880;

/// One admitted wait, as the run's pause needs it.
#[derive(Clone, Debug, PartialEq)]
pub struct AdmittedWait {
    /// The model's call the wait answers.
    pub tool_call_id: String,
    /// The platform's wait.
    pub wait_id: String,
    /// The toolkit the tool belongs to.
    pub toolkit_name: String,
    /// The toolkit configuration whose credential polls.
    pub toolkit_id: ToolkitId,
    /// The call's arguments exactly as the model gave them, which the paused
    /// session event carries.
    pub arguments: Value,
}

/// The run-wide state of its waits: at most one is admitted per run, and
/// admitting one ends the run (paused), so one slot is all there is.
#[derive(Debug, Default)]
pub struct ExternalWaitState {
    /// Held across the platform call, so two calls cannot both be asked.
    gate: tokio::sync::Mutex<()>,
    admitted: Mutex<Option<AdmittedWait>>,
}

impl ExternalWaitState {
    /// The admitted wait, if the run has one.
    #[must_use]
    pub fn admitted(&self) -> Option<AdmittedWait> {
        self.slot().clone()
    }

    fn slot(&self) -> MutexGuard<'_, Option<AdmittedWait>> {
        self.admitted
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }
}

/// What a run lends to the `wait_for_ci` tool: the platform host and the
/// run's wait state, shared with the host's pause agent.
#[derive(Clone)]
pub struct ExternalWaitAuthority {
    host: Arc<dyn ExternalWaitHost>,
    state: Arc<ExternalWaitState>,
}

impl ExternalWaitAuthority {
    #[must_use]
    pub fn new(host: Arc<dyn ExternalWaitHost>) -> Self {
        Self {
            host,
            state: Arc::new(ExternalWaitState::default()),
        }
    }

    /// The run's wait state: the host's pause agent reads it.
    #[must_use]
    pub fn state(&self) -> Arc<ExternalWaitState> {
        Arc::clone(&self.state)
    }
}

impl std::fmt::Debug for ExternalWaitAuthority {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        formatter
            .debug_struct("ExternalWaitAuthority")
            .finish_non_exhaustive()
    }
}

/// The `wait_for_ci` tool of one GitHub toolkit.
pub(super) struct WaitForCiTool {
    toolkit_name: String,
    toolkit_id: ToolkitId,
    description: Box<str>,
    authority: ExternalWaitAuthority,
    /// Set for a governed run (ADR-0045 Amendment 1, A1.6): the toolkit's
    /// saved `owner/name`, the only repository the tool may wait on.
    saved_repository: Option<String>,
}

impl WaitForCiTool {
    pub(super) fn new(
        toolkit_name: &str,
        repository: &str,
        toolkit_id: ToolkitId,
        authority: ExternalWaitAuthority,
    ) -> Self {
        Self {
            toolkit_name: toolkit_name.to_owned(),
            toolkit_id,
            description: super::tools::bounded_description(&format!(
                "Toolkit: {toolkit_name}\nRepository: {repository}\n{}",
                description()
            )),
            authority,
            saved_repository: None,
        }
    }

    /// The tool of a governed run: a call that names another repository than
    /// the toolkit's saved one is refused here, before the platform is asked.
    pub(super) fn only_on_the_saved_repository(mut self, repository: &str) -> Self {
        self.saved_repository = Some(repository.to_owned());
        self
    }

    /// The tool's refusal when the response already holds a wait.
    fn one_wait_per_response() -> Value {
        json!({"status": "refused", "reason": ONE_WAIT_PER_RESPONSE})
    }
}

/// What the model reads about the tool.
pub(super) const fn description() -> &'static str {
    "Wait for the CI checks of a pull request or ref to finish. Give pr_number or ref (exactly one). \
     The run pauses without using the model until the checks complete or the wait times out, then \
     continues with the result; when the checks already finished, the result comes back at once. \
     Use it instead of polling get_check_runs_for_ref. At most one wait per response. Read-only."
}

/// The argument schema of `wait_for_ci`.
pub(super) fn schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "pr_number": {
                "type": ["integer", "null"],
                "minimum": 1,
                "description": "Pull-request number whose head checks are awaited. Give this or ref."
            },
            "ref": {
                "type": ["string", "null"],
                "minLength": 1,
                "maxLength": MAX_REF_BYTES,
                "description": "Branch name, tag or commit SHA whose checks are awaited. Give this or pr_number."
            },
            "repository": {
                "type": ["string", "null"],
                "minLength": 3,
                "maxLength": MAX_REPOSITORY_BYTES,
                "description": "Repository in owner/name form. Defaults to the toolkit's repository."
            },
            "check_names": {
                "type": ["array", "null"],
                "items": {"type": "string", "minLength": 1, "maxLength": MAX_CHECK_NAME_CHARS},
                "maxItems": MAX_CHECK_NAMES,
                "description": "Only these checks are awaited. Default: every check."
            },
            "required_only": {
                "type": ["boolean", "null"],
                "description": "Await only the checks the repository rulesets of the base branch require; classic branch protection is not read."
            },
            "timeout_minutes": {
                "type": ["integer", "null"],
                "minimum": 1,
                "maximum": MAX_TIMEOUT_MINUTES,
                "description": "The longest wait, in minutes. The platform may shorten it."
            }
        },
        "additionalProperties": false
    })
}

/// The validated arguments, without the keys the model left null.
fn validate(arguments: &Value) -> adk_core::Result<Map<String, Value>> {
    let arguments = arguments.as_object().ok_or_else(invalid_arguments)?;
    let mut spec = Map::new();
    for (key, value) in arguments {
        if !matches!(
            key.as_str(),
            "pr_number"
                | "ref"
                | "repository"
                | "check_names"
                | "required_only"
                | "timeout_minutes"
        ) {
            return Err(invalid_arguments());
        }
        if !value.is_null() {
            spec.insert(key.clone(), value.clone());
        }
    }
    if spec.contains_key("pr_number") == spec.contains_key("ref") {
        return Err(invalid_arguments());
    }
    if let Some(number) = spec.get("pr_number")
        && number.as_i64().is_none_or(|number| number < 1)
    {
        return Err(invalid_arguments());
    }
    if let Some(reference) = spec.get("ref")
        && !reference
            .as_str()
            .is_some_and(|text| !text.trim().is_empty() && text.len() <= MAX_REF_BYTES)
    {
        return Err(invalid_arguments());
    }
    if let Some(repository) = spec.get("repository")
        && !repository.as_str().is_some_and(|text| {
            text.len() <= MAX_REPOSITORY_BYTES && validate_repository(text).is_ok()
        })
    {
        return Err(invalid_arguments());
    }
    if let Some(names) = spec.get("check_names") {
        let names = names.as_array().ok_or_else(invalid_arguments)?;
        if names.len() > MAX_CHECK_NAMES
            || !names.iter().all(|name| {
                name.as_str().is_some_and(|text| {
                    !text.trim().is_empty() && text.chars().count() <= MAX_CHECK_NAME_CHARS
                })
            })
        {
            return Err(invalid_arguments());
        }
    }
    if spec
        .get("required_only")
        .is_some_and(|value| !value.is_boolean())
    {
        return Err(invalid_arguments());
    }
    if let Some(minutes) = spec.get("timeout_minutes")
        && !minutes
            .as_u64()
            .is_some_and(|minutes| (1..=MAX_TIMEOUT_MINUTES).contains(&minutes))
    {
        return Err(invalid_arguments());
    }
    Ok(spec)
}

#[async_trait]
impl Tool for WaitForCiTool {
    fn name(&self) -> &str {
        WAIT_FOR_CI
    }

    fn description(&self) -> &str {
        &self.description
    }

    /// It never writes to GitHub.
    fn is_read_only(&self) -> bool {
        true
    }

    /// It may end the run: ADK runs it alone, in the model's order, not
    /// beside a batch of reads.
    fn is_concurrency_safe(&self) -> bool {
        false
    }

    fn parameters_schema(&self) -> Option<Value> {
        Some(schema())
    }

    async fn execute(
        &self,
        context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_core::Result<Value> {
        let spec = validate(&arguments)?;
        let spec_json =
            serde_json::to_vec(&Value::Object(spec.clone())).map_err(|_| invalid_arguments())?;
        if spec_json.len() > MAX_SPEC_BYTES {
            return Err(invalid_arguments());
        }
        if let Some(saved) = &self.saved_repository
            && spec
                .get("repository")
                .and_then(Value::as_str)
                .is_some_and(|named| !named.trim().eq_ignore_ascii_case(saved))
        {
            return Ok(json!({"status": "refused", "reason": REPOSITORY_NOT_ALLOWED}));
        }
        let tool_call_id = context.function_call_id().to_owned();
        let state = &self.authority.state;
        let _admitting = state.gate.lock().await;
        if state.slot().is_some() {
            return Ok(Self::one_wait_per_response());
        }
        let outcome = self
            .authority
            .host
            .admit(&ExternalWaitRequest {
                toolkit_id: self.toolkit_id,
                tool_call_id: tool_call_id.clone(),
                condition_type: CI_CHECKS_COMPLETED,
                spec_json,
            })
            .await
            .map_err(|error| host_failure(error.code()))?;
        match outcome {
            ExternalWaitOutcome::Finished(result) | ExternalWaitOutcome::Refused(result) => {
                Ok(result)
            }
            ExternalWaitOutcome::Admitted { wait_id } => {
                *state.slot() = Some(AdmittedWait {
                    tool_call_id,
                    wait_id: wait_id.clone(),
                    toolkit_name: self.toolkit_name.clone(),
                    toolkit_id: self.toolkit_id,
                    arguments,
                });
                Ok(json!({"status": "waiting", "wait_id": wait_id}))
            }
        }
    }
}

fn invalid_arguments() -> AdkError {
    AdkError::new(
        ErrorComponent::Tool,
        ErrorCategory::InvalidInput,
        "github.arguments.invalid",
        "the GitHub tool arguments are invalid",
    )
}

fn host_failure(code: HostErrorCode) -> AdkError {
    let (category, message) = if code.retryable() {
        (
            ErrorCategory::Unavailable,
            "the platform could not admit the wait right now; try again later",
        )
    } else {
        (
            ErrorCategory::Forbidden,
            "the platform did not admit the wait for this run",
        )
    };
    AdkError::new(
        ErrorComponent::Tool,
        category,
        "github.wait_for_ci.unavailable",
        message,
    )
}
