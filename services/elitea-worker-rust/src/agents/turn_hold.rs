//! A mixed parent's turn stops at its nested agent's pause (ADR-0045 A1.6,
//! C0 #4112).
//!
//! A parent with its own toolkits or internal tools runs the calls of one model
//! turn one at a time (`NativeToolExecutionMode::Sequential`). When one of its
//! nested agents (or saved pipelines) pauses, the parent must not make the
//! turn's later calls: the person has not answered yet, and the run parks.
//!
//! * [`TurnHold::hold_on_pause`] wraps the parent's agents toolset: a call that
//!   answers a nested pause marks the parent's invocation held.
//! * [`TurnHold::hold_effects`] wraps every other toolset of the parent: a call
//!   of a held invocation does not run, and answers [`held_call_result`]. The
//!   response projection drops that result (`application_tools.rs`
//!   `ApplicationCallBatch`), so the call stays without a result in the
//!   persisted turn.
//! * The resume re-emits each held call after the child, in the model's order.
//!   The call then runs once under the dispatch journal
//!   ([`super::dispatch_journal::DispatchJournal::run_recorded`]); a recorded
//!   outcome of an earlier attempt of the same answer is served, and a call
//!   recorded only as dispatched answers [`may_have_started_result`], never a
//!   second run.
//!
//! A resumed child that finishes in a continuation which also re-emits held
//! calls has its result recorded first, so an attempt that stops inside a held
//! call is continued without running the child again.
//!
//! Calls the parent made BEFORE the child paused are in the persisted turn
//! (the Runner writes the turn's function response before the run parks), so
//! the resume serves them from the session and never re-emits them.

use std::collections::{HashMap, HashSet};
use std::sync::{Arc, Mutex};

use adk_rust::{ReadonlyContext, Tool, ToolContext, Toolset};
use async_trait::async_trait;
use serde_json::{Value, json};

use super::dispatch_journal::{DispatchJournal, JournalDecision};

/// The key of a held call's placeholder result. Never persisted, never shown
/// to a model: the projection drops it before the Runner writes the turn.
const HELD_CALL_RESULT_KEY: &str = "__elitea_held_call_v1";

/// Held calls one paused turn may re-emit (one journal record pair each).
pub(crate) const MAX_HELD_CALLS: usize = super::dispatch_journal::MAX_DISPATCH_RECORDS;

/// What a held call does when its resume re-emits it.
#[derive(Clone, Debug, PartialEq)]
pub(crate) enum HeldCallOutcome {
    /// An earlier attempt of this answer recorded the outcome: serve it.
    Recorded(Value),
    /// An earlier attempt dispatched it and recorded no outcome: it may have
    /// started, so it is not repeated.
    MayHaveStarted,
    /// It never started: run it once, journaled.
    Run,
}

/// One call a mixed parent's paused turn did not make.
#[derive(Clone, Debug)]
pub(crate) struct HeldCall {
    pub(crate) call_id: String,
    pub(crate) tool_name: String,
    pub(crate) arguments: Value,
    /// 1-based position in the parent's original model turn.
    pub(crate) ordinal: usize,
    pub(crate) outcome: HeldCallOutcome,
    /// The parent's paused invocation: the journal's decision invocation.
    pub(crate) decision_invocation_id: String,
    /// The answered card the journal records name.
    pub(crate) interrupt_id: String,
}

struct InstalledHeldCall {
    call: HeldCall,
    journal: Option<DispatchJournal>,
}

/// Where this continuation records the results of the resumed nested agents
/// whose parent also re-emits held calls: once a child finished, a crash in a
/// held call must not run the child again.
struct ChildRecordScope {
    journal: DispatchJournal,
    decision_invocation_id: String,
    interrupt_id: String,
    calls: HashSet<CallKey>,
}

/// One call of one agent: the agent that makes it (its name) and the provider
/// call id. Agents of one run can reuse a call id, so neither alone is unique.
type CallKey = (String, String);

fn call_key(agent: &str, call_id: &str) -> CallKey {
    (agent.to_owned(), call_id.to_owned())
}

#[derive(Default)]
struct TurnHoldState {
    /// Invocations whose current model turn reached a nested pause.
    held: HashSet<String>,
    /// The held calls this continuation re-emits, by agent and call id.
    plans: HashMap<CallKey, InstalledHeldCall>,
    /// Resumed nested agents an earlier attempt of this answer finished: their
    /// recorded result is served, the child does not run again.
    served: HashMap<CallKey, Value>,
    records: Option<ChildRecordScope>,
}

/// The run-wide hold shared by every parent of one root runtime (one per
/// `ApplicationResumeCoordinator`). Keyed by invocation id: each agent of the
/// tree runs its own invocation.
#[derive(Clone, Default)]
pub(crate) struct TurnHold {
    state: Arc<Mutex<TurnHoldState>>,
    /// Set when the ROOT parent binds tools of its own beside a child that can
    /// pause: its resume then runs one call at a time, as its first turn did.
    mixed_root: Arc<std::sync::atomic::AtomicBool>,
}

impl TurnHold {
    fn lock(&self) -> std::sync::MutexGuard<'_, TurnHoldState> {
        self.state
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    fn hold(&self, invocation_id: &str) {
        self.lock().held.insert(invocation_id.to_owned());
    }

    fn is_held(&self, invocation_id: &str) -> bool {
        self.lock().held.contains(invocation_id)
    }

    /// Mark the root parent mixed (see [`Self::is_mixed_root`]).
    pub(crate) fn mark_mixed_root(&self) {
        self.mixed_root
            .store(true, std::sync::atomic::Ordering::Release);
    }

    /// Whether the root parent binds its own tools beside a child that can
    /// pause. Its nested resume must not run the replayed calls in parallel.
    #[must_use]
    pub(crate) fn is_mixed_root(&self) -> bool {
        self.mixed_root.load(std::sync::atomic::Ordering::Acquire)
    }

    /// Install the held calls one continuation of `agent` (the parent that
    /// makes them) re-emits.
    ///
    /// # Errors
    ///
    /// A call is installed twice for the agent, the bound is passed, or a call
    /// that must run has no journal to run under (it would not be exactly once).
    pub(crate) fn install(
        &self,
        agent: &str,
        calls: Vec<HeldCall>,
        journal: Option<&DispatchJournal>,
    ) -> Result<(), HeldCallError> {
        if journal.is_none()
            && calls
                .iter()
                .any(|call| call.outcome == HeldCallOutcome::Run)
        {
            return Err(HeldCallError);
        }
        let mut state = self.lock();
        if state.plans.len() + calls.len() > MAX_HELD_CALLS {
            return Err(HeldCallError);
        }
        for call in calls {
            let key = call_key(agent, &call.call_id);
            if state
                .plans
                .insert(
                    key,
                    InstalledHeldCall {
                        call,
                        journal: journal.cloned(),
                    },
                )
                .is_some()
            {
                return Err(HeldCallError);
            }
        }
        Ok(())
    }

    fn take(&self, agent: &str, call_id: &str) -> Option<InstalledHeldCall> {
        self.lock().plans.remove(&call_key(agent, call_id))
    }

    /// Serve these resumed nested agents' recorded results (an earlier attempt
    /// of this answer finished them), and record the results of the others
    /// under `decision` before the held calls run.
    pub(crate) fn install_children(
        &self,
        agent: &str,
        served: HashMap<String, Value>,
        record: Option<(&DispatchJournal, &str, &str, HashSet<String>)>,
    ) {
        let mut state = self.lock();
        state.served = served
            .into_iter()
            .map(|(call_id, result)| (call_key(agent, &call_id), result))
            .collect();
        state.records = record.map(
            |(journal, decision_invocation_id, interrupt_id, call_ids)| ChildRecordScope {
                journal: journal.clone(),
                decision_invocation_id: decision_invocation_id.to_owned(),
                interrupt_id: interrupt_id.to_owned(),
                calls: call_ids
                    .iter()
                    .map(|call_id| call_key(agent, call_id))
                    .collect(),
            },
        );
    }

    fn take_served(&self, agent: &str, call_id: &str) -> Option<Value> {
        self.lock().served.remove(&call_key(agent, call_id))
    }

    fn record_scope(
        &self,
        agent: &str,
        call_id: &str,
    ) -> Option<(DispatchJournal, String, String)> {
        let state = self.lock();
        let key = call_key(agent, call_id);
        state
            .records
            .as_ref()
            .filter(|scope| scope.calls.contains(&key))
            .map(|scope| {
                (
                    scope.journal.clone(),
                    scope.decision_invocation_id.clone(),
                    scope.interrupt_id.clone(),
                )
            })
    }

    /// Wrap a parent's agents toolset: a call that answers a nested pause
    /// holds the rest of the parent's turn.
    #[must_use]
    pub(crate) fn hold_on_pause(&self, inner: Arc<dyn Toolset>) -> Arc<dyn Toolset> {
        Arc::new(HoldToolset {
            inner,
            hold: self.clone(),
            role: HoldRole::Applications,
        })
    }

    /// Wrap one of a parent's other toolsets: its calls do not run in a held
    /// turn, and a re-emitted held call runs once, journaled.
    #[must_use]
    pub(crate) fn hold_effects(&self, inner: Arc<dyn Toolset>) -> Arc<dyn Toolset> {
        Arc::new(HoldToolset {
            inner,
            hold: self.clone(),
            role: HoldRole::Effects,
        })
    }

    /// Wrap a parent's bound toolsets: `applications` names its agents
    /// toolset, every other toolset is an effect toolset.
    #[must_use]
    pub(crate) fn wrap_parent(
        &self,
        toolsets: Vec<Arc<dyn Toolset>>,
        applications: &str,
    ) -> Vec<Arc<dyn Toolset>> {
        toolsets
            .into_iter()
            .map(|toolset| {
                if toolset.name() == applications {
                    self.hold_on_pause(toolset)
                } else {
                    self.hold_effects(toolset)
                }
            })
            .collect()
    }
}

/// The run config of a continuation that re-emits `held`: each held call is
/// confirmed, so the runner does not ask for it a second time.
///
/// A call is held only after its model turn passed the runner's confirmation
/// pre-check, which decides every guarded call of the turn before any of them
/// runs: an approved call was then held by the child's pause, and a refused
/// one answered its block and was never held. Re-emitting it must not raise a
/// second card for the same call.
pub(crate) fn confirm_held(
    mut run_config: adk_rust::RunConfig,
    held: &[HeldCall],
) -> adk_rust::RunConfig {
    for call in held {
        run_config.tool_confirmation_decisions.insert(
            call.call_id.clone(),
            adk_rust::ToolConfirmationDecision::Approve,
        );
        run_config.tool_confirmation_fingerprints.insert(
            call.call_id.clone(),
            adk_rust::tool_call_fingerprint(&call.tool_name, &call.arguments),
        );
    }
    run_config
}

/// A held call could not be installed or did not match its re-emitted call.
#[derive(Debug)]
pub(crate) struct HeldCallError;

/// The placeholder a held call answers inside the paused turn.
#[must_use]
pub(crate) fn held_call_result() -> Value {
    json!({ HELD_CALL_RESULT_KEY: true })
}

/// Whether `value` is [`held_call_result`].
#[must_use]
pub(crate) fn is_held_call_result(value: &Value) -> bool {
    value.as_object().is_some_and(|object| {
        object.len() == 1 && object.get(HELD_CALL_RESULT_KEY) == Some(&Value::Bool(true))
    })
}

/// The result a held call answers when an earlier attempt of the same answer
/// dispatched it and recorded no outcome. The text is the registered
/// `RECOVERY_REFUSED` sentence's, for one call.
#[must_use]
pub(crate) fn may_have_started_result(tool_name: &str) -> Value {
    let message = format!(
        "The call to {tool_name} may have started before the run stopped, and its result was not recorded. It was not repeated. Check the target system before relying on it."
    );
    json!({
        "error": message,
        "failure": {
            "code": "RECOVERY_REFUSED",
            "message": message,
            "recoverable": false,
            "retryable": false,
            "recovery_action": "verify_before_retry",
            "guidance": "Do not call it again in this run without checking whether it took effect.",
            "partial_output_available": false,
            "partial_output": null,
        },
    })
}

#[derive(Clone, Copy, Eq, PartialEq)]
enum HoldRole {
    Applications,
    Effects,
}

struct HoldToolset {
    inner: Arc<dyn Toolset>,
    hold: TurnHold,
    role: HoldRole,
}

#[async_trait]
impl Toolset for HoldToolset {
    fn name(&self) -> &str {
        // The same name: the binding, the confirmation catalogs and the
        // projection read toolsets by name.
        self.inner.name()
    }

    async fn tools(
        &self,
        context: Arc<dyn ReadonlyContext>,
    ) -> adk_rust::Result<Vec<Arc<dyn Tool>>> {
        self.inner.tools(context).await.map(|tools| {
            tools
                .into_iter()
                .map(|inner| {
                    Arc::new(HoldTool {
                        inner,
                        hold: self.hold.clone(),
                        role: self.role,
                    }) as Arc<dyn Tool>
                })
                .collect()
        })
    }
}

struct HoldTool {
    inner: Arc<dyn Tool>,
    hold: TurnHold,
    role: HoldRole,
}

#[async_trait]
impl Tool for HoldTool {
    fn name(&self) -> &str {
        self.inner.name()
    }
    fn description(&self) -> &str {
        self.inner.description()
    }
    fn declaration(&self) -> Value {
        self.inner.declaration()
    }
    fn enhanced_description(&self) -> String {
        self.inner.enhanced_description()
    }
    fn is_long_running(&self) -> bool {
        self.inner.is_long_running()
    }
    fn is_builtin(&self) -> bool {
        self.inner.is_builtin()
    }
    fn parameters_schema(&self) -> Option<Value> {
        self.inner.parameters_schema()
    }
    fn response_schema(&self) -> Option<Value> {
        self.inner.response_schema()
    }
    fn required_scopes(&self) -> &[&str] {
        self.inner.required_scopes()
    }
    fn is_read_only(&self) -> bool {
        self.inner.is_read_only()
    }
    fn is_concurrency_safe(&self) -> bool {
        self.inner.is_concurrency_safe()
    }
    fn is_agent_delegation(&self) -> bool {
        self.inner.is_agent_delegation()
    }

    async fn execute(
        &self,
        context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        let invocation_id = context.invocation_id().to_owned();
        if self.role == HoldRole::Applications {
            let call_id = context.function_call_id().to_owned();
            let agent = context.agent_name().to_owned();
            // An earlier attempt of this answer finished this child: serve it.
            if let Some(result) = self.hold.take_served(&agent, &call_id) {
                return Ok(result);
            }
            let result = self.inner.execute(context, arguments).await?;
            if super::application_tools::nested_application_interrupt_ids(&result).is_some() {
                self.hold.hold(&invocation_id);
            } else if let Some((journal, decision_invocation_id, interrupt_id)) =
                self.hold.record_scope(&agent, &call_id)
            {
                let decision = JournalDecision {
                    invocation_id: &decision_invocation_id,
                    interrupt_id: &interrupt_id,
                };
                journal.record_completed(&decision, &call_id, &result).await;
            }
            return Ok(result);
        }
        // A sibling agent of this turn paused: this call does not run now.
        // Its resume re-emits it after the child.
        if self.hold.is_held(&invocation_id) {
            tracing::info!(
                event = "mixed_parent_call_held",
                "a nested agent paused; the parent's later call of this turn waits for the resume"
            );
            return Ok(held_call_result());
        }
        let call_id = context.function_call_id().to_owned();
        let Some(installed) = self.hold.take(context.agent_name(), &call_id) else {
            return self.inner.execute(context, arguments).await;
        };
        if installed.call.tool_name != self.inner.name() || installed.call.arguments != arguments {
            return Err(held_call_mismatch());
        }
        match installed.call.outcome {
            HeldCallOutcome::Recorded(result) => Ok(result),
            HeldCallOutcome::MayHaveStarted => Ok(may_have_started_result(self.inner.name())),
            HeldCallOutcome::Run => match installed.journal {
                Some(journal) => {
                    let decision = JournalDecision {
                        invocation_id: &installed.call.decision_invocation_id,
                        interrupt_id: &installed.call.interrupt_id,
                    };
                    journal
                        .run_recorded(&decision, &call_id, self.inner.execute(context, arguments))
                        .await
                }
                // `install` refuses a call to run with no journal.
                None => Err(held_call_mismatch()),
            },
        }
    }
}

/// A re-emitted held call that is not the paused turn's call: refused as any
/// tool input the replay did not prove.
fn held_call_mismatch() -> adk_rust::AdkError {
    super::application_tools::tool_input_error()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_held_placeholder_is_recognised_and_nothing_else_is() {
        assert!(is_held_call_result(&held_call_result()));
        assert!(!is_held_call_result(&json!({"response": "done"})));
        assert!(!is_held_call_result(
            &json!({ HELD_CALL_RESULT_KEY: true, "x": 1 })
        ));
        assert!(!is_held_call_result(
            &json!({ HELD_CALL_RESULT_KEY: false })
        ));
    }

    #[test]
    fn a_held_call_is_installed_once_within_the_bound() {
        let hold = TurnHold::default();
        let call = |id: &str| HeldCall {
            call_id: id.to_owned(),
            tool_name: "create_pull_request".to_owned(),
            arguments: json!({}),
            ordinal: 1,
            outcome: HeldCallOutcome::MayHaveStarted,
            decision_invocation_id: "inv".to_owned(),
            interrupt_id: "card".to_owned(),
        };
        let must_run = HeldCall {
            outcome: HeldCallOutcome::Run,
            ..call("run")
        };
        assert!(
            hold.install("lead", vec![must_run], None).is_err(),
            "a call that must run is never installed without its journal"
        );
        hold.install("lead", vec![call("a")], None)
            .expect("first install");
        assert!(
            hold.install("lead", vec![call("a")], None).is_err(),
            "a call is installed once per agent"
        );
        hold.install("reviewer", vec![call("a")], None)
            .expect("another agent may reuse the call id");
        let many = (0..MAX_HELD_CALLS)
            .map(|i| call(&format!("c{i}")))
            .collect();
        assert!(hold.install("lead", many, None).is_err(), "the bound holds");
    }

    #[test]
    fn a_held_invocation_is_tracked_per_invocation() {
        let hold = TurnHold::default();
        hold.hold("parent");
        assert!(hold.is_held("parent"));
        assert!(!hold.is_held("other"));
        assert!(!hold.is_mixed_root());
        hold.mark_mixed_root();
        assert!(hold.is_mixed_root());
    }
}
