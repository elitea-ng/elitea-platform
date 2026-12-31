//! The single-owner fan-out runner shared by Parallel and Map (design §2).
//!
//! One task owns the activation. Children are futures in one bounded
//! `FuturesUnordered`; the loop is one `select!` over:
//! - a child settling (or pausing);
//! - the decision tick, armed **only while a card is open**: 1 s, doubling to
//!   5 s while fetches bring nothing new, back to 1 s when a card opens;
//! - the activation deadline and the stop latch.
//!
//! It never sleeps to poll. It writes nothing to the parent: the planner
//! freezes before and joins after. Per-interrupt decisions are applied through
//! [`super::apply::classify`] against the child's own checkpoint, and acknowledged
//! only after the resumed child saved again.
//!
//! Rules:
//! - A child paused with several cards resumes once all of its cards are
//!   decided (one resume carries that child's whole decision set); siblings
//!   never wait for each other.
//! - The runner parks as soon as nothing can run and at least one card is
//!   open, after one final fetch that brought nothing new.
//! - A restore (any child already paused or settled) fetches once at once,
//!   so a decision applied before a crash is acknowledged even when no card
//!   is open any more. A fresh activation never fetches without a card.
//! - Lease loss is a control stop (`LeaseLost`); the replacement claim
//!   restores everything from checkpoints.
//! - The deadline parks if only paused children remain, otherwise it stops the
//!   running children and fails.
//! - `on_error: stop` closes admission on the first failure; the planner then
//!   fails the node after the running children drain.
//! - Delegated auth (`authorize`, `skip`) applies only at the park boundary
//!   (the delegated-auth spike fallback, design §5.6): the credential reaches
//!   a child through the continuation's command, not under the live claim.
//!   Only an execution's restore fetch delivers these
//!   decisions; live ticks and the final fetch leave them `DECIDED`, so Main
//!   admits the `fanout_wake` continuation that applies them.

use std::collections::{BTreeMap, BTreeSet};
use std::future::Future;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::Duration;

use async_trait::async_trait;
use futures::future::BoxFuture;
use futures::stream::{FuturesUnordered, StreamExt};
use tokio::sync::Notify;
use tokio::time::Instant;

use super::admission::{
    ActivePermitSlot, ChildPermit, ChildPermits, run_with_child_permit, with_released_child_permit,
};
use super::apply::{ApplyOutcome, CardIdentity, ChildCheckpointView, classify};
use super::decision_hub::{DecisionHub, RunnerDecisionHandle};
use super::plan::{ChildTerminal, OnError, SettledChild};
use super::run_budget::{OpenInterruptGuard, RunFanoutBudget};
use crate::graph::fanout_budget::{
    CANCEL_CLEANUP, DECISION_TICK_INITIAL, DECISION_TICK_MAX, MAX_FANOUT_CHILDREN,
    MAX_FANOUT_CONCURRENCY, MAX_FETCH_DECISIONS, MAX_OPEN_INTERRUPTS,
};

/// The owner's stop latch (durable Stop, lease probe, root cancel). Children
/// read [`FanoutStop::is_fired`]; the runner awaits [`FanoutStop::fired`].
#[derive(Default)]
pub struct FanoutStop {
    fired: AtomicBool,
    drain_timed_out: AtomicBool,
    notify: Notify,
}

impl FanoutStop {
    pub fn fire(&self) {
        self.fired.store(true, Ordering::Release);
        self.notify.notify_waiters();
    }

    #[must_use]
    pub fn is_fired(&self) -> bool {
        self.fired.load(Ordering::Acquire)
    }

    pub fn mark_drain_timed_out(&self) {
        self.drain_timed_out.store(true, Ordering::Release);
    }

    #[must_use]
    pub fn drain_timed_out(&self) -> bool {
        self.drain_timed_out.load(Ordering::Acquire)
    }

    pub async fn fired(&self) {
        let notified = self.notify.notified();
        tokio::pin!(notified);
        notified.as_mut().enable();
        if self.is_fired() {
            return;
        }
        notified.await;
    }
}

/// One decision as the private fetch returned it (contract §7). The runner
/// never inspects `action`, `value` or `credential_ref`; the child adapter
/// turns them into resume controls. Its `Debug` never prints the value or
/// the credential reference (FU-250): only whether they are present.
#[derive(Clone, Eq, PartialEq)]
pub struct FetchedDecision {
    pub interrupt_key: String,
    pub request_id: String,
    pub revision: u64,
    pub decision_sha256: String,
    pub action: String,
    pub value: Option<String>,
    pub credential_ref: Option<String>,
}

impl std::fmt::Debug for FetchedDecision {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        formatter
            .debug_struct("FetchedDecision")
            .field("interrupt_key", &self.interrupt_key)
            .field("request_id", &self.request_id)
            .field("revision", &self.revision)
            .field("decision_sha256", &self.decision_sha256)
            .field("action", &self.action)
            .field("value", &self.value.as_ref().map(|_| "<redacted>"))
            .field(
                "credential_ref",
                &self.credential_ref.as_ref().map(|_| "<redacted>"),
            )
            .finish()
    }
}

/// One fetch result.
#[derive(Clone, Debug, Default, Eq, PartialEq)]
pub struct DecisionBatch {
    pub decisions: Vec<FetchedDecision>,
    pub decision_revision: u64,
}

/// The ACK outcome (contract §7).
#[derive(Clone, Debug, Eq, PartialEq)]
pub enum AckResult {
    Applied { child_checkpoint_id: String },
    Stale,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, thiserror::Error)]
pub enum DecisionError {
    /// One bounded attempt failed (network, Main busy). Retried by the next
    /// tick or the next fetch; never fatal on its own.
    #[error("graph.fanout.decisions_unavailable")]
    Unavailable,
    /// Main refused the claim or fence: this execution lost its lease.
    #[error("graph.fanout.decisions_lease_lost")]
    LeaseLost,
    /// Upstream ledger returned a malformed/oversized batch (contract breach).
    #[error("graph.fanout.decisions_fault")]
    Fault,
}

/// Main's decision ledger as the Worker sees it (claim-fenced fetch/ACK).
#[async_trait]
pub trait DecisionSource: Send + Sync {
    async fn fetch(&self) -> Result<DecisionBatch, DecisionError>;
    async fn ack(
        &self,
        decision: &FetchedDecision,
        result: &AckResult,
    ) -> Result<(), DecisionError>;
}

/// A child as its own checkpoint restores it.
#[derive(Clone, Debug, PartialEq)]
pub enum RestoredChild {
    /// Not started, or found mid-run: it must run (the adapter applies the
    /// D2 "may have started" rule for an effectful tool in flight).
    Pending,
    Paused {
        checkpoint_id: String,
        cards: Vec<CardIdentity>,
        /// True when the pause belongs to a nested fan-out occurrence whose
        /// inner runner owns card frames, decision classification, and ACKs.
        delegated_nested_fanout: bool,
    },
    Settled(ChildTerminal),
}

/// What one child invocation ended with.
#[derive(Clone, Debug, PartialEq)]
pub enum ChildRun {
    Settled {
        terminal: ChildTerminal,
        checkpoint_id: String,
    },
    Paused {
        checkpoint_id: String,
        cards: Vec<CardIdentity>,
        /// True when the pause came from a nested fan-out occurrence whose
        /// inner runner already emitted card frames and owns decision ACKs.
        delegated_nested_fanout: bool,
    },
    LeaseLost,
    Cancelled,
}

/// Fan-out member lifecycle (contract §9 `fanout-member-status`).
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum MemberStatus {
    Start,
    End,
    Paused { open_interrupts: usize },
    Failed,
    Cancelled,
}

/// The planner's children (Parallel branches or Map items), in declared order.
#[async_trait]
pub trait FanoutChildren: Send + Sync {
    /// `(key, node)` per child in declared order.
    fn members(&self) -> &[(String, String)];
    /// Restore every child from its own checkpoint (batched by the store).
    async fn restore(&self) -> Result<Vec<RestoredChild>, FanoutRunError>;
    /// The child's latest checkpoint, for the apply proof.
    async fn latest(&self, child: usize) -> Result<ChildCheckpointView, FanoutRunError>;
    /// Run the child: fresh or continued when `decisions` is empty, resumed
    /// with exactly that child's decisions otherwise.
    fn run(&self, child: usize, decisions: Vec<FetchedDecision>) -> BoxFuture<'static, ChildRun>;
    /// The child and its latest checkpoint for a key that is not an open card
    /// but belongs to an earlier pause of one of the children (a decision
    /// applied before a crash whose ACK was lost). `None`: a foreign key.
    async fn answered_pause(
        &self,
        _interrupt_key: &str,
    ) -> Result<Option<(usize, ChildCheckpointView)>, FanoutRunError> {
        Ok(None)
    }
}

/// Frames the runner raises, in order, before it goes on. Card frames are
/// never coalesced. A frame the host cannot deliver stops the run
/// ([`FanoutRunError::FrameUndelivered`]): Main raises a card only from its
/// frame, so an undelivered card could never be decided.
#[async_trait]
pub trait FanoutEvents: Send + Sync {
    async fn card_opened(&self, _child: usize, _card: &CardIdentity) -> Result<(), FanoutRunError> {
        Ok(())
    }
    async fn member(&self, _child: usize, _status: MemberStatus) -> Result<(), FanoutRunError> {
        Ok(())
    }
}

/// No frames (tests, hosts without a stream).
pub struct NoEvents;
impl FanoutEvents for NoEvents {}

/// A ledger with nothing decided: every fetch is empty and every ACK is a
/// no-op. Hosts use it until a claim-fenced decision client is wired, so a
/// paused child parks the activation instead of running without a decision.
pub struct NoDecisions;

#[async_trait]
impl DecisionSource for NoDecisions {
    async fn fetch(&self) -> Result<DecisionBatch, DecisionError> {
        Ok(DecisionBatch::default())
    }

    async fn ack(
        &self,
        _decision: &FetchedDecision,
        _result: &AckResult,
    ) -> Result<(), DecisionError> {
        Ok(())
    }
}

#[derive(Clone, Debug)]
pub struct FanoutRunnerConfig {
    pub max_concurrency: usize,
    pub on_error: OnError,
    pub deadline: Option<Instant>,
}

#[derive(Clone, Debug, PartialEq)]
pub enum RunnerOutcome {
    /// Every admitted child is terminal. Under `on_error: stop` after a
    /// failure, unstarted children are absent; the planner fails the node.
    Settled(Vec<SettledChild>),
    /// Nothing can run; these cards are open. The execution parks.
    Parked {
        open: Vec<CardIdentity>,
        decision_revision_seen: u64,
    },
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, thiserror::Error)]
pub enum FanoutRunError {
    #[error("graph.fanout.lease_lost")]
    LeaseLost,
    #[error("graph.fanout.cancelled")]
    Cancelled,
    #[error("graph.fanout.cancellation_cleanup_failed")]
    CancelCleanupExceeded,
    #[error("graph.fanout.deadline_exceeded")]
    DeadlineExceeded,
    #[error("graph.fanout.too_many_open_interrupts")]
    TooManyOpenInterrupts,
    #[error("graph.fanout.invalid_configuration")]
    InvalidConfiguration,
    #[error("graph.fanout.corrupt_child")]
    CorruptChild,
    #[error("graph.fanout.frame_undelivered")]
    FrameUndelivered,
    /// The ledger broke its contract: a fetch longer than its bound. The
    /// transport refuses such a batch, so reaching the runner is an
    /// invariant breach, never a silent truncation.
    #[error("graph.fanout.ledger_fault")]
    LedgerFault,
    /// No fetch of this execution succeeded before the activation deadline
    /// (or the park-fetch bound): the run never parks on a ledger it has not
    /// read, since a park must report the decision revision it saw.
    #[error("graph.fanout.ledger_unavailable")]
    LedgerUnavailable,
}

/// The longest a run waits for its first successful fetch before parking,
/// when its activation has no earlier deadline.
const MAX_PARK_FETCH_WAIT: Duration = Duration::from_secs(120);
/// First retry delay of that wait; it doubles up to `PARK_FETCH_RETRY_CAP`.
const PARK_FETCH_RETRY_START: Duration = Duration::from_millis(250);
const PARK_FETCH_RETRY_CAP: Duration = Duration::from_secs(5);

enum Slot {
    Queued(Vec<FetchedDecision>),
    /// Waiting for a worker-wide [`ChildPermit`]; no `Start` frame emitted yet.
    AwaitingPermit(Vec<FetchedDecision>),
    Running,
    Paused {
        cards: Vec<CardIdentity>,
        /// Decisions proven against this pause, waiting for the rest of the
        /// child's cards (or any single decision when `delegated_nested_fanout`).
        ready: BTreeMap<String, FetchedDecision>,
        delegated_nested_fanout: bool,
    },
    Done(ChildTerminal),
}

/// Backoff of the decision tick (1, 2, 4, 5, 5 … seconds).
struct Tick {
    delay: Duration,
    next: Instant,
}

impl Tick {
    fn reset(now: Instant) -> Self {
        Self {
            delay: DECISION_TICK_INITIAL,
            next: now + DECISION_TICK_INITIAL,
        }
    }

    fn after_fetch(&mut self, now: Instant, brought_news: bool) {
        self.delay = if brought_news {
            DECISION_TICK_INITIAL
        } else {
            (self.delay * 2).min(DECISION_TICK_MAX)
        };
        self.next = now + self.delay;
    }
}

pub struct FanoutRunner {
    children: Arc<dyn FanoutChildren>,
    decisions: Arc<dyn DecisionSource>,
    decision_handle: Option<RunnerDecisionHandle>,
    events: Arc<dyn FanoutEvents>,
    permits: ChildPermits,
    run_budget: Arc<RunFanoutBudget>,
    stop: Arc<FanoutStop>,
    config: FanoutRunnerConfig,
}

type Running = FuturesUnordered<BoxFuture<'static, (usize, Vec<FetchedDecision>, ChildRun)>>;
type WaitingPermits = FuturesUnordered<BoxFuture<'static, (usize, ChildPermit)>>;

struct Loop {
    slots: Vec<Slot>,
    /// Decisions delivered to a running child, acknowledged when it saves again.
    delivered: BTreeSet<String>,
    /// Delegated nested fan-out keys handed back to this outer runner's
    /// `handoff_keys` while the owning branch wakes, released after settle.
    delegated_in_flight: BTreeMap<usize, Vec<String>>,
    /// Decisions for a child that is running: re-examined when it pauses.
    held: BTreeMap<String, FetchedDecision>,
    revision_seen: u64,
    /// At least one fetch of this execution succeeded: only then is
    /// `revision_seen` a revision this execution actually read.
    fetched: bool,
    admission_open: bool,
    tick: Option<Tick>,
    open_guard: Option<OpenInterruptGuard>,
}

impl FanoutRunner {
    pub fn new(
        children: Arc<dyn FanoutChildren>,
        decisions: Arc<dyn DecisionSource>,
        events: Arc<dyn FanoutEvents>,
        permits: ChildPermits,
        stop: Arc<FanoutStop>,
        config: FanoutRunnerConfig,
    ) -> Result<Self, FanoutRunError> {
        let count = children.members().len();
        if count == 0
            || count > MAX_FANOUT_CHILDREN
            || !(1..=MAX_FANOUT_CONCURRENCY).contains(&config.max_concurrency)
        {
            return Err(FanoutRunError::InvalidConfiguration);
        }
        Ok(Self {
            children,
            decisions,
            decision_handle: None,
            events,
            permits,
            run_budget: Arc::new(RunFanoutBudget::new()),
            stop,
            config,
        })
    }

    /// Share a run-wide [`RunFanoutBudget`] across concurrent/nested runners.
    #[must_use]
    pub fn with_run_budget(mut self, budget: Arc<RunFanoutBudget>) -> Self {
        self.run_budget = budget;
        self
    }

    /// Route all fetches and ACKs through the run's central [`DecisionHub`].
    ///
    /// Registers immediately in `initializing = true` so sibling runners
    /// cannot falsely acknowledge this runner's keys as `Stale` between
    /// construction and the start of [`Self::run`].
    ///
    /// # Errors
    ///
    /// [`FanoutRunError::InvalidConfiguration`] when the hub already holds
    /// [`super::decision_hub::MAX_REGISTERED_RUNNERS`] active runners.
    pub fn with_decision_hub(mut self, hub: &Arc<DecisionHub>) -> Result<Self, FanoutRunError> {
        let handle = hub
            .register_runner()
            .map_err(|_| FanoutRunError::InvalidConfiguration)?;
        self.decision_handle = Some(handle);
        Ok(self)
    }

    /// Route all fetches and ACKs through an already registered hub handle.
    ///
    /// A host registers the handle (`DecisionHub::register_runner`) as soon as
    /// the activation starts, before its children are prepared, so a sibling
    /// runner that is already fetching never acknowledges a decision of this
    /// not yet built runner as `Stale`. The handle stays `initializing` until
    /// [`Self::run`] has registered the restored cards.
    #[must_use]
    pub fn with_decision_handle(mut self, handle: RunnerDecisionHandle) -> Self {
        self.decision_handle = Some(handle);
        self
    }

    /// Run the activation to a join or a park. If called inside an outer
    /// runner's child future on the same task, yields the outer permit while
    /// this runner executes and re-acquires it on return.
    pub async fn run(self) -> Result<RunnerOutcome, FanoutRunError> {
        with_released_child_permit(self.run_inner()).await
    }

    async fn restore_loop(
        &self,
        decision_handle: Option<&RunnerDecisionHandle>,
    ) -> Result<Loop, FanoutRunError> {
        let restored = self.children.restore().await?;
        if restored.len() != self.children.members().len() {
            return Err(FanoutRunError::CorruptChild);
        }
        // A re-entered occurrence (any child already paused or settled) may
        // hold a decision applied before a crash whose ACK was lost; a fresh
        // activation cannot hold one.
        let reentered = restored
            .iter()
            .any(|child| !matches!(child, RestoredChild::Pending));
        let mut state = Loop {
            slots: Vec::with_capacity(restored.len()),
            delivered: BTreeSet::new(),
            delegated_in_flight: BTreeMap::new(),
            held: BTreeMap::new(),
            revision_seen: 0,
            fetched: false,
            admission_open: true,
            tick: None,
            open_guard: None,
        };
        let mut restored_cards = Vec::new();
        for (child, restored) in restored.into_iter().enumerate() {
            state.slots.push(match restored {
                RestoredChild::Pending => Slot::Queued(Vec::new()),
                RestoredChild::Paused {
                    cards,
                    delegated_nested_fanout,
                    ..
                } => {
                    if !delegated_nested_fanout {
                        restored_cards.extend(cards.iter().map(|card| (child, card.clone())));
                    }
                    Slot::Paused {
                        cards,
                        ready: BTreeMap::new(),
                        delegated_nested_fanout,
                    }
                }
                RestoredChild::Settled(terminal) => Slot::Done(terminal),
            });
        }
        self.check_open_cards(&mut state)?;
        sync_live_keys(&state, decision_handle);
        if let Some(handle) = decision_handle {
            handle.mark_ready();
        }
        // A restore fetches once, immediately: it applies decisions for open
        // cards (park-boundary auth included) and acknowledges ones applied
        // before a crash.
        if reentered {
            self.fetch_and_apply(&mut state, decision_handle, true)
                .await?;
        }
        // Re-raise the restored cards (ingestion is idempotent on the key),
        // except one this fetch already holds a decision for: it was raised
        // before its decision, and raising it again would show an answered
        // question as open (FU-249, a wake re-run from its park).
        for (child, card) in &restored_cards {
            if !decided(&state, &card.interrupt_key) {
                self.events.card_opened(*child, card).await?;
            }
        }
        if open_cards(&state) > 0 {
            state.tick = Some(Tick::reset(Instant::now()));
        }
        Ok(state)
    }

    async fn run_inner(mut self) -> Result<RunnerOutcome, FanoutRunError> {
        let decision_handle = self.decision_handle.take();
        let mut state = self.restore_loop(decision_handle.as_ref()).await?;
        let mut running: Running = FuturesUnordered::new();
        let mut waiting_permits: WaitingPermits = FuturesUnordered::new();
        loop {
            if let Err(error) = self
                .admit(
                    &mut state,
                    &mut running,
                    &mut waiting_permits,
                    decision_handle.as_ref(),
                )
                .await
            {
                return Err(self.drain_after_stop(running, waiting_permits, error).await);
            }
            if running.is_empty() && waiting_permits.is_empty() && !has_queued(&state) {
                if open_cards(&state) == 0 || !state.admission_open {
                    return Ok(RunnerOutcome::Settled(self.settled(state)));
                }
                // Final fetch before parking; continue only if it made a
                // child runnable (an ACK alone never spins this loop).
                self.fetch_and_apply(&mut state, decision_handle.as_ref(), false)
                    .await?;
                if !state.fetched {
                    self.fetch_until_read(&mut state, decision_handle.as_ref())
                        .await?;
                }
                if has_queued(&state) {
                    continue;
                }
                let open = open_card_list(&state);
                if let Some(handle) = &decision_handle {
                    let owner = parent_hub_runner_id(handle.hub());
                    handle.mark_parked_handoff(
                        open.iter().map(|card| card.interrupt_key.clone()),
                        owner,
                    );
                }
                return Ok(RunnerOutcome::Parked {
                    open,
                    decision_revision_seen: state.revision_seen,
                });
            }
            let tick_at = state.tick.as_ref().map(|tick| tick.next);
            let armed = tick_at.is_some() && open_cards(&state) > 0;
            let deadline = self.config.deadline;
            tokio::select! {
                biased;
                () = self.stop.fired() => {
                    return Err(self.drain_after_stop(running, waiting_permits, FanoutRunError::Cancelled).await);
                }
                () = sleep_until_opt(deadline), if deadline.is_some() => {
                    if running.is_empty() && waiting_permits.is_empty() && !has_queued(&state) {
                        continue;
                    }
                    self.stop.fire();
                    return Err(self.drain_after_stop(running, waiting_permits, FanoutRunError::DeadlineExceeded).await);
                }
                Some((child, permit)) = waiting_permits.next() => {
                    if let Err(error) = self
                        .start_with_permit(&mut state, &mut running, decision_handle.as_ref(), child, permit)
                        .await
                    {
                        return Err(self.drain_after_stop(running, waiting_permits, error).await);
                    }
                }
                Some((child, delivered, run)) = running.next() => {
                    match self
                        .settle(&mut state, decision_handle.as_ref(), child, delivered, run)
                        .await
                    {
                        Ok(None) => {}
                        Ok(Some(error)) | Err(error) => {
                            return Err(self.drain_after_stop(running, waiting_permits, error).await);
                        }
                    }
                }
                () = sleep_until_opt(tick_at), if armed => {
                    let news = match self.fetch_and_apply(&mut state, decision_handle.as_ref(), false).await {
                        Ok(news) => news,
                        Err(error) => {
                            return Err(self.drain_after_stop(running, waiting_permits, error).await);
                        }
                    };
                    if let Some(tick) = state.tick.as_mut() {
                        tick.after_fetch(Instant::now(), news);
                    }
                }
            }
        }
    }

    fn check_open_cards(&self, state: &mut Loop) -> Result<(), FanoutRunError> {
        let count = open_cards(state);
        if count > MAX_OPEN_INTERRUPTS {
            return Err(FanoutRunError::TooManyOpenInterrupts);
        }
        match &mut state.open_guard {
            Some(guard) => guard
                .update(count)
                .map_err(|_| FanoutRunError::TooManyOpenInterrupts)?,
            None if count > 0 => {
                let guard = self
                    .run_budget
                    .reserve_open_interrupts(count)
                    .map_err(|_| FanoutRunError::TooManyOpenInterrupts)?;
                state.open_guard = Some(guard);
            }
            None => {}
        }
        Ok(())
    }

    fn decision_source<'a>(
        &'a self,
        decision_handle: Option<&'a RunnerDecisionHandle>,
    ) -> &'a dyn DecisionSource {
        match decision_handle {
            Some(handle) => handle,
            None => self.decisions.as_ref(),
        }
    }

    async fn admit(
        &self,
        state: &mut Loop,
        running: &mut Running,
        waiting_permits: &mut WaitingPermits,
        decision_handle: Option<&RunnerDecisionHandle>,
    ) -> Result<(), FanoutRunError> {
        let mut in_flight = state
            .slots
            .iter()
            .filter(|slot| matches!(slot, Slot::Running | Slot::AwaitingPermit(_)))
            .count();
        for child in 0..state.slots.len() {
            if in_flight >= self.config.max_concurrency {
                break;
            }
            if !matches!(&state.slots[child], Slot::Queued(_)) {
                continue;
            }
            // `on_error: stop` closes all admission, resumes included.
            if !state.admission_open {
                break;
            }
            let Slot::Queued(decisions) = std::mem::replace(&mut state.slots[child], Slot::Running)
            else {
                continue;
            };
            in_flight += 1;
            if let Some(permit) = self.permits.try_acquire() {
                state.slots[child] = Slot::AwaitingPermit(decisions);
                self.start_with_permit(state, running, decision_handle, child, permit)
                    .await?;
            } else {
                state.slots[child] = Slot::AwaitingPermit(decisions);
                let permits = self.permits.clone();
                waiting_permits.push(Box::pin(async move { (child, permits.acquire().await) }));
            }
        }
        Ok(())
    }

    async fn start_with_permit(
        &self,
        state: &mut Loop,
        running: &mut Running,
        decision_handle: Option<&RunnerDecisionHandle>,
        child: usize,
        permit: ChildPermit,
    ) -> Result<(), FanoutRunError> {
        let Slot::AwaitingPermit(decisions) =
            std::mem::replace(&mut state.slots[child], Slot::Running)
        else {
            drop(permit);
            return Ok(());
        };
        if !state.admission_open {
            state.slots[child] = Slot::Queued(decisions);
            drop(permit);
            return Ok(());
        }
        self.events.member(child, MemberStatus::Start).await?;
        let slot = ActivePermitSlot::new(self.permits.clone(), permit);
        let run = self.children.run(child, decisions.clone());
        let parent_hub =
            decision_handle.map(|handle| (Arc::clone(handle.hub()), handle.runner_id()));
        running.push(Box::pin(run_with_child_permit(slot, async move {
            let outcome = match parent_hub {
                Some(parent) => PARENT_HUB_RUNNER.scope(parent, run).await,
                None => run.await,
            };
            (child, decisions, outcome)
        })));
        Ok(())
    }

    /// Apply one child's result. `Some(error)` is a control stop.
    async fn settle(
        &self,
        state: &mut Loop,
        decision_handle: Option<&RunnerDecisionHandle>,
        child: usize,
        delivered: Vec<FetchedDecision>,
        run: ChildRun,
    ) -> Result<Option<FanoutRunError>, FanoutRunError> {
        let checkpoint = match &run {
            ChildRun::Settled { checkpoint_id, .. } | ChildRun::Paused { checkpoint_id, .. } => {
                Some(checkpoint_id.clone())
            }
            ChildRun::LeaseLost | ChildRun::Cancelled => None,
        };
        // The resumed child saved again: ACK what it was resumed with.
        if let Some(checkpoint) = checkpoint {
            for decision in &delivered {
                state.delivered.remove(&decision.interrupt_key);
                self.ack(
                    decision_handle,
                    decision,
                    &AckResult::Applied {
                        child_checkpoint_id: checkpoint.clone(),
                    },
                )
                .await?;
            }
        }
        match run {
            ChildRun::Settled { terminal, .. } => {
                let failed = matches!(terminal, ChildTerminal::Failed(_));
                let status = if failed {
                    MemberStatus::Failed
                } else {
                    MemberStatus::End
                };
                if let Err(error) = self.events.member(child, status).await {
                    return Ok(Some(error));
                }
                if failed && self.config.on_error == OnError::Stop {
                    state.admission_open = false;
                }
                if let Some(keys) = state.delegated_in_flight.remove(&child)
                    && let Some(handle) = decision_handle
                {
                    handle.release_handoff_keys(&keys);
                }
                state.slots[child] = Slot::Done(terminal);
                let held = std::mem::take(&mut state.held);
                self.apply_decisions(state, decision_handle, held.into_values().collect())
                    .await?;
                Ok(None)
            }
            ChildRun::Paused {
                cards,
                delegated_nested_fanout,
                ..
            } => {
                if cards.is_empty() {
                    return Err(FanoutRunError::CorruptChild);
                }
                if !delegated_nested_fanout {
                    for card in &cards {
                        if let Err(error) = self.events.card_opened(child, card).await {
                            return Ok(Some(error));
                        }
                    }
                }
                let status = MemberStatus::Paused {
                    open_interrupts: cards.len(),
                };
                if let Err(error) = self.events.member(child, status).await {
                    return Ok(Some(error));
                }
                state.slots[child] = Slot::Paused {
                    cards,
                    ready: BTreeMap::new(),
                    delegated_nested_fanout,
                };
                self.check_open_cards(state)?;
                // Claim still-open nested cards into `live_keys` before
                // releasing any decided keys left in `handoff_keys`.
                sync_live_keys(state, decision_handle);
                if let Some(keys) = state.delegated_in_flight.remove(&child)
                    && let Some(handle) = decision_handle
                {
                    handle.release_handoff_keys(&keys);
                }
                // A new card resets the tick to 1 s.
                state.tick = Some(Tick::reset(Instant::now()));
                // Decisions held while it ran may answer the new pause.
                let held = std::mem::take(&mut state.held);
                self.apply_decisions(state, decision_handle, held.into_values().collect())
                    .await?;
                Ok(None)
            }
            ChildRun::LeaseLost => Ok(Some(FanoutRunError::LeaseLost)),
            ChildRun::Cancelled => {
                // The run stops as cancelled either way.
                let _ = self.events.member(child, MemberStatus::Cancelled).await;
                Ok(Some(FanoutRunError::Cancelled))
            }
        }
    }

    async fn ack(
        &self,
        decision_handle: Option<&RunnerDecisionHandle>,
        decision: &FetchedDecision,
        result: &AckResult,
    ) -> Result<(), FanoutRunError> {
        match self
            .decision_source(decision_handle)
            .ack(decision, result)
            .await
        {
            // A failed ACK is retried by the next fetch: the decision is still
            // DECIDED in Main and classifies as already applied or stale.
            Ok(()) | Err(DecisionError::Unavailable) => Ok(()),
            Err(DecisionError::LeaseLost) => Err(FanoutRunError::LeaseLost),
            Err(DecisionError::Fault) => Err(FanoutRunError::LedgerFault),
        }
    }

    /// Retry the fetch with bounded backoff until one succeeds, the
    /// activation deadline (at most `MAX_PARK_FETCH_WAIT`) passes, or the run
    /// is stopped. A run never parks on a ledger it has not read: its park
    /// reports the decision revision it saw, and Main settles the park on it.
    async fn fetch_until_read(
        &self,
        state: &mut Loop,
        decision_handle: Option<&RunnerDecisionHandle>,
    ) -> Result<(), FanoutRunError> {
        let bound = Instant::now() + MAX_PARK_FETCH_WAIT;
        let until = self
            .config
            .deadline
            .map_or(bound, |deadline| deadline.min(bound));
        let mut delay = PARK_FETCH_RETRY_START;
        while !state.fetched {
            let now = Instant::now();
            if now >= until {
                return Err(FanoutRunError::LedgerUnavailable);
            }
            tokio::select! {
                biased;
                () = self.stop.fired() => return Err(FanoutRunError::Cancelled),
                () = tokio::time::sleep_until((now + delay).min(until)) => {}
            }
            self.fetch_and_apply(state, decision_handle, false).await?;
            delay = (delay * 2).min(PARK_FETCH_RETRY_CAP);
        }
        Ok(())
    }

    /// One claim-fenced fetch and apply. `true` when it changed what can run.
    /// `restore`: the immediate fetch of an execution that restored open
    /// cards, the only fetch that delivers park-boundary (auth) decisions.
    async fn fetch_and_apply(
        &self,
        state: &mut Loop,
        decision_handle: Option<&RunnerDecisionHandle>,
        restore: bool,
    ) -> Result<bool, FanoutRunError> {
        let batch = match self.decision_source(decision_handle).fetch().await {
            Ok(batch) => batch,
            Err(DecisionError::Unavailable) => return Ok(false),
            Err(DecisionError::LeaseLost) => return Err(FanoutRunError::LeaseLost),
            Err(DecisionError::Fault) => return Err(FanoutRunError::LedgerFault),
        };
        state.fetched = true;
        state.revision_seen = state.revision_seen.max(batch.decision_revision);
        let mut decisions = batch.decisions;
        if decisions.len() > MAX_FETCH_DECISIONS {
            return Err(FanoutRunError::LedgerFault);
        }
        if !restore {
            decisions.retain(|decision| !is_park_boundary_action(&decision.action));
        }
        self.apply_decisions(state, decision_handle, decisions)
            .await
    }

    async fn apply_decisions(
        &self,
        state: &mut Loop,
        decision_handle: Option<&RunnerDecisionHandle>,
        decisions: Vec<FetchedDecision>,
    ) -> Result<bool, FanoutRunError> {
        let mut news = false;
        let mut live_changed = false;
        for decision in decisions {
            let key = decision.interrupt_key.clone();
            if state.delivered.contains(&key) {
                // Delivered to a running child; ACKed when it saves.
                continue;
            }
            let Some((child, card, delegated_nested_fanout)) = find_card(state, &key) else {
                // Not an open card: an earlier, already answered pause of a
                // child (ACK lost in a crash), or a foreign key.
                match self.children.answered_pause(&key).await? {
                    Some((_, ChildCheckpointView::Running { .. })) => {
                        if let Some(handle) = decision_handle {
                            handle.mark_answered_key(&key);
                        }
                        news |= state.held.insert(key, decision).is_none();
                    }
                    Some((_, latest)) => {
                        if let Some(handle) = decision_handle {
                            handle.mark_answered_key(&key);
                        }
                        news |= self
                            .ack_classified(decision_handle, &decision, None, &latest)
                            .await?;
                    }
                    None => {
                        self.ack(decision_handle, &decision, &AckResult::Stale)
                            .await?;
                        news = true;
                    }
                }
                continue;
            };
            if delegated_nested_fanout {
                // The nested fan-out runner owns checkpoint classification and
                // ACKs for inner cards; waking the branch on any decided card
                // lets it apply the decision against the inner checkpoint.
                if let Slot::Paused { ready, .. } = &mut state.slots[child]
                    && ready.insert(key, decision).is_none()
                {
                    news = true;
                }
                continue;
            }
            let latest = self.children.latest(child).await?;
            match classify(Some(&card), &latest) {
                ApplyOutcome::Apply => {
                    if let Slot::Paused { ready, .. } = &mut state.slots[child]
                        && ready.insert(key, decision).is_none()
                    {
                        news = true;
                    }
                }
                ApplyOutcome::Held => {
                    news |= state.held.insert(key, decision).is_none();
                }
                ApplyOutcome::Stale => {
                    // The child's checkpoint contradicts its open card: it can
                    // never be answered. Fail typed instead of parking forever.
                    self.ack(decision_handle, &decision, &AckResult::Stale)
                        .await?;
                    return Err(FanoutRunError::CorruptChild);
                }
                outcome @ ApplyOutcome::AlreadyApplied { .. } => {
                    if let Some(handle) = decision_handle {
                        handle.mark_answered_key(&key);
                    }
                    news |= self
                        .ack_classified(decision_handle, &decision, Some(outcome), &latest)
                        .await?;
                    // Already past this pause: continue from its checkpoint.
                    state.slots[child] = Slot::Queued(Vec::new());
                    live_changed = true;
                }
            }
        }
        let (resumed_news, resumed_live) = resume_ready_children(state, decision_handle);
        news |= resumed_news;
        live_changed |= resumed_live;
        if live_changed {
            self.check_open_cards(state)?;
            sync_live_keys(state, decision_handle);
        }
        Ok(news)
    }

    async fn ack_classified(
        &self,
        decision_handle: Option<&RunnerDecisionHandle>,
        decision: &FetchedDecision,
        outcome: Option<ApplyOutcome>,
        latest: &ChildCheckpointView,
    ) -> Result<bool, FanoutRunError> {
        let outcome = outcome.unwrap_or_else(|| match latest {
            ChildCheckpointView::Paused { checkpoint_id, .. }
            | ChildCheckpointView::Terminal { checkpoint_id } => ApplyOutcome::AlreadyApplied {
                child_checkpoint_id: checkpoint_id.clone(),
            },
            ChildCheckpointView::Running { .. } => ApplyOutcome::Held,
        });
        match outcome {
            ApplyOutcome::AlreadyApplied {
                child_checkpoint_id,
            } => {
                self.ack(
                    decision_handle,
                    decision,
                    &AckResult::Applied {
                        child_checkpoint_id,
                    },
                )
                .await?;
                Ok(true)
            }
            ApplyOutcome::Stale => {
                self.ack(decision_handle, decision, &AckResult::Stale)
                    .await?;
                Ok(true)
            }
            ApplyOutcome::Apply | ApplyOutcome::Held => Ok(false),
        }
    }

    /// Stop running children and bound their cleanup.
    async fn drain_after_stop(
        &self,
        mut running: Running,
        waiting_permits: WaitingPermits,
        error: FanoutRunError,
    ) -> FanoutRunError {
        // Cancel queued permit waiters immediately before waiting on live children.
        drop(waiting_permits);
        self.stop.fire();
        let drained = tokio::time::timeout(CANCEL_CLEANUP, async {
            while running.next().await.is_some() {}
        })
        .await;
        if drained.is_err() {
            self.stop.mark_drain_timed_out();
            if error == FanoutRunError::Cancelled {
                return FanoutRunError::CancelCleanupExceeded;
            }
        }
        error
    }

    fn settled(&self, state: Loop) -> Vec<SettledChild> {
        let members = self.children.members();
        state
            .slots
            .into_iter()
            .zip(members)
            .filter_map(|(slot, (key, node))| match slot {
                Slot::Done(terminal) => Some(SettledChild {
                    key: key.clone(),
                    node: node.clone(),
                    terminal,
                }),
                _ => None,
            })
            .collect()
    }
}

/// Decisions applied only when an execution restores (delegated auth).
fn is_park_boundary_action(action: &str) -> bool {
    matches!(action, "authorize" | "skip")
}

fn resume_ready_children(
    state: &mut Loop,
    decision_handle: Option<&RunnerDecisionHandle>,
) -> (bool, bool) {
    let mut news = false;
    let mut live_changed = false;
    for child in 0..state.slots.len() {
        let Slot::Paused {
            cards,
            ready,
            delegated_nested_fanout,
        } = &mut state.slots[child]
        else {
            continue;
        };
        if *delegated_nested_fanout {
            if !ready.is_empty() {
                let card_keys: Vec<String> = cards
                    .iter()
                    .map(|card| card.interrupt_key.clone())
                    .collect();
                if let Some(handle) = decision_handle {
                    handle.mark_parked_handoff(card_keys.iter().cloned(), Some(handle.runner_id()));
                }
                state.delegated_in_flight.insert(child, card_keys);
                state.slots[child] = Slot::Queued(Vec::new());
                news = true;
                live_changed = true;
            }
        } else if cards
            .iter()
            .all(|card| ready.contains_key(&card.interrupt_key))
        {
            let decisions = cards
                .iter()
                .filter_map(|card| ready.remove(&card.interrupt_key))
                .collect::<Vec<_>>();
            for decision in &decisions {
                state.delivered.insert(decision.interrupt_key.clone());
            }
            state.slots[child] = Slot::Queued(decisions);
            news = true;
            live_changed = true;
        }
    }
    (news, live_changed)
}

fn find_card(state: &Loop, key: &str) -> Option<(usize, CardIdentity, bool)> {
    state
        .slots
        .iter()
        .enumerate()
        .find_map(|(child, slot)| match slot {
            Slot::Paused {
                cards,
                delegated_nested_fanout,
                ..
            } => cards
                .iter()
                .find(|card| card.interrupt_key == key)
                .map(|card| (child, card.clone(), *delegated_nested_fanout)),
            _ => None,
        })
}

fn open_cards(state: &Loop) -> usize {
    state
        .slots
        .iter()
        .map(|slot| match slot {
            Slot::Paused { cards, .. } => cards.len(),
            _ => 0,
        })
        .sum()
}

/// Whether the loop already holds a decision for `key`: delivered to a
/// resumed child, ready beside a paused child's other cards, or held.
fn decided(state: &Loop, key: &str) -> bool {
    state.delivered.contains(key)
        || state.held.contains_key(key)
        || state
            .slots
            .iter()
            .any(|slot| matches!(slot, Slot::Paused { ready, .. } if ready.contains_key(key)))
}

tokio::task_local! {
    /// Enclosing runner's `(hub, runner_id)` so a parking nested runner binds
    /// its handoff keys to its outer runner on the same [`DecisionHub`].
    static PARENT_HUB_RUNNER: (Arc<DecisionHub>, u64);
}

fn parent_hub_runner_id(hub: &Arc<DecisionHub>) -> Option<u64> {
    PARENT_HUB_RUNNER
        .try_with(|(parent_hub, runner_id)| Arc::ptr_eq(parent_hub, hub).then_some(*runner_id))
        .ok()
        .flatten()
}

/// Carry the enclosing fan-out runner identity into `future` across a
/// `tokio::spawn` boundary so nested runners still hand off parked keys to
/// their outer runner on the same [`DecisionHub`].
pub fn carry_parent_hub_runner<F: Future>(future: F) -> impl Future<Output = F::Output> {
    let parent = PARENT_HUB_RUNNER.try_with(Clone::clone).ok();
    async move {
        match parent {
            Some(parent) => PARENT_HUB_RUNNER.scope(parent, future).await,
            None => future.await,
        }
    }
}

fn sync_live_keys(state: &Loop, decision_handle: Option<&RunnerDecisionHandle>) {
    if let Some(handle) = decision_handle {
        handle.set_live_keys(
            open_card_list(state)
                .into_iter()
                .map(|card| card.interrupt_key),
        );
    }
}

fn open_card_list(state: &Loop) -> Vec<CardIdentity> {
    state
        .slots
        .iter()
        .flat_map(|slot| match slot {
            Slot::Paused { cards, .. } => cards.clone(),
            _ => Vec::new(),
        })
        .collect()
}

fn has_queued(state: &Loop) -> bool {
    state.admission_open
        && state
            .slots
            .iter()
            .any(|slot| matches!(slot, Slot::Queued(_)))
}

async fn sleep_until_opt(at: Option<Instant>) {
    match at {
        Some(at) => tokio::time::sleep_until(at).await,
        None => std::future::pending().await,
    }
}

#[cfg(test)]
#[path = "runner_tests.rs"]
mod tests;
