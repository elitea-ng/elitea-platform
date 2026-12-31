//! Run-wide shared budget for nested and sibling fan-out activations.
//!
//! One [`RunFanoutBudget`] is shared (via `Arc`) across every
//! `ApplicationCheckpointers` family, `ToolPipelineThreads` registry,
//! `ParallelCompilerBinding`, and `FanoutRunner` in a single run:
//!
//! - **Live concurrent thread ledger:** refcounted `BTreeMap<String, usize>`
//!   capped at [`MAX_CHILD_THREADS`] (`129`) across concurrently active
//!   families via RAII [`ThreadReservationGuard`] leases. Reservations are
//!   all-or-nothing and idempotent on overlapping re-admission/replay; settled
//!   fan-outs release their leases while parked fan-outs pin their threads
//!   via [`RunFanoutBudget::retain_parked_threads`] or
//!   [`RunFanoutBudget::retain_parked_occurrence`] until the occurrence settles
//!   or joins.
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
/// [`RunFanoutBudget::reserve_threads_guarded`] (matches `agentstate` migration 0017).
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

/// Key identifying one parked fan-out occurrence within a run.
#[derive(Clone, Debug, Eq, Ord, PartialEq, PartialOrd)]
pub struct ParkedOccurrenceKey {
    pub owner_thread: String,
    pub node_id: String,
    pub step: u64,
}

#[derive(Default)]
struct ParkedOccurrence {
    child_roots: BTreeSet<String>,
    live_threads: BTreeSet<String>,
}

#[derive(Default)]
struct BudgetState {
    live_threads: BTreeMap<String, usize>,
    parked_threads: BTreeSet<String>,
    parked_occurrences: BTreeMap<ParkedOccurrenceKey, ParkedOccurrence>,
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

    /// Atomically reserve one live thread ID until the returned
    /// [`ThreadReservationGuard`] is dropped. Idempotent when `thread_id` is
    /// already live (refcounted).
    ///
    /// # Errors
    ///
    /// [`RunBudgetError::InvalidThreadId`] for an empty or oversized ID, or
    /// [`RunBudgetError::ChildThreadLimit`] when admitting this new thread
    /// would exceed [`MAX_CHILD_THREADS`].
    pub fn reserve_thread_guarded(
        self: &Arc<Self>,
        thread_id: &str,
    ) -> Result<ThreadReservationGuard, RunBudgetError> {
        self.reserve_threads_guarded(std::iter::once(thread_id))
    }

    /// Atomically reserve all distinct `thread_ids` as live threads until the
    /// returned [`ThreadReservationGuard`] is dropped. Already-live IDs are
    /// idempotent (refcounted) and count as zero new threads. Rejects empty
    /// IDs or IDs longer than [`MAX_THREAD_ID_BYTES`]. On error, nothing is
    /// inserted.
    ///
    /// # Errors
    ///
    /// [`RunBudgetError::InvalidThreadId`] for an empty or oversized ID, or
    /// [`RunBudgetError::ChildThreadLimit`] when the batch would push the
    /// live count past [`MAX_CHILD_THREADS`].
    pub fn reserve_threads_guarded<'a>(
        self: &Arc<Self>,
        thread_ids: impl IntoIterator<Item = &'a str>,
    ) -> Result<ThreadReservationGuard, RunBudgetError> {
        let group: Vec<&'a str> = thread_ids.into_iter().collect();
        let mut guards = self.reserve_thread_groups(&[group])?;
        Ok(guards.pop().unwrap_or_else(|| ThreadReservationGuard {
            budget: Arc::clone(self),
            threads: Vec::new(),
        }))
    }

    /// Atomically validate and reserve multiple thread groups in one lock
    /// acquisition, returning one RAII [`ThreadReservationGuard`] per group.
    /// Overlapping IDs across or within groups count once toward
    /// [`MAX_CHILD_THREADS`] and are refcounted per deduplicated group. On any
    /// error, no lease is inserted.
    ///
    /// # Errors
    ///
    /// [`RunBudgetError::InvalidThreadId`] for an empty or oversized ID, or
    /// [`RunBudgetError::ChildThreadLimit`] when the combined new distinct IDs
    /// would push live threads past [`MAX_CHILD_THREADS`].
    pub fn reserve_thread_groups<'a>(
        self: &Arc<Self>,
        groups: &[Vec<&'a str>],
    ) -> Result<Vec<ThreadReservationGuard>, RunBudgetError> {
        let mut state = self.lock();
        let mut normalized: Vec<Vec<String>> = Vec::with_capacity(groups.len());
        let mut new_distinct: BTreeSet<&'a str> = BTreeSet::new();
        for group in groups {
            let mut dedup: BTreeSet<&'a str> = BTreeSet::new();
            for &thread_id in group {
                if !is_valid_thread_id(thread_id) {
                    return Err(RunBudgetError::InvalidThreadId);
                }
                if dedup.insert(thread_id) && !state.live_threads.contains_key(thread_id) {
                    new_distinct.insert(thread_id);
                }
            }
            normalized.push(dedup.into_iter().map(str::to_owned).collect());
        }
        if state.live_threads.len().saturating_add(new_distinct.len()) > MAX_CHILD_THREADS {
            return Err(RunBudgetError::ChildThreadLimit);
        }
        let mut guards = Vec::with_capacity(normalized.len());
        for threads in normalized {
            for thread in &threads {
                *state.live_threads.entry(thread.clone()).or_insert(0) += 1;
            }
            guards.push(ThreadReservationGuard {
                budget: Arc::clone(self),
                threads,
            });
        }
        Ok(guards)
    }

    /// Atomically pin a parked fan-out's thread IDs as live so sibling
    /// fan-outs continue to count them against [`MAX_CHILD_THREADS`]. Each
    /// valid ID is pinned at most once. On any invalid ID or cap overflow,
    /// nothing is mutated.
    ///
    /// Returns the number of newly pinned thread IDs.
    ///
    /// # Errors
    ///
    /// [`RunBudgetError::InvalidThreadId`] for an empty, oversized, or
    /// control-character ID, or [`RunBudgetError::ChildThreadLimit`] when
    /// pinning new threads would push live threads past [`MAX_CHILD_THREADS`].
    pub fn retain_parked_threads<'a>(
        &self,
        thread_ids: impl IntoIterator<Item = &'a str>,
    ) -> Result<usize, RunBudgetError> {
        let mut state = self.lock();
        let mut to_pin: BTreeSet<String> = BTreeSet::new();
        let mut new_distinct = 0_usize;
        for thread_id in thread_ids {
            if !is_valid_thread_id(thread_id) {
                return Err(RunBudgetError::InvalidThreadId);
            }
            if state.parked_threads.contains(thread_id) || !to_pin.insert(thread_id.to_owned()) {
                continue;
            }
            if !state.live_threads.contains_key(thread_id) {
                new_distinct = new_distinct.saturating_add(1);
            }
        }
        if state.live_threads.len().saturating_add(new_distinct) > MAX_CHILD_THREADS {
            return Err(RunBudgetError::ChildThreadLimit);
        }
        let pinned = to_pin.len();
        for thread_id in to_pin {
            state.parked_threads.insert(thread_id.clone());
            *state.live_threads.entry(thread_id).or_insert(0) += 1;
        }
        Ok(pinned)
    }

    /// Release previously pinned parked thread IDs (idempotent on absent or
    /// duplicate IDs). Never decrements live [`ThreadReservationGuard`] counts.
    /// Returns the number of pins removed.
    pub fn unretain_parked_threads<'a>(
        &self,
        thread_ids: impl IntoIterator<Item = &'a str>,
    ) -> usize {
        let mut state = self.lock();
        let mut released = 0_usize;
        for thread_id in thread_ids {
            if state.parked_threads.remove(thread_id) {
                decrement_live_thread(&mut state.live_threads, thread_id);
                released = released.saturating_add(1);
            }
        }
        released
    }

    /// Atomically pin a parked fan-out occurrence's child roots and live
    /// threads under `key`. Re-parking the same `key` merges any newly added
    /// threads without double-counting already-pinned ones. On any error,
    /// nothing is mutated.
    ///
    /// # Errors
    ///
    /// [`RunBudgetError::InvalidThreadId`] for an invalid owner, node ID, root,
    /// or thread ID, or [`RunBudgetError::ChildThreadLimit`] when the
    /// occurrence table or live thread ledger would exceed
    /// [`MAX_CHILD_THREADS`].
    pub fn retain_parked_occurrence(
        &self,
        key: ParkedOccurrenceKey,
        child_roots: impl IntoIterator<Item = String>,
        live_threads: impl IntoIterator<Item = String>,
    ) -> Result<usize, RunBudgetError> {
        if !is_valid_thread_id(&key.owner_thread)
            || key.node_id.is_empty()
            || key.node_id.len() > MAX_THREAD_ID_BYTES
            || key.node_id.chars().any(char::is_control)
        {
            return Err(RunBudgetError::InvalidThreadId);
        }
        let mut roots_dedup = BTreeSet::new();
        for root in child_roots {
            if !is_valid_thread_id(&root) {
                return Err(RunBudgetError::InvalidThreadId);
            }
            roots_dedup.insert(root);
        }
        let mut live_dedup = BTreeSet::new();
        for thread_id in live_threads {
            if !is_valid_thread_id(&thread_id) {
                return Err(RunBudgetError::InvalidThreadId);
            }
            live_dedup.insert(thread_id);
        }
        let mut state = self.lock();
        let is_new_key = !state.parked_occurrences.contains_key(&key);
        if is_new_key && state.parked_occurrences.len() >= MAX_CHILD_THREADS {
            return Err(RunBudgetError::ChildThreadLimit);
        }
        let existing_live = state.parked_occurrences.get(&key);
        let mut to_add = Vec::new();
        let mut new_distinct = 0_usize;
        for thread_id in live_dedup {
            if existing_live.is_some_and(|entry| entry.live_threads.contains(&thread_id)) {
                continue;
            }
            if !state.live_threads.contains_key(&thread_id) {
                new_distinct = new_distinct.saturating_add(1);
            }
            to_add.push(thread_id);
        }
        if state.live_threads.len().saturating_add(new_distinct) > MAX_CHILD_THREADS {
            return Err(RunBudgetError::ChildThreadLimit);
        }
        let added_count = to_add.len();
        {
            let entry = state.parked_occurrences.entry(key).or_default();
            entry.child_roots.extend(roots_dedup);
            for thread_id in &to_add {
                entry.live_threads.insert(thread_id.clone());
            }
        }
        for thread_id in to_add {
            *state.live_threads.entry(thread_id).or_insert(0) += 1;
        }
        Ok(added_count)
    }

    /// Release the pinned live threads held by parked occurrence `key`.
    /// Idempotent when `key` is absent. Returns the number of thread pins
    /// removed.
    pub fn unretain_parked_occurrence(&self, key: &ParkedOccurrenceKey) -> usize {
        let mut state = self.lock();
        release_parked_occurrence_locked(&mut state, key)
    }

    /// Find all parked occurrences transitively owned by any thread in
    /// `ancestor_roots` (matching exact equality or `"{root}/"` prefix so
    /// sibling IDs sharing a non-delimited prefix never collide).
    ///
    /// Does not mutate state; callers unretain matched keys via
    /// [`Self::unretain_parked_occurrences`] strictly after durable settlement
    /// commits.
    #[must_use]
    pub fn descendant_parked_occurrences(
        &self,
        ancestor_roots: &[String],
    ) -> (Vec<ParkedOccurrenceKey>, Vec<String>) {
        let state = self.lock();
        if ancestor_roots.is_empty() || state.parked_occurrences.is_empty() {
            return (Vec::new(), Vec::new());
        }
        let mut frontier: BTreeSet<String> = ancestor_roots.iter().cloned().collect();
        let mut matched_keys: BTreeSet<ParkedOccurrenceKey> = BTreeSet::new();
        let mut extra_roots: BTreeSet<String> = BTreeSet::new();
        loop {
            let mut progressed = false;
            for (key, entry) in &state.parked_occurrences {
                if matched_keys.contains(key) {
                    continue;
                }
                let owned = frontier
                    .iter()
                    .any(|root| is_thread_equal_or_descendant(&key.owner_thread, root));
                if owned {
                    matched_keys.insert(key.clone());
                    for root in &entry.child_roots {
                        extra_roots.insert(root.clone());
                        if frontier.insert(root.clone()) {
                            progressed = true;
                        }
                    }
                }
            }
            if !progressed {
                break;
            }
        }
        (
            matched_keys.into_iter().collect(),
            extra_roots.into_iter().collect(),
        )
    }

    /// Release pinned live threads held by all parked occurrences in `keys`.
    /// Idempotent on absent or duplicate keys. Returns total thread pins
    /// removed.
    pub fn unretain_parked_occurrences(&self, keys: &[ParkedOccurrenceKey]) -> usize {
        let mut state = self.lock();
        let mut released = 0_usize;
        for key in keys {
            released = released.saturating_add(release_parked_occurrence_locked(&mut state, key));
        }
        released
    }

    /// Distinct thread IDs currently live (active or parked) in this run.
    #[must_use]
    pub fn thread_count(&self) -> usize {
        self.lock().live_threads.len()
    }

    /// Whether `thread_id` is currently live (active or parked) in this run.
    #[must_use]
    pub fn contains_thread(&self, thread_id: &str) -> bool {
        self.lock().live_threads.contains_key(thread_id)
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

fn is_valid_thread_id(thread_id: &str) -> bool {
    !thread_id.is_empty()
        && thread_id.len() <= MAX_THREAD_ID_BYTES
        && !thread_id.chars().any(char::is_control)
}

fn decrement_live_thread(live_threads: &mut BTreeMap<String, usize>, thread_id: &str) {
    if let Some(count) = live_threads.get_mut(thread_id) {
        if *count <= 1 {
            live_threads.remove(thread_id);
        } else {
            *count -= 1;
        }
    }
}

fn release_parked_occurrence_locked(state: &mut BudgetState, key: &ParkedOccurrenceKey) -> usize {
    let Some(entry) = state.parked_occurrences.remove(key) else {
        return 0;
    };
    let released = entry.live_threads.len();
    for thread_id in entry.live_threads {
        decrement_live_thread(&mut state.live_threads, &thread_id);
    }
    released
}

fn is_thread_equal_or_descendant(candidate: &str, ancestor: &str) -> bool {
    candidate == ancestor
        || candidate
            .strip_prefix(ancestor)
            .is_some_and(|rest| rest.starts_with('/'))
}

/// RAII lease keeping one or more thread IDs live in [`RunFanoutBudget`].
/// Dropping the guard decrements each thread's refcount and removes entries
/// whose count reaches zero.
#[must_use = "dropping a ThreadReservationGuard immediately releases its thread leases"]
pub struct ThreadReservationGuard {
    budget: Arc<RunFanoutBudget>,
    threads: Vec<String>,
}

impl std::fmt::Debug for ThreadReservationGuard {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        formatter
            .debug_struct("ThreadReservationGuard")
            .field("count", &self.threads.len())
            .finish_non_exhaustive()
    }
}

impl Drop for ThreadReservationGuard {
    fn drop(&mut self) {
        if self.threads.is_empty() {
            return;
        }
        let mut state = self.budget.lock();
        for thread in self.threads.drain(..) {
            decrement_live_thread(&mut state.live_threads, &thread);
        }
    }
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
        let first_guard = budget
            .reserve_threads_guarded(first_batch.iter().map(String::as_str))
            .expect("128 distinct threads fit");
        assert_eq!(budget.thread_count(), 128);

        // Re-admitting already live IDs is idempotent and refcounted.
        let replay_guard = budget
            .reserve_threads_guarded(first_batch.iter().map(String::as_str))
            .expect("idempotent live replay");
        assert_eq!(budget.thread_count(), 128);

        // Attempting to add 2 new threads at 128 refuses atomically (inserts 0).
        let err = budget
            .reserve_threads_guarded(["t-128", "t-129"])
            .expect_err("130 total must be refused");
        assert_eq!(err, RunBudgetError::ChildThreadLimit);
        assert_eq!(budget.thread_count(), 128);
        assert!(!budget.contains_thread("t-128"));
        assert!(!budget.contains_thread("t-129"));

        // Dropping one overlapping guard leaves the threads live under the other.
        drop(replay_guard);
        assert_eq!(budget.thread_count(), 128);
        assert!(budget.contains_thread("t-0"));

        // Exactly 129 passes.
        let last_guard = budget.reserve_thread_guarded("t-128").expect("129th fits");
        assert_eq!(budget.thread_count(), MAX_CHILD_THREADS);
        assert!(budget.contains_thread("t-128"));

        // Re-admission at 129 still passes; 130 fails typed.
        let last_replay = budget
            .reserve_thread_guarded("t-128")
            .expect("idempotent at 129");
        assert_eq!(
            budget
                .reserve_thread_guarded("t-129")
                .expect_err("130th fails"),
            RunBudgetError::ChildThreadLimit
        );

        drop(last_replay);
        assert!(budget.contains_thread("t-128"));
        drop(last_guard);
        assert_eq!(budget.thread_count(), 128);
        drop(first_guard);
        assert_eq!(budget.thread_count(), 0);

        // Empty and > 1024-byte thread IDs fail atomically.
        let fresh = Arc::new(RunFanoutBudget::new());
        assert_eq!(
            fresh
                .reserve_thread_guarded("")
                .expect_err("empty thread id"),
            RunBudgetError::InvalidThreadId
        );
        let at_limit = "x".repeat(MAX_THREAD_ID_BYTES);
        let at_limit_guard = fresh
            .reserve_thread_guarded(&at_limit)
            .expect("1024 bytes fits");
        let over_limit = "x".repeat(MAX_THREAD_ID_BYTES + 1);
        assert_eq!(
            fresh
                .reserve_threads_guarded(["ok-thread", over_limit.as_str()])
                .expect_err("1025 bytes fails atomically"),
            RunBudgetError::InvalidThreadId
        );
        assert!(!fresh.contains_thread("ok-thread"));
        assert_eq!(fresh.thread_count(), 1);
        drop(at_limit_guard);
        assert_eq!(fresh.thread_count(), 0);
    }

    #[test]
    fn sequential_batches_of_64_release_and_parked_threads_stay_pinned() {
        let budget = Arc::new(RunFanoutBudget::new());
        let root_guard = budget.reserve_thread_guarded("root").expect("root fits");

        // Three sequential batches of 64 (192 total child threads > 129).
        for batch in 0..3 {
            let ids: Vec<String> = (0..64).map(|i| format!("b{batch}-m{i}")).collect();
            let groups: Vec<Vec<&str>> = ids.iter().map(|id| vec![id.as_str()]).collect();
            let guards = budget
                .reserve_thread_groups(&groups)
                .expect("sequential batch of 64 fits");
            assert_eq!(budget.thread_count(), 65);
            drop(guards);
            assert_eq!(budget.thread_count(), 1);
        }

        // Parked fan-out threads remain counted after their guard drops.
        let parked_ids: Vec<String> = (0..64).map(|i| format!("parked-{i}")).collect();
        let parked_guard = budget
            .reserve_threads_guarded(parked_ids.iter().map(String::as_str))
            .expect("64 parked threads fit");
        assert_eq!(
            budget
                .retain_parked_threads(parked_ids.iter().map(String::as_str))
                .expect("64 parked threads fit"),
            64
        );
        // Pinning again is idempotent (does not double-count or panic).
        assert_eq!(
            budget
                .retain_parked_threads(parked_ids.iter().map(String::as_str))
                .expect("idempotent re-pin"),
            0
        );
        drop(parked_guard);
        assert_eq!(budget.thread_count(), 65);

        let sibling_64: Vec<String> = (0..64).map(|i| format!("sib-{i}")).collect();
        let sib_guard = budget
            .reserve_threads_guarded(sibling_64.iter().map(String::as_str))
            .expect("1 root + 64 parked + 64 sibling == 129 fits");
        assert_eq!(budget.thread_count(), MAX_CHILD_THREADS);
        assert_eq!(
            budget
                .reserve_thread_guarded("sib-64")
                .expect_err("130th live thread refused while sibling is parked"),
            RunBudgetError::ChildThreadLimit
        );
        drop(sib_guard);
        drop(root_guard);
        assert_eq!(budget.thread_count(), 64);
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

    #[test]
    fn retain_and_unretain_parked_threads_enforce_control_chars_and_atomic_cap() {
        let budget = Arc::new(RunFanoutBudget::new());
        assert_eq!(
            budget
                .reserve_thread_guarded("bad\nid")
                .expect_err("control char rejected"),
            RunBudgetError::InvalidThreadId
        );
        assert_eq!(
            budget
                .retain_parked_threads(["ok-thread", "bad\x00id"])
                .expect_err("control char fails atomically"),
            RunBudgetError::InvalidThreadId
        );
        assert_eq!(budget.thread_count(), 0);

        let full: Vec<String> = (0..MAX_CHILD_THREADS).map(|i| format!("t-{i}")).collect();
        let guard = budget
            .reserve_threads_guarded(full.iter().map(String::as_str))
            .expect("129 live threads fit");
        // Already-live thread pins cleanly at cap without increasing count.
        assert_eq!(
            budget
                .retain_parked_threads(["t-0"])
                .expect("already-live thread pins at cap"),
            1
        );
        assert_eq!(budget.thread_count(), MAX_CHILD_THREADS);
        // Unreserved new thread fails atomically at cap (never silently skips).
        assert_eq!(
            budget
                .retain_parked_threads(["t-1", "t-overflow"])
                .expect_err("130th thread refused atomically"),
            RunBudgetError::ChildThreadLimit
        );
        assert_eq!(budget.thread_count(), MAX_CHILD_THREADS);
        assert!(!budget.contains_thread("t-overflow"));
        assert_eq!(
            budget.unretain_parked_threads(["t-1"]),
            0,
            "failed retain must not insert t-1"
        );

        // Unretain decrements only parked pin; live guard keeps t-0 alive.
        assert_eq!(budget.unretain_parked_threads(["t-0", "t-0"]), 1);
        assert_eq!(budget.thread_count(), MAX_CHILD_THREADS);
        assert!(budget.contains_thread("t-0"));
        assert_eq!(budget.unretain_parked_threads(["t-0"]), 0);

        // Re-pin t-0 and drop guard: t-0 stays pinned until unretained.
        assert_eq!(budget.retain_parked_threads(["t-0"]).expect("re-pin"), 1);
        drop(guard);
        assert_eq!(budget.thread_count(), 1);
        assert!(budget.contains_thread("t-0"));
        assert_eq!(budget.unretain_parked_threads(["t-0"]), 1);
        assert_eq!(budget.thread_count(), 0);
    }

    #[test]
    fn parked_occurrence_lifecycle_and_prefix_safe_transitive_discovery() {
        let budget = Arc::new(RunFanoutBudget::new());
        let f1_key = ParkedOccurrenceKey {
            owner_thread: "root".to_owned(),
            node_id: "f1".to_owned(),
            step: 1,
        };
        let f2_key = ParkedOccurrenceKey {
            owner_thread: "p1:abc/agent".to_owned(),
            node_id: "f2".to_owned(),
            step: 2,
        };
        let f3_key = ParkedOccurrenceKey {
            owner_thread: "m1:def/agent".to_owned(),
            node_id: "f3".to_owned(),
            step: 3,
        };
        let sibling_key = ParkedOccurrenceKey {
            owner_thread: "p1:abcdef/agent".to_owned(),
            node_id: "sib".to_owned(),
            step: 2,
        };

        let guard = budget
            .reserve_threads_guarded(["p1:abc", "m1:def", "m1:ghi", "p1:abcdef", "m1:sib"])
            .expect("reserve");
        assert_eq!(
            budget
                .retain_parked_occurrence(
                    f1_key.clone(),
                    ["p1:abc".to_owned()],
                    ["p1:abc".to_owned()]
                )
                .expect("park f1"),
            1
        );
        // Re-parking same key merges newly admitted /pt1: thread without double-counting p1:abc.
        assert_eq!(
            budget
                .retain_parked_occurrence(
                    f1_key.clone(),
                    ["p1:abc".to_owned()],
                    ["p1:abc".to_owned(), "p1:abc/pt1:x".to_owned()],
                )
                .expect("re-park f1"),
            1
        );
        assert_eq!(budget.thread_count(), 6);
        budget
            .retain_parked_occurrence(f2_key.clone(), ["m1:def".to_owned()], ["m1:def".to_owned()])
            .expect("park f2");
        budget
            .retain_parked_occurrence(f3_key.clone(), ["m1:ghi".to_owned()], ["m1:ghi".to_owned()])
            .expect("park f3");
        budget
            .retain_parked_occurrence(
                sibling_key.clone(),
                ["m1:sib".to_owned()],
                ["m1:sib".to_owned()],
            )
            .expect("park sibling");
        drop(guard);
        // `p1:abcdef` was not pinned by any parked occurrence, so only 5 remain.
        assert_eq!(budget.thread_count(), 5);

        // Descendant walk from p1:abc finds f2 and f3 transitively, never p1:abcdef.
        let (keys, roots) = budget.descendant_parked_occurrences(&["p1:abc".to_owned()]);
        assert_eq!(keys, vec![f3_key.clone(), f2_key.clone()]);
        assert_eq!(roots, vec!["m1:def".to_owned(), "m1:ghi".to_owned()]);
        // Walk does not mutate state until Postgres commits.
        assert_eq!(budget.thread_count(), 5);

        assert_eq!(budget.unretain_parked_occurrences(&keys), 2);
        assert_eq!(budget.unretain_parked_occurrences(&keys), 0);
        assert_eq!(budget.thread_count(), 3);
        assert!(budget.contains_thread("m1:sib"));

        assert_eq!(budget.unretain_parked_occurrence(&f1_key), 2);
        assert_eq!(budget.unretain_parked_occurrence(&sibling_key), 1);
        assert_eq!(budget.thread_count(), 0);
    }
}
