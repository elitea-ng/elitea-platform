//! Run-wide shared budget for nested and sibling fan-out activations.
//!
//! One [`RunFanoutBudget`] is shared (via `Arc`) across every
//! `ApplicationCheckpointers` family, `ToolPipelineThreads` registry,
//! `ParallelCompilerBinding`, and `FanoutRunner` in a single run:
//!
//! - **Monotonic thread ledger:** deduplicated `BTreeSet<String>` capped at
//!   [`MAX_CHILD_THREADS`] (`129`). Reservations are all-or-nothing and
//!   idempotent on re-admission/replay.
//! - **Global depth tracking:** tracks `fanout_depth` and `composition_depth`
//!   against [`MAX_AGENT_PATH_TIERS`] (`6`), with an RAII [`DepthGuard`] for
//!   live active fan-outs.
//! - **Run-wide open-interrupt cap:** RAII [`OpenInterruptGuard`]s capped at
//!   [`MAX_OPEN_INTERRUPTS`] (`16`) across all active runners in the run.
//! - **Conservative Code fan-out demand:** tracks concurrent active Code
//!   fan-outs via RAII [`CodeFanoutDemandGuard`]s so sibling/outer activations
//!   account for live demand against `execution_deadline` without holding
//!   worker/code permits or blocking non-Code fan-outs.
//!
//! The internal `std::sync::Mutex` is never held across `.await`.

use std::collections::{BTreeMap, BTreeSet};
use std::sync::{Arc, Mutex, PoisonError};
use std::time::Duration;

use tokio::time::Instant;

use super::admission::{FanoutDeadlineInsufficient, admit_fanout_window};
use crate::graph::fanout_budget::{MAX_AGENT_PATH_TIERS, MAX_CHILD_THREADS, MAX_OPEN_INTERRUPTS};

/// Maximum UTF-8 byte length of a single thread ID accepted by
/// [`RunFanoutBudget::reserve_threads`] (matches `agentstate` migration 0017).
pub const MAX_THREAD_ID_BYTES: usize = 1024;

/// Typed limit refusals produced by [`RunFanoutBudget`].
#[derive(Clone, Copy, Debug, Eq, PartialEq, thiserror::Error)]
pub enum RunBudgetError {
    #[error("graph.fanout.child_thread_limit")]
    ChildThreadLimit,
    #[error("graph.fanout.invalid_thread_id")]
    InvalidThreadId,
    #[error("graph.fanout.depth_limit")]
    DepthLimit,
    #[error("graph.fanout.too_many_open_interrupts")]
    TooManyOpenInterrupts,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
struct ActiveCodeDemand {
    items: u32,
    item_time: Duration,
    lanes: u32,
}

#[derive(Default)]
struct BudgetState {
    threads: BTreeSet<String>,
    open_interrupts: usize,
    active_fanouts: usize,
    max_fanout_depth: usize,
    max_composition_depth: usize,
    next_code_demand_id: u64,
    active_code_fanouts: BTreeMap<u64, ActiveCodeDemand>,
}

/// Shared budget state for one run (always passed as `Arc<RunFanoutBudget>`).
#[derive(Default)]
pub struct RunFanoutBudget {
    state: Mutex<BudgetState>,
}

impl RunFanoutBudget {
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, BudgetState> {
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// Reserve one thread ID in the monotonic run-wide ledger. Idempotent when
    /// `thread_id` is already reserved.
    ///
    /// # Errors
    ///
    /// [`RunBudgetError::ChildThreadLimit`] when admitting this new thread
    /// would exceed [`MAX_CHILD_THREADS`].
    pub fn reserve_thread(&self, thread_id: &str) -> Result<(), RunBudgetError> {
        self.reserve_threads(std::iter::once(thread_id)).map(|_| ())
    }

    /// Atomically reserve all distinct `thread_ids` in the monotonic run-wide
    /// ledger. Already-reserved IDs are idempotent and count as zero new
    /// threads. Rejects empty IDs or IDs longer than [`MAX_THREAD_ID_BYTES`].
    /// On error, nothing from the batch is inserted.
    ///
    /// Returns the number of newly inserted thread IDs.
    ///
    /// # Errors
    ///
    /// [`RunBudgetError::InvalidThreadId`] for an empty or oversized ID, or
    /// [`RunBudgetError::ChildThreadLimit`] when the batch would push the
    /// ledger past [`MAX_CHILD_THREADS`].
    pub fn reserve_threads<'a>(
        &self,
        thread_ids: impl IntoIterator<Item = &'a str>,
    ) -> Result<usize, RunBudgetError> {
        let mut state = self.lock();
        let mut pending = BTreeSet::new();
        for thread_id in thread_ids {
            if thread_id.is_empty() || thread_id.len() > MAX_THREAD_ID_BYTES {
                return Err(RunBudgetError::InvalidThreadId);
            }
            if !state.threads.contains(thread_id) {
                pending.insert(thread_id);
            }
        }
        if pending.is_empty() {
            return Ok(0);
        }
        if state.threads.len().saturating_add(pending.len()) > MAX_CHILD_THREADS {
            return Err(RunBudgetError::ChildThreadLimit);
        }
        let added = pending.len();
        for thread_id in pending {
            state.threads.insert(thread_id.to_owned());
        }
        Ok(added)
    }

    /// Distinct thread IDs reserved in the run ledger so far.
    #[must_use]
    pub fn thread_count(&self) -> usize {
        self.lock().threads.len()
    }

    /// Whether `thread_id` is already present in the run ledger.
    #[must_use]
    pub fn contains_thread(&self, thread_id: &str) -> bool {
        self.lock().threads.contains(thread_id)
    }

    /// Validate `(fanout_depth, composition_depth)` against
    /// [`MAX_AGENT_PATH_TIERS`] and update high-water observations.
    ///
    /// # Errors
    ///
    /// [`RunBudgetError::DepthLimit`] when combined depth exceeds
    /// [`MAX_AGENT_PATH_TIERS`].
    pub fn check_depth(
        &self,
        fanout_depth: usize,
        composition_depth: usize,
    ) -> Result<(), RunBudgetError> {
        let mut state = self.lock();
        validate_and_record_depth(&mut state, fanout_depth, composition_depth)
    }

    /// Validate depth and track an active fan-out activation until the
    /// returned [`DepthGuard`] is dropped.
    ///
    /// # Errors
    ///
    /// [`RunBudgetError::DepthLimit`] when combined depth exceeds
    /// [`MAX_AGENT_PATH_TIERS`].
    pub fn enter_fanout(
        self: &Arc<Self>,
        fanout_depth: usize,
        composition_depth: usize,
    ) -> Result<DepthGuard, RunBudgetError> {
        {
            let mut state = self.lock();
            validate_and_record_depth(&mut state, fanout_depth, composition_depth)?;
            state.active_fanouts = state.active_fanouts.saturating_add(1);
        }
        Ok(DepthGuard {
            budget: Arc::clone(self),
            released: false,
        })
    }

    /// Active fan-out activations currently holding a [`DepthGuard`].
    #[must_use]
    pub fn active_fanouts(&self) -> usize {
        self.lock().active_fanouts
    }

    /// Highest `fanout_depth` accepted by this run budget.
    #[must_use]
    pub fn max_fanout_depth(&self) -> usize {
        self.lock().max_fanout_depth
    }

    /// Highest `composition_depth` accepted by this run budget.
    #[must_use]
    pub fn max_composition_depth(&self) -> usize {
        self.lock().max_composition_depth
    }

    /// Reserve `count` open interrupt cards against the run-wide
    /// [`MAX_OPEN_INTERRUPTS`] cap. Dropping the guard releases them.
    ///
    /// # Errors
    ///
    /// [`RunBudgetError::TooManyOpenInterrupts`] when `count` would exceed
    /// [`MAX_OPEN_INTERRUPTS`].
    pub fn reserve_open_interrupts(
        self: &Arc<Self>,
        count: usize,
    ) -> Result<OpenInterruptGuard, RunBudgetError> {
        {
            let mut state = self.lock();
            if state.open_interrupts.saturating_add(count) > MAX_OPEN_INTERRUPTS {
                return Err(RunBudgetError::TooManyOpenInterrupts);
            }
            state.open_interrupts = state.open_interrupts.saturating_add(count);
        }
        Ok(OpenInterruptGuard {
            budget: Arc::clone(self),
            reserved: count,
        })
    }

    /// Currently reserved open interrupt cards across all runners in the run.
    #[must_use]
    pub fn open_interrupts(&self) -> usize {
        self.lock().open_interrupts
    }

    /// Atomically check that adding a Code fan-out of `(items, item_time)` on
    /// top of all currently active sibling/outer Code fan-outs fits before
    /// `execution_deadline`, and register its demand until the returned guard
    /// drops.
    ///
    /// Uses the minimum effective lane count (`concurrency.min(slots).max(1)`)
    /// across active demands and the newcomer so a narrow active sibling is
    /// never underestimated by a wider newcomer.
    ///
    /// Note: restored occurrences skip `admit` on replay and therefore do not
    /// hold a [`CodeFanoutDemandGuard`]; only fresh admissions reserve demand.
    ///
    /// Returns `Ok(None)` when `items == 0` (non-Code fan-outs reserve nothing
    /// and are never blocked). Holds no semaphore permits.
    ///
    /// # Errors
    ///
    /// [`FanoutDeadlineInsufficient`] when combined active demand does not fit
    /// before `execution_deadline`; nothing is registered on refusal.
    pub fn try_reserve_code_fanout(
        self: &Arc<Self>,
        items: u32,
        concurrency: u32,
        slots: u32,
        item_time: Duration,
        execution_deadline: Instant,
        now: Instant,
    ) -> Result<Option<CodeFanoutDemandGuard>, FanoutDeadlineInsufficient> {
        if items == 0 {
            return Ok(None);
        }
        let lanes = concurrency.min(slots).max(1);
        let id = {
            let mut state = self.lock();
            let (existing_items, existing_max_time) = combined_code_demand(&state);
            let total_items = existing_items.saturating_add(items);
            let max_item_time = existing_max_time.max(item_time);
            let effective_lanes = state
                .active_code_fanouts
                .values()
                .fold(lanes, |acc, entry| acc.min(entry.lanes));
            admit_fanout_window(
                total_items,
                effective_lanes,
                effective_lanes,
                max_item_time,
                execution_deadline,
                now,
            )?;
            insert_code_demand(&mut state, items, item_time, lanes)
        };
        Ok(Some(CodeFanoutDemandGuard {
            budget: Arc::clone(self),
            id,
        }))
    }

    /// Total `(items, max_item_time)` across all active Code fan-out guards.
    #[must_use]
    pub fn active_code_demand(&self) -> (u32, Duration) {
        let state = self.lock();
        combined_code_demand(&state)
    }

    /// Number of active Code fan-out demand guards.
    #[must_use]
    pub fn active_code_fanouts(&self) -> usize {
        self.lock().active_code_fanouts.len()
    }
}

fn validate_and_record_depth(
    state: &mut BudgetState,
    fanout_depth: usize,
    composition_depth: usize,
) -> Result<(), RunBudgetError> {
    if fanout_depth > MAX_AGENT_PATH_TIERS
        || composition_depth > MAX_AGENT_PATH_TIERS
        || fanout_depth.saturating_add(composition_depth) > MAX_AGENT_PATH_TIERS
    {
        return Err(RunBudgetError::DepthLimit);
    }
    state.max_fanout_depth = state.max_fanout_depth.max(fanout_depth);
    state.max_composition_depth = state.max_composition_depth.max(composition_depth);
    Ok(())
}

fn combined_code_demand(state: &BudgetState) -> (u32, Duration) {
    state
        .active_code_fanouts
        .values()
        .fold((0_u32, Duration::ZERO), |(items, max_time), entry| {
            (
                items.saturating_add(entry.items),
                max_time.max(entry.item_time),
            )
        })
}

fn insert_code_demand(state: &mut BudgetState, items: u32, item_time: Duration, lanes: u32) -> u64 {
    let id = state.next_code_demand_id;
    state.next_code_demand_id = state.next_code_demand_id.saturating_add(1);
    state.active_code_fanouts.insert(
        id,
        ActiveCodeDemand {
            items,
            item_time,
            lanes,
        },
    );
    id
}

/// RAII token tracking one active fan-out activation in [`RunFanoutBudget`].
pub struct DepthGuard {
    budget: Arc<RunFanoutBudget>,
    released: bool,
}

impl Drop for DepthGuard {
    fn drop(&mut self) {
        if !self.released {
            self.released = true;
            let mut state = self.budget.lock();
            state.active_fanouts = state.active_fanouts.saturating_sub(1);
        }
    }
}

/// RAII reservation of open interrupt cards against [`RunFanoutBudget`].
pub struct OpenInterruptGuard {
    budget: Arc<RunFanoutBudget>,
    reserved: usize,
}

impl OpenInterruptGuard {
    /// Adjust this guard's reservation atomically to `desired`. On overflow,
    /// the prior reservation stays unchanged.
    ///
    /// # Errors
    ///
    /// [`RunBudgetError::TooManyOpenInterrupts`] when changing to `desired`
    /// would push total run-wide open interrupts past [`MAX_OPEN_INTERRUPTS`].
    pub fn update(&mut self, desired: usize) -> Result<(), RunBudgetError> {
        let mut state = self.budget.lock();
        let others = state.open_interrupts.saturating_sub(self.reserved);
        if others.saturating_add(desired) > MAX_OPEN_INTERRUPTS {
            return Err(RunBudgetError::TooManyOpenInterrupts);
        }
        state.open_interrupts = others.saturating_add(desired);
        self.reserved = desired;
        Ok(())
    }

    /// Cards currently held by this guard.
    #[must_use]
    pub const fn reserved(&self) -> usize {
        self.reserved
    }
}

impl Drop for OpenInterruptGuard {
    fn drop(&mut self) {
        if self.reserved > 0 {
            let mut state = self.budget.lock();
            state.open_interrupts = state.open_interrupts.saturating_sub(self.reserved);
            self.reserved = 0;
        }
    }
}

/// RAII reservation of active Code fan-out demand in [`RunFanoutBudget`].
pub struct CodeFanoutDemandGuard {
    budget: Arc<RunFanoutBudget>,
    id: u64,
}

impl std::fmt::Debug for CodeFanoutDemandGuard {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        formatter
            .debug_struct("CodeFanoutDemandGuard")
            .field("id", &self.id)
            .finish_non_exhaustive()
    }
}

impl Drop for CodeFanoutDemandGuard {
    fn drop(&mut self) {
        let mut state = self.budget.lock();
        state.active_code_fanouts.remove(&self.id);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::graph::fanout::admission::{CODE_OBSERVATION_MARGIN, required_window};

    #[test]
    fn thread_ledger_admits_129_is_idempotent_and_refuses_130_atomically() {
        let budget = Arc::new(RunFanoutBudget::new());
        let first_batch: Vec<String> = (0..128).map(|index| format!("t-{index}")).collect();
        let added = budget
            .reserve_threads(first_batch.iter().map(String::as_str))
            .expect("128 distinct threads fit");
        assert_eq!(added, 128);
        assert_eq!(budget.thread_count(), 128);

        // Re-admitting already reserved IDs is idempotent.
        let readded = budget
            .reserve_threads(first_batch.iter().map(String::as_str))
            .expect("idempotent replay");
        assert_eq!(readded, 0);
        assert_eq!(budget.thread_count(), 128);

        // Attempting to add 2 new threads at 128 refuses atomically (inserts 0).
        let err = budget
            .reserve_threads(["t-128", "t-129"])
            .expect_err("130 total must be refused");
        assert_eq!(err, RunBudgetError::ChildThreadLimit);
        assert_eq!(budget.thread_count(), 128);
        assert!(!budget.contains_thread("t-128"));
        assert!(!budget.contains_thread("t-129"));

        // Exactly 129 passes.
        budget.reserve_thread("t-128").expect("129th fits");
        assert_eq!(budget.thread_count(), MAX_CHILD_THREADS);
        assert!(budget.contains_thread("t-128"));

        // Re-admission at 129 still passes; 130 fails typed.
        budget.reserve_thread("t-128").expect("idempotent at 129");
        assert_eq!(
            budget.reserve_thread("t-129").expect_err("130th fails"),
            RunBudgetError::ChildThreadLimit
        );

        // Empty and > 1024-byte thread IDs fail atomically.
        let fresh = RunFanoutBudget::new();
        assert_eq!(
            fresh.reserve_thread("").expect_err("empty thread id"),
            RunBudgetError::InvalidThreadId
        );
        let at_limit = "x".repeat(MAX_THREAD_ID_BYTES);
        fresh.reserve_thread(&at_limit).expect("1024 bytes fits");
        let over_limit = "x".repeat(MAX_THREAD_ID_BYTES + 1);
        assert_eq!(
            fresh
                .reserve_threads(["ok-thread", over_limit.as_str()])
                .expect_err("1025 bytes fails atomically"),
            RunBudgetError::InvalidThreadId
        );
        assert!(!fresh.contains_thread("ok-thread"));
        assert_eq!(fresh.thread_count(), 1);
    }

    #[test]
    fn depth_tracking_admits_6_and_refuses_7_and_releases_active_guard() {
        let budget = Arc::new(RunFanoutBudget::new());
        let guard = budget.enter_fanout(1, 5).expect("depth 6 fits");
        assert_eq!(budget.active_fanouts(), 1);
        assert_eq!(budget.max_fanout_depth(), 1);
        assert_eq!(budget.max_composition_depth(), 5);

        let err = budget
            .enter_fanout(1, 6)
            .err()
            .expect("depth 7 must be refused");
        assert_eq!(err, RunBudgetError::DepthLimit);
        assert_eq!(budget.active_fanouts(), 1);
        assert_eq!(
            budget
                .check_depth(MAX_AGENT_PATH_TIERS + 1, 0)
                .expect_err("fanout depth > 6 refused"),
            RunBudgetError::DepthLimit
        );

        drop(guard);
        assert_eq!(budget.active_fanouts(), 0);
    }

    #[test]
    fn open_interrupts_admit_16_refuse_17_and_release_on_drop() {
        let budget = Arc::new(RunFanoutBudget::new());
        let mut first = budget.reserve_open_interrupts(10).expect("10 within 16");
        let mut second = budget.reserve_open_interrupts(6).expect("10 + 6 == 16");
        assert_eq!(budget.open_interrupts(), MAX_OPEN_INTERRUPTS);

        // 17th fails atomically without mutating `second` or total.
        assert_eq!(
            second.update(7).expect_err("17th fails"),
            RunBudgetError::TooManyOpenInterrupts
        );
        assert_eq!(second.reserved(), 6);
        assert_eq!(budget.open_interrupts(), MAX_OPEN_INTERRUPTS);
        assert_eq!(
            budget
                .reserve_open_interrupts(1)
                .err()
                .expect("17th fresh fails"),
            RunBudgetError::TooManyOpenInterrupts
        );

        first.update(4).expect("shrink releases 6");
        assert_eq!(budget.open_interrupts(), 10);
        second.update(12).expect("4 + 12 == 16");
        assert_eq!(budget.open_interrupts(), MAX_OPEN_INTERRUPTS);

        drop(first);
        assert_eq!(budget.open_interrupts(), 12);
        drop(second);
        assert_eq!(budget.open_interrupts(), 0);
    }

    #[tokio::test(start_paused = true)]
    async fn code_fanout_demand_accounts_for_sibling_and_releases_on_drop() {
        let budget = Arc::new(RunFanoutBudget::new());
        let now = Instant::now();
        let item_time = Duration::from_secs(30);
        // 4 items on 2 slots = 2 waves (60 s + margin).
        let two_waves = required_window(4, 2, 2, item_time);
        // 2 items + 2 items = 4 items on 2 slots -> fits in two_waves; 2 + 3 = 5 -> 3 waves.
        let non_code = budget
            .try_reserve_code_fanout(0, 2, 2, item_time, now, now)
            .expect("zero-item non-Code fan-out is never blocked");
        assert!(non_code.is_none());

        let outer = budget
            .try_reserve_code_fanout(2, 2, 2, item_time, now + two_waves, now)
            .expect("first 2 items fit")
            .expect("non-zero guard");
        assert_eq!(budget.active_code_fanouts(), 1);
        assert_eq!(budget.active_code_demand(), (2, item_time));

        // Sibling with 3 items sees 2 + 3 = 5 items -> needs 3 waves (90 s + margin).
        let refused = budget
            .try_reserve_code_fanout(3, 2, 2, item_time, now + two_waves, now)
            .expect_err("combined 5 items exceed 2-wave deadline");
        assert_eq!(
            refused.required,
            Duration::from_secs(90) + CODE_OBSERVATION_MARGIN
        );
        assert_eq!(refused.remaining, two_waves);
        assert_eq!(budget.active_code_fanouts(), 1, "refusal registers nothing");

        // Exact fit (2 + 2 = 4 items) succeeds.
        let sibling = budget
            .try_reserve_code_fanout(2, 2, 2, item_time, now + two_waves, now)
            .expect("combined 4 items fit exactly")
            .expect("non-zero guard");
        assert_eq!(budget.active_code_demand(), (4, item_time));

        drop(outer);
        assert_eq!(budget.active_code_demand(), (2, item_time));
        drop(sibling);
        assert_eq!(budget.active_code_demand(), (0, Duration::ZERO));
        assert_eq!(budget.active_code_fanouts(), 0);
    }

    #[tokio::test(start_paused = true)]
    async fn heterogeneous_lanes_use_minimum_effective_lanes_conservatively() {
        let budget = Arc::new(RunFanoutBudget::new());
        let now = Instant::now();
        let item_time = Duration::from_secs(30);
        // Active narrow sibling: 2 items, concurrency=1, slots=1 -> lanes=1.
        let narrow = budget
            .try_reserve_code_fanout(2, 1, 1, item_time, now + Duration::from_secs(300), now)
            .expect("narrow fits")
            .expect("guard");
        // Wider newcomer: 2 items, concurrency=8, slots=8. Combined 4 items
        // evaluated at min(1, 8) = 1 lane -> 4 waves (120 s + margin).
        let four_waves = Duration::from_secs(120) + CODE_OBSERVATION_MARGIN;
        let refused = budget
            .try_reserve_code_fanout(
                2,
                8,
                8,
                item_time,
                now + four_waves - Duration::from_millis(1),
                now,
            )
            .expect_err("wider newcomer must respect narrow sibling lane bound");
        assert_eq!(refused.required, four_waves);
        let wide = budget
            .try_reserve_code_fanout(2, 8, 8, item_time, now + four_waves, now)
            .expect("exact 4-wave window passes")
            .expect("guard");
        drop(wide);
        drop(narrow);
        assert_eq!(budget.active_code_fanouts(), 0);
    }
}
