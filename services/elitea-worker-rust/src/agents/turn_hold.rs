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

/// One call of one invocation and agent: the optional child invocation id
/// (`None` for root-agent callers whose invocation id is assigned after resume
/// preparation), the agent name, and the provider call id.
type CallKey = (Option<String>, String, String);

fn call_key(invocation: Option<&str>, agent: &str, call_id: &str) -> CallKey {
    (
        invocation.map(str::to_owned),
        agent.to_owned(),
        call_id.to_owned(),
    )
}

#[derive(Default)]
struct TurnHoldState {
    /// Invocations whose current model turn reached a nested pause.
    held: HashSet<String>,
    /// Invocations whose current model turn reached a `FANOUT_PARKED_SCHEMA` pause.
    fanout_parked: HashSet<String>,
    /// Child invocations that use invocation-scoped keys and must never fall
    /// back to root-scoped (`None`) entries.
    scoped_invocations: HashSet<String>,
    /// The held calls this continuation re-emits, by invocation, agent, and call id.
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

    pub(crate) fn mark_fanout_parked(&self, invocation_id: &str) {
        let mut state = self.lock();
        state.fanout_parked.insert(invocation_id.to_owned());
        state.held.insert(invocation_id.to_owned());
    }

    #[must_use]
    pub(crate) fn is_fanout_parked(&self, invocation_id: &str) -> bool {
        self.lock().fanout_parked.contains(invocation_id)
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

    /// Mark a child invocation as invocation-scoped so it never reads or
    /// consumes root-scoped (`None`) entries.
    pub(crate) fn register_scoped_invocation(&self, invocation_id: &str) {
        self.lock()
            .scoped_invocations
            .insert(invocation_id.to_owned());
    }

    /// Remove all hold state and unexecuted plans belonging to one child
    /// invocation when that invocation exits (normal return, pause, error, or drop).
    pub(crate) fn clear_invocation(&self, invocation_id: &str) {
        let mut state = self.lock();
        state.held.remove(invocation_id);
        state.fanout_parked.remove(invocation_id);
        state.scoped_invocations.remove(invocation_id);
        state
            .plans
            .retain(|(inv, _, _), _| inv.as_deref() != Some(invocation_id));
        state
            .served
            .retain(|(inv, _, _), _| inv.as_deref() != Some(invocation_id));
        if let Some(scope) = &mut state.records {
            scope
                .calls
                .retain(|(inv, _, _)| inv.as_deref() != Some(invocation_id));
        }
    }

    /// Install the held calls one continuation of the root `agent` re-emits.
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
        self.install_scoped(None, agent, calls, journal)
    }

    /// Install the held calls one child invocation of `agent` re-emits,
    /// isolating concurrent invocations of the same saved agent.
    ///
    /// # Errors
    ///
    /// A call is installed twice for this invocation and agent, the bound is
    /// passed, or a call that must run has no journal to run under.
    pub(crate) fn install_for_invocation(
        &self,
        invocation_id: &str,
        agent: &str,
        calls: Vec<HeldCall>,
        journal: Option<&DispatchJournal>,
    ) -> Result<(), HeldCallError> {
        self.install_scoped(Some(invocation_id), agent, calls, journal)
    }

    fn install_scoped(
        &self,
        invocation_id: Option<&str>,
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
        if let Some(id) = invocation_id {
            state.scoped_invocations.insert(id.to_owned());
        }
        if state.plans.len() + calls.len() > MAX_HELD_CALLS {
            return Err(HeldCallError);
        }
        for call in calls {
            let key = call_key(invocation_id, agent, &call.call_id);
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

    fn take(&self, invocation_id: &str, agent: &str, call_id: &str) -> Option<InstalledHeldCall> {
        let mut state = self.lock();
        let scoped = call_key(Some(invocation_id), agent, call_id);
        if let Some(found) = state.plans.remove(&scoped) {
            return Some(found);
        }
        if state.scoped_invocations.contains(invocation_id) {
            return None;
        }
        state.plans.remove(&call_key(None, agent, call_id))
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
            .map(|(call_id, result)| (call_key(None, agent, &call_id), result))
            .collect();
        state.records = record.map(
            |(journal, decision_invocation_id, interrupt_id, call_ids)| ChildRecordScope {
                journal: journal.clone(),
                decision_invocation_id: decision_invocation_id.to_owned(),
                interrupt_id: interrupt_id.to_owned(),
                calls: call_ids
                    .iter()
                    .map(|call_id| call_key(None, agent, call_id))
                    .collect(),
            },
        );
    }

    fn take_served(&self, invocation_id: &str, agent: &str, call_id: &str) -> Option<Value> {
        let mut state = self.lock();
        let scoped = call_key(Some(invocation_id), agent, call_id);
        if let Some(found) = state.served.remove(&scoped) {
            return Some(found);
        }
        if state.scoped_invocations.contains(invocation_id) {
            return None;
        }
        state.served.remove(&call_key(None, agent, call_id))
    }

    fn record_scope(
        &self,
        invocation_id: &str,
        agent: &str,
        call_id: &str,
    ) -> Option<(DispatchJournal, String, String)> {
        let state = self.lock();
        let scoped = call_key(Some(invocation_id), agent, call_id);
        let root = call_key(None, agent, call_id);
        let is_scoped = state.scoped_invocations.contains(invocation_id);
        state
            .records
            .as_ref()
            .filter(|scope| {
                scope.calls.contains(&scoped) || (!is_scoped && scope.calls.contains(&root))
            })
            .map(|scope| {
                (
                    scope.journal.clone(),
                    scope.decision_invocation_id.clone(),
                    scope.interrupt_id.clone(),
                )
            })
    }

    /// Wrap the parent's agents toolset, optionally holding later application
    /// calls on any pause (`hold_on_any_pause == true` for fan-out-capable
    /// parents whose turns run sequentially).
    #[must_use]
    pub(crate) fn hold_applications(
        &self,
        inner: Arc<dyn Toolset>,
        hold_on_any_pause: bool,
    ) -> Arc<dyn Toolset> {
        Arc::new(HoldToolset {
            inner,
            hold: self.clone(),
            role: HoldRole::Applications { hold_on_any_pause },
        })
    }

    /// Wrap the orchestrator toolset: `launch_capability` pauses hold the
    /// rest of the parent's turn and resume through the same journaled
    /// replay rules as nested application tools; discovery tools behave like
    /// effect tools.
    #[must_use]
    pub(crate) fn hold_orchestrator(&self, inner: Arc<dyn Toolset>) -> Arc<dyn Toolset> {
        Arc::new(HoldToolset {
            inner,
            hold: self.clone(),
            role: HoldRole::Orchestrator,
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

    /// Wrap a parent's bound toolsets, holding subsequent application calls on
    /// legacy pauses as well when `hold_on_any_pause` is true.
    #[must_use]
    pub(crate) fn wrap_parent_with_fanout_hold(
        &self,
        toolsets: Vec<Arc<dyn Toolset>>,
        applications: &str,
        hold_on_any_pause: bool,
    ) -> Vec<Arc<dyn Toolset>> {
        toolsets
            .into_iter()
            .map(|toolset| {
                if toolset.name() == applications {
                    self.hold_applications(toolset, hold_on_any_pause)
                } else {
                    self.hold_effects(toolset)
                }
            })
            .collect()
    }
}

/// Build the run config of a continuation that re-emits `held`, skipping any
/// held tool for which `exclude` returns true so conditionally gated tools
/// re-evaluate against live taint state.
pub(crate) fn confirm_held_excluding<F>(
    mut run_config: adk_rust::RunConfig,
    held: &[HeldCall],
    exclude: F,
) -> adk_rust::RunConfig
where
    F: Fn(&str) -> bool,
{
    for call in held {
        if exclude(&call.tool_name) {
            continue;
        }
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
    Applications { hold_on_any_pause: bool },
    Effects,
    Orchestrator,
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
        match self.role {
            HoldRole::Applications { hold_on_any_pause } => {
                self.execute_application(context, arguments, hold_on_any_pause)
                    .await
            }
            HoldRole::Orchestrator
                if self.inner.name() == super::orchestrator::LAUNCH_CAPABILITY_TOOL_NAME =>
            {
                self.execute_orchestrator_launch(context, arguments).await
            }
            HoldRole::Effects | HoldRole::Orchestrator => {
                self.execute_effect(context, arguments).await
            }
        }
    }
}

impl HoldTool {
    async fn execute_application(
        &self,
        context: Arc<dyn ToolContext>,
        arguments: Value,
        hold_on_any_pause: bool,
    ) -> adk_rust::Result<Value> {
        let invocation_id = context.invocation_id().to_owned();
        if self.hold.is_fanout_parked(&invocation_id)
            || (hold_on_any_pause && self.hold.is_held(&invocation_id))
        {
            tracing::info!(
                event = "mixed_parent_call_held",
                "a nested child paused; the parent's later application call waits for the resume"
            );
            return Ok(held_call_result());
        }
        let call_id = context.function_call_id().to_owned();
        let agent = context.agent_name().to_owned();
        // An earlier attempt of this answer finished this child: serve it.
        if let Some(result) = self.hold.take_served(&invocation_id, &agent, &call_id) {
            return Ok(result);
        }
        if let Some(installed) = self.hold.take(&invocation_id, &agent, &call_id) {
            if installed.call.tool_name != self.inner.name()
                || installed.call.arguments != arguments
            {
                return Err(held_call_mismatch());
            }
            let result = match installed.call.outcome {
                HeldCallOutcome::Recorded(result) => result,
                HeldCallOutcome::MayHaveStarted => may_have_started_result(self.inner.name()),
                HeldCallOutcome::Run => match installed.journal {
                    Some(journal) => {
                        let decision = JournalDecision {
                            invocation_id: &installed.call.decision_invocation_id,
                            interrupt_id: &installed.call.interrupt_id,
                        };
                        journal
                            .run_recorded_unless(
                                &decision,
                                &call_id,
                                self.inner.execute(context, arguments),
                                |result| {
                                    super::application_tools::nested_application_interrupt_ids(
                                        result,
                                    )
                                    .is_some()
                                        || super::application_tools::is_fanout_parked_result(result)
                                },
                            )
                            .await?
                    }
                    // `install` refuses a call to run with no journal.
                    None => return Err(held_call_mismatch()),
                },
            };
            if super::application_tools::is_fanout_parked_result(&result) {
                self.hold.mark_fanout_parked(&invocation_id);
            } else if super::application_tools::nested_application_interrupt_ids(&result).is_some()
            {
                self.hold.hold(&invocation_id);
            }
            return Ok(result);
        }
        let result = self.inner.execute(context, arguments).await?;
        if super::application_tools::is_fanout_parked_result(&result) {
            self.hold.mark_fanout_parked(&invocation_id);
        } else if super::application_tools::nested_application_interrupt_ids(&result).is_some() {
            self.hold.hold(&invocation_id);
        } else if let Some((journal, decision_invocation_id, interrupt_id)) =
            self.hold.record_scope(&invocation_id, &agent, &call_id)
        {
            let decision = JournalDecision {
                invocation_id: &decision_invocation_id,
                interrupt_id: &interrupt_id,
            };
            journal.record_completed(&decision, &call_id, &result).await;
        }
        Ok(result)
    }

    async fn execute_orchestrator_launch(
        &self,
        context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        let invocation_id = context.invocation_id().to_owned();
        if self.hold.is_held(&invocation_id) {
            tracing::info!(
                event = "mixed_parent_call_held",
                "a nested capability paused; the parent's later launch call waits for the resume"
            );
            return Ok(held_call_result());
        }
        let call_id = context.function_call_id().to_owned();
        let agent = context.agent_name().to_owned();
        if let Some(result) = self.hold.take_served(&invocation_id, &agent, &call_id) {
            return Ok(result);
        }
        if let Some(installed) = self.hold.take(&invocation_id, &agent, &call_id) {
            if installed.call.tool_name != self.inner.name()
                || installed.call.arguments != arguments
            {
                return Err(held_call_mismatch());
            }
            let result = match installed.call.outcome {
                HeldCallOutcome::Recorded(result) => result,
                HeldCallOutcome::MayHaveStarted => may_have_started_result(self.inner.name()),
                HeldCallOutcome::Run => match installed.journal {
                    Some(journal) => {
                        let decision = JournalDecision {
                            invocation_id: &installed.call.decision_invocation_id,
                            interrupt_id: &installed.call.interrupt_id,
                        };
                        journal
                            .run_recorded_unless(
                                &decision,
                                &call_id,
                                self.inner.execute(context, arguments),
                                |result| {
                                    super::application_tools::nested_application_interrupt_ids(
                                        result,
                                    )
                                    .is_some()
                                        || super::application_tools::is_fanout_parked_result(result)
                                },
                            )
                            .await?
                    }
                    // `install` refuses a call to run with no journal.
                    None => return Err(held_call_mismatch()),
                },
            };
            if super::application_tools::is_fanout_parked_result(&result) {
                self.hold.mark_fanout_parked(&invocation_id);
            } else if super::application_tools::nested_application_interrupt_ids(&result).is_some()
            {
                self.hold.hold(&invocation_id);
            }
            return Ok(result);
        }
        let result = self.inner.execute(context, arguments).await?;
        if super::application_tools::is_fanout_parked_result(&result) {
            self.hold.mark_fanout_parked(&invocation_id);
        } else if super::application_tools::nested_application_interrupt_ids(&result).is_some() {
            self.hold.hold(&invocation_id);
        } else if let Some((journal, decision_invocation_id, interrupt_id)) =
            self.hold.record_scope(&invocation_id, &agent, &call_id)
        {
            let decision = JournalDecision {
                invocation_id: &decision_invocation_id,
                interrupt_id: &interrupt_id,
            };
            journal.record_completed(&decision, &call_id, &result).await;
        }
        Ok(result)
    }

    async fn execute_effect(
        &self,
        context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        let invocation_id = context.invocation_id().to_owned();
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
        let Some(installed) = self
            .hold
            .take(&invocation_id, context.agent_name(), &call_id)
        else {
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

    struct FixedTurnContext {
        invocation_id: String,
        call_id: String,
        content: adk_rust::Content,
        actions: Mutex<adk_rust::EventActions>,
    }

    #[async_trait]
    impl ReadonlyContext for FixedTurnContext {
        fn invocation_id(&self) -> &str {
            &self.invocation_id
        }
        fn agent_name(&self) -> &'static str {
            "orchestrator-root"
        }
        fn user_id(&self) -> &'static str {
            "user-1"
        }
        fn app_name(&self) -> &'static str {
            "elitea-agent-v1"
        }
        fn session_id(&self) -> &'static str {
            "session-1"
        }
        fn branch(&self) -> &'static str {
            ""
        }
        fn user_content(&self) -> &adk_rust::Content {
            &self.content
        }
    }

    #[async_trait]
    impl adk_rust::CallbackContext for FixedTurnContext {
        fn artifacts(&self) -> Option<Arc<dyn adk_rust::Artifacts>> {
            None
        }
    }

    #[async_trait]
    impl ToolContext for FixedTurnContext {
        fn function_call_id(&self) -> &str {
            &self.call_id
        }
        fn actions(&self) -> adk_rust::EventActions {
            self.actions
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner)
                .clone()
        }
        fn set_actions(&self, actions: adk_rust::EventActions) {
            *self
                .actions
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner) = actions;
        }
        async fn search_memory(
            &self,
            _query: &str,
        ) -> adk_rust::Result<Vec<adk_rust::MemoryEntry>> {
            Ok(Vec::new())
        }
    }

    struct CountingTool {
        name: &'static str,
        calls: Arc<std::sync::atomic::AtomicUsize>,
        response: Value,
    }

    #[async_trait]
    impl Tool for CountingTool {
        fn name(&self) -> &str {
            self.name
        }
        fn description(&self) -> &'static str {
            "probe"
        }
        async fn execute(
            &self,
            _context: Arc<dyn ToolContext>,
            _arguments: Value,
        ) -> adk_rust::Result<Value> {
            self.calls.fetch_add(1, std::sync::atomic::Ordering::AcqRel);
            Ok(self.response.clone())
        }
    }

    #[tokio::test(flavor = "current_thread")]
    async fn orchestrator_launch_pause_holds_later_effect_and_launch_calls() {
        use std::sync::atomic::{AtomicUsize, Ordering};

        let hold = TurnHold::default();
        let launch_calls = Arc::new(AtomicUsize::new(0));
        let effect_calls = Arc::new(AtomicUsize::new(0));
        let pausing = super::super::application_tools::nested_interrupt_result(
            &std::collections::BTreeSet::from(["int-1".to_owned()]),
        );
        let orch_inner = Arc::new(adk_rust::tool::BasicToolset::new(
            super::super::orchestrator::ORCHESTRATOR_TOOLSET_NAME,
            vec![Arc::new(CountingTool {
                name: super::super::orchestrator::LAUNCH_CAPABILITY_TOOL_NAME,
                calls: Arc::clone(&launch_calls),
                response: pausing.clone(),
            }) as Arc<dyn Tool>],
        ));
        let effect_inner = Arc::new(adk_rust::tool::BasicToolset::new(
            "github",
            vec![Arc::new(CountingTool {
                name: "side_effect_tool",
                calls: Arc::clone(&effect_calls),
                response: json!({"ok": true}),
            }) as Arc<dyn Tool>],
        ));
        let orch = hold.hold_orchestrator(orch_inner);
        let effect = hold.hold_effects(effect_inner);
        let ctx = |call_id: &str| -> Arc<dyn ToolContext> {
            Arc::new(FixedTurnContext {
                invocation_id: "inv-orch-hold".to_owned(),
                call_id: call_id.to_owned(),
                content: adk_rust::Content::new("user"),
                actions: Mutex::default(),
            })
        };
        let orch_tool = orch
            .tools(ctx("lookup"))
            .await
            .expect("orch tools")
            .remove(0);
        let effect_tool = effect
            .tools(ctx("lookup"))
            .await
            .expect("effect tools")
            .remove(0);

        let first = orch_tool
            .execute(ctx("call-1"), json!({"kind": "agent"}))
            .await
            .expect("first launch");
        assert_eq!(first, pausing);
        assert!(hold.is_held("inv-orch-hold"));

        let second = effect_tool
            .execute(ctx("call-2"), json!({}))
            .await
            .expect("held effect");
        assert!(is_held_call_result(&second));

        let third = orch_tool
            .execute(ctx("call-3"), json!({"kind": "agent"}))
            .await
            .expect("held second launch");
        assert!(is_held_call_result(&third));

        assert_eq!(launch_calls.load(Ordering::Acquire), 1);
        assert_eq!(effect_calls.load(Ordering::Acquire), 0);
    }

    async fn test_session_journal() -> (
        Arc<adk_rust::session::InMemorySessionService>,
        super::super::dispatch_journal::DispatchJournal,
    ) {
        use adk_rust::session::{CreateRequest, InMemorySessionService, SessionService};
        let sessions = Arc::new(InMemorySessionService::new());
        sessions
            .create(CreateRequest {
                app_name: "elitea-agent-v1".to_owned(),
                user_id: "user-1".to_owned(),
                session_id: Some("session-1".to_owned()),
                state: std::collections::HashMap::new(),
            })
            .await
            .expect("session");
        let journal = super::super::dispatch_journal::DispatchJournal::new(
            sessions.clone(),
            adk_rust::AdkIdentity::new(
                adk_rust::AppName::new("elitea-agent-v1").expect("app"),
                adk_rust::UserId::new("user-1").expect("user"),
                adk_rust::SessionId::new("session-1").expect("session"),
            ),
            super::super::dispatch_journal::DispatchOwner::new("exec-1", 1),
            super::super::dispatch_journal::DispatchAbort::default(),
        );
        (sessions, journal)
    }

    #[tokio::test(flavor = "current_thread")]
    async fn orchestrator_held_launch_pause_skips_journal_completed_and_reholds() {
        use adk_rust::session::{GetRequest, SessionService};
        use std::sync::atomic::{AtomicUsize, Ordering};

        let (sessions, journal) = test_session_journal().await;
        let hold = TurnHold::default();
        let launch_args =
            json!({"kind": "agent", "id": "00000000-0000-0000-0000-000000000010", "task": "b"});
        hold.install(
            "orchestrator-root",
            vec![HeldCall {
                call_id: "call-b".to_owned(),
                tool_name: super::super::orchestrator::LAUNCH_CAPABILITY_TOOL_NAME.to_owned(),
                arguments: launch_args.clone(),
                ordinal: 2,
                outcome: HeldCallOutcome::Run,
                decision_invocation_id: "inv-orig".to_owned(),
                interrupt_id: "int-a".to_owned(),
            }],
            Some(&journal),
        )
        .expect("install held launch");

        let pausing = super::super::application_tools::nested_interrupt_result(
            &std::collections::BTreeSet::from(["int-b".to_owned()]),
        );
        let launch_calls = Arc::new(AtomicUsize::new(0));
        let effect_calls = Arc::new(AtomicUsize::new(0));
        let orch = hold.hold_orchestrator(Arc::new(adk_rust::tool::BasicToolset::new(
            super::super::orchestrator::ORCHESTRATOR_TOOLSET_NAME,
            vec![Arc::new(CountingTool {
                name: super::super::orchestrator::LAUNCH_CAPABILITY_TOOL_NAME,
                calls: Arc::clone(&launch_calls),
                response: pausing.clone(),
            }) as Arc<dyn Tool>],
        )));
        let effect = hold.hold_effects(Arc::new(adk_rust::tool::BasicToolset::new(
            "github",
            vec![Arc::new(CountingTool {
                name: "side_effect",
                calls: Arc::clone(&effect_calls),
                response: json!({"ok": true}),
            }) as Arc<dyn Tool>],
        )));
        let ctx = |call_id: &str| -> Arc<dyn ToolContext> {
            Arc::new(FixedTurnContext {
                invocation_id: "inv-resume".to_owned(),
                call_id: call_id.to_owned(),
                content: adk_rust::Content::new("user"),
                actions: Mutex::default(),
            })
        };
        let orch_tool = orch.tools(ctx("lookup")).await.expect("orch").remove(0);
        let eff_tool = effect.tools(ctx("lookup")).await.expect("eff").remove(0);
        assert_eq!(
            orch_tool
                .execute(ctx("call-b"), launch_args)
                .await
                .expect("pause"),
            pausing
        );
        assert!(hold.is_held("inv-resume"));
        assert!(is_held_call_result(
            &eff_tool
                .execute(ctx("call-c"), json!({}))
                .await
                .expect("held effect")
        ));
        assert_eq!(launch_calls.load(Ordering::Acquire), 1);
        assert_eq!(effect_calls.load(Ordering::Acquire), 0);

        let stored = sessions
            .get(GetRequest {
                app_name: "elitea-agent-v1".to_owned(),
                user_id: "user-1".to_owned(),
                session_id: "session-1".to_owned(),
                num_recent_events: None,
                after: None,
            })
            .await
            .expect("get session");
        let recorded = super::super::dispatch_journal::recorded_dispatches_answering(
            &stored.events().all(),
            "inv-orig",
            |id| id == "int-a",
        )
        .expect("parse journal");
        assert!(recorded.dispatched.contains("call-b"));
        assert!(!recorded.completed.contains_key("call-b"));
    }

    #[test]
    fn invocation_scoped_held_calls_isolate_concurrent_map_items_and_clear_on_exit() {
        let hold = TurnHold::default();
        let make = |id: &str| HeldCall {
            call_id: id.to_owned(),
            tool_name: "effect_tool".to_owned(),
            arguments: json!({}),
            ordinal: 2,
            outcome: HeldCallOutcome::MayHaveStarted,
            decision_invocation_id: "inv-orig".to_owned(),
            interrupt_id: "int-1".to_owned(),
        };

        // Root caller installs under root scope (`None`).
        hold.install("worker", vec![make("call-1")], None)
            .expect("root install");
        // Two concurrent Map items of the same saved agent share `call-1`.
        hold.install_for_invocation("elitea-child-1", "worker", vec![make("call-1")], None)
            .expect("item 1 install");
        hold.install_for_invocation("elitea-child-2", "worker", vec![make("call-1")], None)
            .expect("item 2 install");

        // Item 1 exits on a re-park before consuming `call-1`; clearing removes
        // its stranded plan so Wake 2 installs cleanly without HeldCallError.
        hold.clear_invocation("elitea-child-1");
        hold.install_for_invocation("elitea-child-1-wake2", "worker", vec![make("call-1")], None)
            .expect("wake 2 install succeeds after clear");

        // A scoped child with no own plan must never consume the root's plan.
        hold.register_scoped_invocation("elitea-child-3");
        assert!(hold.take("elitea-child-3", "worker", "call-1").is_none());
        // Item 2 and root still have their own isolated plans.
        assert!(hold.take("elitea-child-2", "worker", "call-1").is_some());
        assert!(hold.take("root-inv", "worker", "call-1").is_some());
        hold.clear_invocation("elitea-child-1-wake2");
        hold.clear_invocation("elitea-child-3");
    }

    #[test]
    fn confirm_held_excluding_skips_untrusted_act_gate_candidates() {
        let held = vec![
            HeldCall {
                call_id: "c-approved".to_owned(),
                tool_name: "safe_tool".to_owned(),
                arguments: json!({"x": 1}),
                ordinal: 2,
                outcome: HeldCallOutcome::Run,
                decision_invocation_id: "inv".to_owned(),
                interrupt_id: "int-1".to_owned(),
            },
            HeldCall {
                call_id: "c-gated".to_owned(),
                tool_name: "send_email".to_owned(),
                arguments: json!({"to": "ops@example.com"}),
                ordinal: 3,
                outcome: HeldCallOutcome::Run,
                decision_invocation_id: "inv".to_owned(),
                interrupt_id: "int-1".to_owned(),
            },
        ];
        let config = confirm_held_excluding(adk_rust::RunConfig::default(), &held, |name| {
            name == "send_email"
        });
        assert_eq!(
            config.tool_confirmation_decisions.get("c-approved"),
            Some(&adk_rust::ToolConfirmationDecision::Approve)
        );
        assert!(!config.tool_confirmation_decisions.contains_key("c-gated"));
        assert!(
            !config
                .tool_confirmation_fingerprints
                .contains_key("c-gated")
        );
    }

    fn held_app_calls() -> Vec<HeldCall> {
        vec![
            HeldCall {
                call_id: "call-rec".to_owned(),
                tool_name: "sibling_app".to_owned(),
                arguments: json!({"step": 1}),
                ordinal: 2,
                outcome: HeldCallOutcome::Recorded(json!({"response": "cached"})),
                decision_invocation_id: "inv-orig".to_owned(),
                interrupt_id: "int-a".to_owned(),
            },
            HeldCall {
                call_id: "call-mhs".to_owned(),
                tool_name: "sibling_app".to_owned(),
                arguments: json!({"step": 2}),
                ordinal: 3,
                outcome: HeldCallOutcome::MayHaveStarted,
                decision_invocation_id: "inv-orig".to_owned(),
                interrupt_id: "int-a".to_owned(),
            },
            HeldCall {
                call_id: "call-run".to_owned(),
                tool_name: "sibling_app".to_owned(),
                arguments: json!({"step": 3}),
                ordinal: 4,
                outcome: HeldCallOutcome::Run,
                decision_invocation_id: "inv-orig".to_owned(),
                interrupt_id: "int-a".to_owned(),
            },
        ]
    }

    fn app_hold_toolset(
        fanout_park: Value,
        legacy_pause: Value,
    ) -> (
        Arc<adk_rust::tool::BasicToolset>,
        Arc<std::sync::atomic::AtomicUsize>,
        Arc<std::sync::atomic::AtomicUsize>,
    ) {
        let calls_fanout = Arc::new(std::sync::atomic::AtomicUsize::new(0));
        let calls_after = Arc::new(std::sync::atomic::AtomicUsize::new(0));
        let app_toolset = Arc::new(adk_rust::tool::BasicToolset::new(
            "apps",
            vec![
                Arc::new(CountingTool {
                    name: "fanout_pipe",
                    calls: Arc::clone(&calls_fanout),
                    response: fanout_park,
                }) as Arc<dyn Tool>,
                Arc::new(CountingTool {
                    name: "legacy_app",
                    calls: Arc::new(std::sync::atomic::AtomicUsize::new(0)),
                    response: legacy_pause,
                }) as Arc<dyn Tool>,
                Arc::new(CountingTool {
                    name: "sibling_app",
                    calls: Arc::clone(&calls_after),
                    response: json!({"response": "ran"}),
                }) as Arc<dyn Tool>,
            ],
        ));
        (app_toolset, calls_fanout, calls_after)
    }

    #[tokio::test]
    async fn execute_application_holds_and_journals_held_call_outcomes() {
        use adk_rust::session::{GetRequest, SessionService};
        use std::sync::atomic::Ordering;

        let (sessions, journal) = test_session_journal().await;
        let hold = TurnHold::default();
        let fanout_park = json!({
            "__elitea_nested_interrupt_v1": ["int-fo-1"],
            "__elitea_fanout_member_cards_v1": [{
                "schema": super::super::graph::FANOUT_PARKED_SCHEMA,
                "interrupt_id": "int-fo-1",
                "interrupt_key": "k".repeat(64),
                "decision_revision_seen": 1
            }]
        });
        let legacy_pause = super::super::application_tools::nested_interrupt_result(
            &std::collections::BTreeSet::from(["int-leg-1".to_owned()]),
        );
        let (app_toolset, calls_fanout, calls_after) =
            app_hold_toolset(fanout_park.clone(), legacy_pause.clone());
        let wrapped = hold.hold_applications(app_toolset, true);
        let ctx = |inv: &str, call_id: &str| -> Arc<dyn ToolContext> {
            Arc::new(FixedTurnContext {
                invocation_id: inv.to_owned(),
                call_id: call_id.to_owned(),
                content: adk_rust::Content::new("user"),
                actions: Mutex::default(),
            })
        };
        let tools = wrapped.tools(ctx("inv-1", "list")).await.expect("tools");
        let (fanout_tool, legacy_tool, sibling_tool) = (&tools[0], &tools[1], &tools[2]);
        assert_eq!(
            fanout_tool
                .execute(ctx("inv-park", "call-1"), json!({}))
                .await
                .expect("fanout"),
            fanout_park
        );
        assert!(hold.is_fanout_parked("inv-park"));
        assert!(is_held_call_result(
            &sibling_tool
                .execute(ctx("inv-park", "call-2"), json!({}))
                .await
                .expect("held sibling")
        ));
        assert_eq!(calls_after.load(Ordering::Acquire), 0);
        assert_eq!(
            legacy_tool
                .execute(ctx("inv-mix", "call-l"), json!({}))
                .await
                .expect("legacy"),
            legacy_pause
        );
        assert!(hold.is_held("inv-mix"));
        assert!(is_held_call_result(
            &fanout_tool
                .execute(ctx("inv-mix", "call-f"), json!({}))
                .await
                .expect("held fanout")
        ));
        assert_eq!(calls_fanout.load(Ordering::Acquire), 1);
        hold.install("orchestrator-root", held_app_calls(), Some(&journal))
            .expect("install held apps");
        assert_eq!(
            sibling_tool
                .execute(ctx("inv-res", "call-rec"), json!({"step": 1}))
                .await
                .expect("recorded"),
            json!({"response": "cached"})
        );
        let mhs = sibling_tool
            .execute(ctx("inv-res", "call-mhs"), json!({"step": 2}))
            .await
            .expect("may have started");
        assert_eq!(mhs["failure"]["code"], "RECOVERY_REFUSED");
        assert_eq!(calls_after.load(Ordering::Acquire), 0);
        assert_eq!(
            sibling_tool
                .execute(ctx("inv-res", "call-run"), json!({"step": 3}))
                .await
                .expect("run"),
            json!({"response": "ran"})
        );
        assert_eq!(calls_after.load(Ordering::Acquire), 1);

        let stored = sessions
            .get(GetRequest {
                app_name: "elitea-agent-v1".to_owned(),
                user_id: "user-1".to_owned(),
                session_id: "session-1".to_owned(),
                num_recent_events: None,
                after: None,
            })
            .await
            .expect("get session");
        let recorded = super::super::dispatch_journal::recorded_dispatches_answering(
            &stored.events().all(),
            "inv-orig",
            |id| id == "int-a",
        )
        .expect("parse journal");
        assert!(!recorded.dispatched.contains("call-run"));
        assert!(recorded.completed.contains_key("call-run"));
    }
}
