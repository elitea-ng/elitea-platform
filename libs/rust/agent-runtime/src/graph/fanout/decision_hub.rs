//! Central per-run decision router for concurrent and nested fan-out runners.
//!
//! Sharing a raw [`DecisionSource`] across multiple [`super::runner::FanoutRunner`]
//! instances causes one runner to acknowledge another runner's `interrupt_key`
//! as [`AckResult::Stale`]. [`DecisionHub`] wraps the single underlying source
//! per run and enforces these invariants:
//!
//! 1. Fetches from the underlying source and `AckResult::Stale` dispatches are
//!    serialized via `fetch_gate` (lock order: always `fetch_gate -> state`).
//!    An upstream batch longer than [`MAX_FETCH_DECISIONS`] fails immediately
//!    with [`DecisionError::Fault`].
//! 2. Each runner registers via [`DecisionHub::register_runner`] (bounded by
//!    [`MAX_REGISTERED_RUNNERS`], starting as `initializing = true`), registers
//!    its restored live `interrupt_key`s, and calls
//!    [`RunnerDecisionHandle::mark_ready`] before its first fetch.
//! 3. Decisions whose `interrupt_key` is owned (live or answered) by a runner
//!    are routed strictly into that runner's bounded inbox and are never
//!    delivered to another runner or acknowledged `Stale`. Every fetch returns
//!    at most [`MAX_FETCH_DECISIONS`] decisions (prioritizing owned decisions
//!    over stale probes), leaving excess items in `entry.inbox`.
//! 4. While any registered runner is `initializing` or any
//!    [`NestedRestoreGuard`] is active, unowned decisions are held in a bounded
//!    `unrouted` buffer and `AckResult::Stale` is suppressed.
//! 5. When a nested runner exits with `RunnerOutcome::Parked`, its live keys
//!    move into a bounded `handoff_keys` table bound to its explicit outer
//!    runner id until the outer runner claims them in `settle()` or drops
//!    (releasing them cleanly on cancel/error).
//! 6. Once all registered runners are ready, an unowned key is acknowledged
//!    `AckResult::Stale` only after every active runner that could accept the
//!    probe has checked `answered_pause` and voted `Stale` (runners whose
//!    inbox was full are recorded in `skipped_full` rather than stalling the
//!    probe), and no runner owns the key (live, answered, or handoff). Each
//!    orphaned key is acknowledged `Stale` at most once (re-opened only when
//!    the underlying ACK returns [`DecisionError::Unavailable`]).
//! 7. **Answered-key saturation:** once a runner tracks
//!    `MAX_ANSWERED_KEYS_PER_RUNNER` answered keys, additional answered keys
//!    are not retained in `key_owners` (active probes/unrouted/handoff entries
//!    for the key are still cleared once), keeping memory strictly bounded.
//!    Re-encountering a later key simply re-runs `answered_pause` probing
//!    across active runners before any `Stale` acknowledgement.
//! 8. **Nested restore handoff and startup limit:** when an outer runner
//!    restores a mid-run branch that holds an unjoined nested fan-out
//!    occurrence, it acquires a [`NestedRestoreGuard`] via
//!    [`DecisionHub::reserve_nested_restore`] before calling `mark_ready()`.
//!    That holds unowned decisions in `unrouted` and suppresses
//!    `AckResult::Stale` for both live unapplied and un-ACKed already-applied
//!    grandchild decisions until the nested runner atomically takes over via
//!    [`DecisionHub::register_runner_for_thread`]. If a nested occurrence
//!    already joined after an earlier `AckResult::Applied` returned
//!    [`DecisionError::Unavailable`] and then crashed, it will not re-enter on
//!    restart, so that already-applied key may be acknowledged `Stale` (audit
//!    ACK only, never affects live pauses or state). See invariants 6–7 for
//!    bounded `MAX_ANSWERED_KEYS_PER_RUNNER` and full-inbox `skipped_full`
//!    behavior.
//!
//! The internal `std::sync::Mutex` is never held across `.await`.

use std::collections::{BTreeMap, BTreeSet};
use std::sync::{Arc, Mutex, PoisonError};

use async_trait::async_trait;

use super::runner::{AckResult, DecisionBatch, DecisionError, DecisionSource, FetchedDecision};
use crate::graph::fanout_budget::{MAX_CHILD_THREADS, MAX_FETCH_DECISIONS, MAX_OPEN_INTERRUPTS};

/// Maximum concurrent runners registered in one [`DecisionHub`].
pub const MAX_REGISTERED_RUNNERS: usize = MAX_CHILD_THREADS;
/// Bounded per-runner answered-key history retained while the runner lives.
/// Past this cap, new answered keys clear active probes/buffers without
/// growing `key_owners` further (see module doc invariant 7).
const MAX_ANSWERED_KEYS_PER_RUNNER: usize = 256;
/// Bounded per-runner inbox (live cards are capped at `MAX_OPEN_INTERRUPTS`,
/// plus headroom for unowned probe deliveries).
const MAX_INBOX_PER_RUNNER: usize = MAX_OPEN_INTERRUPTS + MAX_FETCH_DECISIONS;
/// Bounded startup/takeover buffer for unowned decisions while initializing.
const MAX_UNROUTED_DECISIONS: usize = MAX_FETCH_DECISIONS * 2;
/// Bounded set of active stale-vote probes and recently stale-ACKed keys.
const MAX_STALE_TRACKED: usize = 256;
/// Bounded set of keys handed off from a parked nested runner to its outer runner.
const MAX_HANDOFF_KEYS: usize = MAX_OPEN_INTERRUPTS * 4;

/// Returned when [`DecisionHub::register_runner`] reaches [`MAX_REGISTERED_RUNNERS`].
#[derive(Clone, Copy, Debug, Eq, PartialEq, thiserror::Error)]
#[error("graph.fanout.decision_hub_runner_limit")]
pub struct RunnerLimitExceeded;

/// Strictly bounded insertion-ordered key table (no parallel queue drift).
struct BoundedKeys<V> {
    cap: usize,
    entries: Vec<(String, V)>,
}

impl<V> BoundedKeys<V> {
    fn new(cap: usize) -> Self {
        Self {
            cap,
            entries: Vec::new(),
        }
    }

    fn contains(&self, key: &str) -> bool {
        self.entries.iter().any(|(existing, _)| existing == key)
    }

    fn insert(&mut self, key: String, value: V) {
        if let Some((_, existing)) = self.entries.iter_mut().find(|(k, _)| k == &key) {
            *existing = value;
            return;
        }
        if self.entries.len() >= self.cap && !self.entries.is_empty() {
            self.entries.remove(0);
        }
        if self.cap > 0 {
            self.entries.push((key, value));
        }
    }

    fn remove(&mut self, key: &str) -> bool {
        if let Some(pos) = self.entries.iter().position(|(k, _)| k == key) {
            self.entries.remove(pos);
            true
        } else {
            false
        }
    }

    fn retain(&mut self, predicate: impl FnMut(&(String, V)) -> bool) {
        self.entries.retain(predicate);
    }

    #[cfg(test)]
    fn len(&self) -> usize {
        self.entries.len()
    }
}

struct RunnerEntry {
    initializing: bool,
    live_keys: BTreeSet<String>,
    answered_keys: BTreeSet<String>,
    inbox: BTreeMap<String, FetchedDecision>,
}

impl Default for RunnerEntry {
    fn default() -> Self {
        Self {
            initializing: true,
            live_keys: BTreeSet::new(),
            answered_keys: BTreeSet::new(),
            inbox: BTreeMap::new(),
        }
    }
}

struct StaleProbe {
    not_mine: BTreeSet<u64>,
    /// Runners whose inbox was full when the probe arrived (never stall on them).
    skipped_full: BTreeSet<u64>,
}

impl StaleProbe {
    fn new() -> Self {
        Self {
            not_mine: BTreeSet::new(),
            skipped_full: BTreeSet::new(),
        }
    }
}

struct HubState {
    next_runner_id: u64,
    next_restore_guard_id: u64,
    latest_revision: u64,
    runners: BTreeMap<u64, RunnerEntry>,
    /// Unjoined nested fan-out owner threads reserved before the outer runner
    /// marks ready, atomically handed off on `register_runner_for_thread`.
    pending_nested_restores: BTreeMap<u64, String>,
    /// Live or answered `interrupt_key` -> owning `runner_id`.
    key_owners: BTreeMap<String, u64>,
    /// Keys held between a nested runner parking and its outer runner settling,
    /// mapped to the outer runner id so dropping the outer runner releases them.
    handoff_keys: BoundedKeys<u64>,
    /// Unowned decisions held while at least one runner is `initializing`.
    unrouted: BTreeMap<String, FetchedDecision>,
    /// Unowned keys awaiting `answered_pause` checks from active runners.
    stale_probes: BTreeMap<String, StaleProbe>,
    /// Keys already acknowledged `Stale` once (strictly bounded FIFO eviction).
    stale_acked: BoundedKeys<()>,
}

impl Default for HubState {
    fn default() -> Self {
        Self {
            next_runner_id: 0,
            next_restore_guard_id: 0,
            latest_revision: 0,
            runners: BTreeMap::new(),
            pending_nested_restores: BTreeMap::new(),
            key_owners: BTreeMap::new(),
            handoff_keys: BoundedKeys::new(MAX_HANDOFF_KEYS),
            unrouted: BTreeMap::new(),
            stale_probes: BTreeMap::new(),
            stale_acked: BoundedKeys::new(MAX_STALE_TRACKED),
        }
    }
}

impl HubState {
    fn any_initializing(&self) -> bool {
        self.runners.values().any(|entry| entry.initializing)
            || !self.pending_nested_restores.is_empty()
    }

    fn is_protected(&self, key: &str) -> bool {
        self.key_owners.contains_key(key) || self.handoff_keys.contains(key)
    }

    fn claim_key(&mut self, runner_id: u64, key: &str) {
        self.key_owners.insert(key.to_owned(), runner_id);
        self.handoff_keys.remove(key);
        self.stale_probes.remove(key);
        self.stale_acked.remove(key);
        if let Some(decision) = self.unrouted.remove(key)
            && let Some(entry) = self.runners.get_mut(&runner_id)
        {
            let _ = insert_inbox(entry, decision);
        }
    }

    fn release_key_if_owned(&mut self, runner_id: u64, key: &str) {
        if self.key_owners.get(key) == Some(&runner_id) {
            self.key_owners.remove(key);
        }
    }

    fn probe_complete(&self, probe: &StaleProbe) -> bool {
        !self.runners.is_empty()
            && self
                .runners
                .keys()
                .all(|id| probe.not_mine.contains(id) || probe.skipped_full.contains(id))
    }

    fn ensure_probe(&mut self, key: &str) -> bool {
        if self.stale_probes.contains_key(key) {
            return true;
        }
        if self.stale_probes.len() >= MAX_STALE_TRACKED {
            return false;
        }
        self.stale_probes.insert(key.to_owned(), StaleProbe::new());
        true
    }

    fn fan_out_probe(&mut self, key: &str, caller_id: u64, decision: &FetchedDecision) {
        let not_mine = self
            .stale_probes
            .get(key)
            .map(|probe| probe.not_mine.clone())
            .unwrap_or_default();
        let mut skipped = Vec::new();
        let mut accepted = Vec::new();
        for (&other_id, entry) in &mut self.runners {
            if other_id != caller_id && !entry.initializing && !not_mine.contains(&other_id) {
                if insert_inbox(entry, decision.clone()) {
                    accepted.push(other_id);
                } else {
                    skipped.push(other_id);
                }
            }
        }
        if let Some(probe) = self.stale_probes.get_mut(key) {
            for id in accepted {
                probe.skipped_full.remove(&id);
            }
            for id in skipped {
                probe.skipped_full.insert(id);
            }
        }
    }

    /// Drain caller's inbox: check `key_owners` BEFORE `stale_acked` so a
    /// newly claimed owner never drops its queued decision.
    fn drain_caller_inbox(
        &mut self,
        caller_id: u64,
        owned_out: &mut BTreeMap<String, FetchedDecision>,
        probe_out: &mut BTreeMap<String, FetchedDecision>,
    ) {
        let Some(entry) = self.runners.get_mut(&caller_id) else {
            return;
        };
        let queued = std::mem::take(&mut entry.inbox);
        for (key, decision) in queued {
            match self.key_owners.get(&key).copied() {
                Some(owner) if owner == caller_id => {
                    owned_out.entry(key).or_insert(decision);
                }
                None if !self.handoff_keys.contains(&key) && !self.stale_acked.contains(&key) => {
                    let already_voted = self
                        .stale_probes
                        .get(&key)
                        .is_some_and(|probe| probe.not_mine.contains(&caller_id));
                    if !already_voted {
                        probe_out.entry(key).or_insert(decision);
                    }
                }
                Some(_) | None => {}
            }
        }
    }

    fn route_fetched(&mut self, caller_id: u64, batch: DecisionBatch) -> DecisionBatch {
        self.latest_revision = self.latest_revision.max(batch.decision_revision);
        let initializing = self.any_initializing();
        let mut owned_out = BTreeMap::new();
        let mut probe_out = BTreeMap::new();
        for decision in batch.decisions {
            let key = decision.interrupt_key.clone();
            if let Some(&owner) = self.key_owners.get(&key) {
                if owner == caller_id {
                    owned_out.insert(key, decision);
                } else if let Some(entry) = self.runners.get_mut(&owner) {
                    let _ = insert_inbox(entry, decision);
                }
                continue;
            }
            if self.handoff_keys.contains(&key) || self.stale_acked.contains(&key) {
                continue;
            }
            if initializing {
                if self.unrouted.contains_key(&key) || self.unrouted.len() < MAX_UNROUTED_DECISIONS
                {
                    self.unrouted.insert(key, decision);
                }
                continue;
            }
            if !self.ensure_probe(&key) {
                continue;
            }
            let already_voted = self
                .stale_probes
                .get(&key)
                .is_some_and(|probe| probe.not_mine.contains(&caller_id));
            if !already_voted {
                probe_out.insert(key.clone(), decision.clone());
            }
            self.fan_out_probe(&key, caller_id, &decision);
        }
        self.drain_caller_inbox(caller_id, &mut owned_out, &mut probe_out);
        let mut decisions = Vec::with_capacity(MAX_FETCH_DECISIONS);
        let mut overflow = Vec::new();
        for (_, decision) in owned_out.into_iter().chain(probe_out) {
            if decisions.len() < MAX_FETCH_DECISIONS {
                decisions.push(decision);
            } else {
                overflow.push(decision);
            }
        }
        if !overflow.is_empty()
            && let Some(entry) = self.runners.get_mut(&caller_id)
        {
            for decision in overflow {
                let _ = insert_inbox(entry, decision);
            }
        }
        DecisionBatch {
            decisions,
            decision_revision: self.latest_revision,
        }
    }

    fn flush_unrouted_when_ready(&mut self) {
        if self.any_initializing() || self.unrouted.is_empty() {
            return;
        }
        let unrouted = std::mem::take(&mut self.unrouted);
        let ready_ids: Vec<u64> = self
            .runners
            .iter()
            .filter(|(_, entry)| !entry.initializing)
            .map(|(&id, _)| id)
            .collect();
        for (key, decision) in unrouted {
            if let Some(&owner) = self.key_owners.get(&key) {
                if let Some(entry) = self.runners.get_mut(&owner) {
                    let _ = insert_inbox(entry, decision);
                }
                continue;
            }
            if self.handoff_keys.contains(&key) || self.stale_acked.contains(&key) {
                continue;
            }
            if !self.ensure_probe(&key) {
                continue;
            }
            let mut skipped = Vec::new();
            let mut accepted = Vec::new();
            for &id in &ready_ids {
                if let Some(entry) = self.runners.get_mut(&id) {
                    if insert_inbox(entry, decision.clone()) {
                        accepted.push(id);
                    } else {
                        skipped.push(id);
                    }
                }
            }
            if let Some(probe) = self.stale_probes.get_mut(&key) {
                for id in accepted {
                    probe.skipped_full.remove(&id);
                }
                for id in skipped {
                    probe.skipped_full.insert(id);
                }
            }
        }
    }
}

fn insert_inbox(entry: &mut RunnerEntry, decision: FetchedDecision) -> bool {
    if entry.inbox.contains_key(&decision.interrupt_key) || entry.inbox.len() < MAX_INBOX_PER_RUNNER
    {
        entry.inbox.insert(decision.interrupt_key.clone(), decision);
        true
    } else {
        false
    }
}

/// Central per-run wrapper around a single claim-fenced [`DecisionSource`].
pub struct DecisionHub {
    inner: Arc<dyn DecisionSource>,
    /// Serializes `inner.fetch()` and `inner.ack(Stale)` (`fetch_gate -> state`).
    fetch_gate: tokio::sync::Mutex<()>,
    state: Mutex<HubState>,
}

impl DecisionHub {
    #[must_use]
    pub fn new(inner: Arc<dyn DecisionSource>) -> Self {
        Self {
            inner,
            fetch_gate: tokio::sync::Mutex::new(()),
            state: Mutex::new(HubState::default()),
        }
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, HubState> {
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// Register one active runner (capped at [`MAX_REGISTERED_RUNNERS`]). The
    /// returned handle starts in `initializing = true` and deregisters on drop.
    ///
    /// # Errors
    ///
    /// [`RunnerLimitExceeded`] when [`MAX_REGISTERED_RUNNERS`] runners are
    /// already active.
    pub fn register_runner(self: &Arc<Self>) -> Result<RunnerDecisionHandle, RunnerLimitExceeded> {
        self.register_runner_for_thread(None)
    }

    /// Register one active runner for `owner_thread`, atomically releasing any
    /// matching [`NestedRestoreGuard`] entries under the same lock so
    /// `any_initializing()` never dips to `false` during the handoff.
    ///
    /// # Errors
    ///
    /// [`RunnerLimitExceeded`] when [`MAX_REGISTERED_RUNNERS`] runners are
    /// already active.
    pub fn register_runner_for_thread(
        self: &Arc<Self>,
        owner_thread: Option<&str>,
    ) -> Result<RunnerDecisionHandle, RunnerLimitExceeded> {
        let runner_id = {
            let mut state = self.lock();
            if state.runners.len() >= MAX_REGISTERED_RUNNERS {
                return Err(RunnerLimitExceeded);
            }
            let id = state.next_runner_id;
            state.next_runner_id = state.next_runner_id.saturating_add(1);
            state.runners.insert(id, RunnerEntry::default());
            if let Some(thread) = owner_thread {
                state
                    .pending_nested_restores
                    .retain(|_, reserved| reserved != thread);
            }
            id
        };
        Ok(RunnerDecisionHandle {
            hub: Arc::clone(self),
            runner_id,
        })
    }

    /// Hold `any_initializing()` true until a nested runner for `owner_thread`
    /// registers via [`Self::register_runner_for_thread`] or the returned
    /// [`NestedRestoreGuard`] drops (releasing buffered orphans cleanly).
    ///
    /// # Errors
    ///
    /// [`RunnerLimitExceeded`] when [`MAX_REGISTERED_RUNNERS`] nested restores
    /// are already reserved.
    pub fn reserve_nested_restore(
        self: &Arc<Self>,
        owner_thread: impl Into<String>,
    ) -> Result<NestedRestoreGuard, RunnerLimitExceeded> {
        let guard_id = {
            let mut state = self.lock();
            if state.pending_nested_restores.len() >= MAX_REGISTERED_RUNNERS {
                return Err(RunnerLimitExceeded);
            }
            let id = state.next_restore_guard_id;
            state.next_restore_guard_id = state.next_restore_guard_id.saturating_add(1);
            state
                .pending_nested_restores
                .insert(id, owner_thread.into());
            id
        };
        Ok(NestedRestoreGuard {
            hub: Arc::clone(self),
            guard_id,
        })
    }

    /// Whether at least one [`NestedRestoreGuard`] is currently held.
    #[must_use]
    pub fn has_pending_nested_restores(&self) -> bool {
        !self.lock().pending_nested_restores.is_empty()
    }

    #[cfg(test)]
    fn active_runners(&self) -> usize {
        self.lock().runners.len()
    }

    async fn fetch_for(&self, runner_id: u64) -> Result<DecisionBatch, DecisionError> {
        let _gate = self.fetch_gate.lock().await;
        let batch = self.inner.fetch().await?;
        if batch.decisions.len() > MAX_FETCH_DECISIONS {
            return Err(DecisionError::Fault);
        }
        let mut state = self.lock();
        Ok(state.route_fetched(runner_id, batch))
    }

    async fn ack_for(
        &self,
        runner_id: u64,
        decision: &FetchedDecision,
        result: &AckResult,
    ) -> Result<(), DecisionError> {
        let key = &decision.interrupt_key;
        match result {
            AckResult::Applied { .. } => {
                {
                    let mut state = self.lock();
                    record_answered(&mut state, runner_id, key);
                }
                self.inner.ack(decision, result).await
            }
            AckResult::Stale => {
                // Serialize `Stale` dispatch with `fetch()` (`fetch_gate -> state`).
                let _gate = self.fetch_gate.lock().await;
                let should_send = {
                    let mut state = self.lock();
                    if state.is_protected(key) || state.stale_acked.contains(key) {
                        return Ok(());
                    }
                    if state.any_initializing() {
                        if state.unrouted.contains_key(key)
                            || state.unrouted.len() < MAX_UNROUTED_DECISIONS
                        {
                            state.unrouted.insert(key.clone(), decision.clone());
                        }
                        return Ok(());
                    }
                    if !state.ensure_probe(key) {
                        return Ok(());
                    }
                    if let Some(probe) = state.stale_probes.get_mut(key) {
                        probe.not_mine.insert(runner_id);
                        probe.skipped_full.remove(&runner_id);
                    }
                    let all_voted = state
                        .stale_probes
                        .get(key)
                        .is_some_and(|probe| state.probe_complete(probe));
                    // Re-check protection and initialization immediately before sending.
                    if all_voted && !state.is_protected(key) && !state.any_initializing() {
                        state.stale_probes.remove(key);
                        state.stale_acked.insert(key.clone(), ());
                        true
                    } else {
                        false
                    }
                };
                if !should_send {
                    return Ok(());
                }
                let acked = self.inner.ack(decision, result).await;
                if matches!(acked, Err(DecisionError::Unavailable)) {
                    let mut state = self.lock();
                    state.stale_acked.remove(key);
                }
                acked
            }
        }
    }
}

fn record_answered(state: &mut HubState, runner_id: u64, key: &str) {
    let should_insert = state
        .runners
        .get(&runner_id)
        .is_some_and(|entry| entry.answered_keys.len() < MAX_ANSWERED_KEYS_PER_RUNNER);
    if should_insert {
        if let Some(entry) = state.runners.get_mut(&runner_id) {
            entry.answered_keys.insert(key.to_owned());
        }
        state.claim_key(runner_id, key);
    } else {
        state.handoff_keys.remove(key);
        state.stale_probes.remove(key);
        state.stale_acked.remove(key);
        state.unrouted.remove(key);
    }
}

/// RAII reservation keeping [`DecisionHub`] initializing while an unjoined
/// nested fan-out branch restores and registers its runner.
pub struct NestedRestoreGuard {
    hub: Arc<DecisionHub>,
    guard_id: u64,
}

impl Drop for NestedRestoreGuard {
    fn drop(&mut self) {
        let mut state = self.hub.lock();
        if state
            .pending_nested_restores
            .remove(&self.guard_id)
            .is_some()
        {
            state.flush_unrouted_when_ready();
        }
    }
}

/// One active runner's RAII registration in a [`DecisionHub`].
///
/// Dropping this handle removes the runner's ownership, stale-probe votes, and
/// any `handoff_keys` owned by this runner.
pub struct RunnerDecisionHandle {
    hub: Arc<DecisionHub>,
    runner_id: u64,
}

impl RunnerDecisionHandle {
    #[must_use]
    pub const fn runner_id(&self) -> u64 {
        self.runner_id
    }

    #[must_use]
    pub fn hub(&self) -> &Arc<DecisionHub> {
        &self.hub
    }

    /// Replace this runner's registered live `interrupt_key` set. Any key
    /// removed here (and not marked answered) is released.
    pub fn set_live_keys(&self, keys: impl IntoIterator<Item = String>) {
        let next: BTreeSet<String> = keys.into_iter().collect();
        let mut state = self.hub.lock();
        let previous = match state.runners.get_mut(&self.runner_id) {
            Some(entry) => std::mem::replace(&mut entry.live_keys, next.clone()),
            None => return,
        };
        for removed in previous.difference(&next) {
            let kept_answered = state
                .runners
                .get(&self.runner_id)
                .is_some_and(|entry| entry.answered_keys.contains(removed));
            if !kept_answered {
                state.release_key_if_owned(self.runner_id, removed);
            }
        }
        for key in &next {
            state.claim_key(self.runner_id, key);
        }
    }

    /// Record an `interrupt_key` belonging to an earlier pause of one of this
    /// runner's children so sibling runners never acknowledge it `Stale`.
    pub fn mark_answered_key(&self, key: &str) {
        let mut state = self.hub.lock();
        record_answered(&mut state, self.runner_id, key);
    }

    /// End the startup/takeover window for this runner after restored live keys
    /// have been registered. Flushes buffered unowned decisions once every
    /// registered runner is ready.
    pub fn mark_ready(&self) {
        let mut state = self.hub.lock();
        if let Some(entry) = state.runners.get_mut(&self.runner_id) {
            entry.initializing = false;
        }
        state.flush_unrouted_when_ready();
    }

    /// Protect open keys of a parking nested runner until `owner_runner_id`
    /// claims them in `settle()` or drops. Passing `None` records nothing
    /// (a root runner has no outer runner in this process to claim them).
    pub fn mark_parked_handoff(
        &self,
        keys: impl IntoIterator<Item = String>,
        owner_runner_id: Option<u64>,
    ) {
        let Some(owner) = owner_runner_id else {
            return;
        };
        let mut state = self.hub.lock();
        if !state.runners.contains_key(&owner) {
            return;
        }
        for key in keys {
            state.handoff_keys.insert(key, owner);
        }
    }

    /// Release handoff keys owned by this runner (for example after a
    /// delegated nested fan-out branch settles or re-parks).
    pub fn release_handoff_keys(&self, keys: &[String]) {
        if keys.is_empty() {
            return;
        }
        let mut state = self.hub.lock();
        state.handoff_keys.retain(|(key, owner)| {
            !(*owner == self.runner_id && keys.iter().any(|candidate| candidate == key))
        });
    }
}

#[async_trait]
impl DecisionSource for RunnerDecisionHandle {
    async fn fetch(&self) -> Result<DecisionBatch, DecisionError> {
        self.hub.fetch_for(self.runner_id).await
    }

    async fn ack(
        &self,
        decision: &FetchedDecision,
        result: &AckResult,
    ) -> Result<(), DecisionError> {
        self.hub.ack_for(self.runner_id, decision, result).await
    }
}

impl Drop for RunnerDecisionHandle {
    fn drop(&mut self) {
        let mut state = self.hub.lock();
        let Some(entry) = state.runners.remove(&self.runner_id) else {
            return;
        };
        for key in entry.live_keys.union(&entry.answered_keys) {
            state.release_key_if_owned(self.runner_id, key);
        }
        // Release any nested parked handoff keys owned by this outer runner.
        state
            .handoff_keys
            .retain(|(_, owner)| *owner != self.runner_id);
        let remaining: Vec<u64> = state.runners.keys().copied().collect();
        let mut clear_complete = Vec::new();
        for (key, probe) in &mut state.stale_probes {
            probe.not_mine.remove(&self.runner_id);
            probe.skipped_full.remove(&self.runner_id);
            if !remaining.is_empty()
                && remaining
                    .iter()
                    .all(|id| probe.not_mine.contains(id) || probe.skipped_full.contains(id))
            {
                clear_complete.push(key.clone());
            }
        }
        // Clear completed probes left behind when the last unvoted runner
        // dropped so the next fetch re-probes and acknowledges `Stale` cleanly.
        for key in clear_complete {
            state.stale_probes.remove(&key);
        }
        state.flush_unrouted_when_ready();
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};

    struct MockLedger {
        decisions: Mutex<BTreeMap<String, FetchedDecision>>,
        revision: AtomicUsize,
        stale_acks: Mutex<Vec<String>>,
        fail_next_ack: AtomicBool,
        lease_lost: AtomicBool,
    }

    impl MockLedger {
        fn new() -> Arc<Self> {
            Arc::new(Self {
                decisions: Mutex::new(BTreeMap::new()),
                revision: AtomicUsize::new(0),
                stale_acks: Mutex::new(Vec::new()),
                fail_next_ack: AtomicBool::new(false),
                lease_lost: AtomicBool::new(false),
            })
        }

        fn put(&self, key: &str) {
            let rev = u64::try_from(self.revision.fetch_add(1, Ordering::SeqCst) + 1).unwrap_or(1);
            self.decisions.lock().unwrap().insert(
                key.to_owned(),
                FetchedDecision {
                    interrupt_key: key.to_owned(),
                    request_id: format!("req-{key}"),
                    revision: rev,
                    decision_sha256: "00".repeat(32),
                    action: "approve".to_owned(),
                    value: None,
                    credential_ref: None,
                },
            );
        }

        fn stale_acks(&self) -> Vec<String> {
            self.stale_acks.lock().unwrap().clone()
        }
    }

    #[async_trait]
    impl DecisionSource for MockLedger {
        async fn fetch(&self) -> Result<DecisionBatch, DecisionError> {
            if self.lease_lost.load(Ordering::Acquire) {
                return Err(DecisionError::LeaseLost);
            }
            let decisions = self.decisions.lock().unwrap().values().cloned().collect();
            let rev = u64::try_from(self.revision.load(Ordering::Acquire)).unwrap_or(0);
            Ok(DecisionBatch {
                decisions,
                decision_revision: rev,
            })
        }

        async fn ack(
            &self,
            decision: &FetchedDecision,
            result: &AckResult,
        ) -> Result<(), DecisionError> {
            if self.lease_lost.load(Ordering::Acquire) {
                return Err(DecisionError::LeaseLost);
            }
            if self.fail_next_ack.swap(false, Ordering::AcqRel) {
                return Err(DecisionError::Unavailable);
            }
            if matches!(result, AckResult::Stale) {
                self.stale_acks
                    .lock()
                    .unwrap()
                    .push(decision.interrupt_key.clone());
                self.decisions
                    .lock()
                    .unwrap()
                    .remove(&decision.interrupt_key);
            }
            Ok(())
        }
    }

    fn decision(key: &str) -> FetchedDecision {
        FetchedDecision {
            interrupt_key: key.to_owned(),
            request_id: format!("req-{key}"),
            revision: 1,
            decision_sha256: "00".repeat(32),
            action: "approve".to_owned(),
            value: None,
            credential_ref: None,
        }
    }

    #[tokio::test]
    async fn routes_distinct_keys_suppresses_startup_stale_and_acks_orphan_once() {
        let ledger = MockLedger::new();
        ledger.put("ik-outer");
        ledger.put("ik-inner");
        ledger.put("ik-orphan");
        let hub = Arc::new(DecisionHub::new(ledger.clone()));

        let outer = hub.register_runner().expect("outer");
        let inner = hub.register_runner().expect("inner");
        outer.set_live_keys(["ik-outer".to_owned()]);
        outer.mark_ready();

        let batch = outer.fetch().await.expect("outer fetch");
        assert_eq!(
            batch
                .decisions
                .iter()
                .map(|d| d.interrupt_key.as_str())
                .collect::<Vec<_>>(),
            vec!["ik-outer"]
        );
        outer
            .ack(&decision("ik-orphan"), &AckResult::Stale)
            .await
            .expect("suppressed while initializing");
        assert_eq!(ledger.stale_acks(), Vec::<String>::new());

        inner.set_live_keys(["ik-inner".to_owned()]);
        inner.mark_ready();

        let inner_batch = inner.fetch().await.expect("inner fetch");
        let inner_keys: Vec<_> = inner_batch
            .decisions
            .iter()
            .map(|d| d.interrupt_key.as_str())
            .collect();
        assert!(inner_keys.contains(&"ik-inner"));
        assert!(inner_keys.contains(&"ik-orphan"));
        assert!(!inner_keys.contains(&"ik-outer"));

        outer
            .ack(&decision("ik-orphan"), &AckResult::Stale)
            .await
            .expect("first vote");
        assert_eq!(ledger.stale_acks(), Vec::<String>::new());

        inner
            .ack(&decision("ik-orphan"), &AckResult::Stale)
            .await
            .expect("second vote");
        assert_eq!(ledger.stale_acks(), vec!["ik-orphan".to_owned()]);

        outer
            .ack(&decision("ik-orphan"), &AckResult::Stale)
            .await
            .expect("deduped");
        assert_eq!(ledger.stale_acks(), vec!["ik-orphan".to_owned()]);

        drop(inner);
        drop(outer);
        assert_eq!(hub.active_runners(), 0);
    }

    #[tokio::test]
    async fn parked_handoff_protects_key_and_releases_when_outer_drops() {
        let ledger = MockLedger::new();
        ledger.put("ik-child");
        let hub = Arc::new(DecisionHub::new(ledger.clone()));

        let outer = hub.register_runner().expect("outer");
        let inner = hub.register_runner().expect("inner");
        let observer = hub.register_runner().expect("observer");
        outer.mark_ready();
        inner.set_live_keys(["ik-child".to_owned()]);
        inner.mark_ready();
        observer.mark_ready();

        inner.mark_parked_handoff(["ik-child".to_owned()], Some(outer.runner_id()));
        drop(inner);

        outer
            .ack(&decision("ik-child"), &AckResult::Stale)
            .await
            .expect("protected by handoff");
        assert_eq!(ledger.stale_acks(), Vec::<String>::new());

        drop(outer);
        assert_eq!(hub.lock().handoff_keys.len(), 0);
        observer
            .ack(&decision("ik-child"), &AckResult::Stale)
            .await
            .expect("released after outer dropped");
        assert_eq!(ledger.stale_acks(), vec!["ik-child".to_owned()]);
    }

    #[tokio::test]
    async fn fetch_caps_returned_batch_at_16_and_prioritizes_owned_over_probes() {
        let ledger = MockLedger::new();
        let hub = Arc::new(DecisionHub::new(ledger.clone()));
        let runner = hub.register_runner().expect("runner");
        let keys: Vec<String> = (0..20).map(|i| format!("ik-{i:02}")).collect();
        runner.set_live_keys(keys.clone());
        runner.mark_ready();
        {
            let mut state = hub.lock();
            let entry = state.runners.get_mut(&runner.runner_id()).expect("entry");
            for key in &keys {
                assert!(insert_inbox(entry, decision(key)));
            }
            assert!(insert_inbox(entry, decision("zz-orphan")));
        }

        let first = runner.fetch().await.expect("first bounded batch");
        assert_eq!(first.decisions.len(), MAX_FETCH_DECISIONS);
        assert!(
            first
                .decisions
                .iter()
                .all(|d| d.interrupt_key.starts_with("ik-"))
        );
        let second = runner.fetch().await.expect("second bounded batch");
        assert_eq!(second.decisions.len(), 5);
        assert_eq!(second.decisions[4].interrupt_key, "zz-orphan");
    }

    #[tokio::test]
    async fn claim_key_clears_stale_acked_and_delivers_queued_owned_decision() {
        let ledger = MockLedger::new();
        let hub = Arc::new(DecisionHub::new(ledger.clone()));
        let runner = hub.register_runner().expect("runner");
        runner.mark_ready();
        {
            let mut state = hub.lock();
            state.stale_acked.insert("ik-reclaimed".to_owned(), ());
            let entry = state.runners.get_mut(&runner.runner_id()).expect("entry");
            assert!(insert_inbox(entry, decision("ik-reclaimed")));
        }
        runner.set_live_keys(["ik-reclaimed".to_owned()]);
        assert!(!hub.lock().stale_acked.contains("ik-reclaimed"));
        let batch = runner.fetch().await.expect("delivered to owner");
        assert_eq!(
            batch
                .decisions
                .iter()
                .map(|d| d.interrupt_key.as_str())
                .collect::<Vec<_>>(),
            vec!["ik-reclaimed"]
        );
    }

    #[tokio::test]
    async fn unavailable_retries_bound_state_runner_drop_unblocks_and_full_inbox_skips() {
        let ledger = MockLedger::new();
        ledger.put("ik-orphan");
        let hub = Arc::new(DecisionHub::new(ledger.clone()));
        let r1 = hub.register_runner().expect("r1");
        r1.mark_ready();

        // Repeated Unavailable retries actually invoke `inner.ack`, reopen
        // `stale_acked`, and keep `stale_acked` strictly bounded.
        for _ in 0..32 {
            ledger.fail_next_ack.store(true, Ordering::Release);
            assert_eq!(
                r1.ack(&decision("ik-orphan"), &AckResult::Stale)
                    .await
                    .expect_err("unavailable propagates"),
                DecisionError::Unavailable
            );
            assert_eq!(hub.lock().stale_acked.len(), 0);
        }

        // Now register r2; r1 votes not-mine, then r2 drops before voting:
        // r1 must be re-probed cleanly and acknowledge `ik-orphan` `Stale` once.
        let r2 = hub.register_runner().expect("r2");
        r2.mark_ready();
        r1.ack(&decision("ik-orphan"), &AckResult::Stale)
            .await
            .expect("r1 vote");
        assert_eq!(ledger.stale_acks(), Vec::<String>::new());
        drop(r2);
        let re_probe = r1.fetch().await.expect("re-probe after r2 drop");
        assert_eq!(
            re_probe
                .decisions
                .iter()
                .map(|d| d.interrupt_key.as_str())
                .collect::<Vec<_>>(),
            vec!["ik-orphan"]
        );
        r1.ack(&decision("ik-orphan"), &AckResult::Stale)
            .await
            .expect("now unblocked");
        assert_eq!(ledger.stale_acks(), vec!["ik-orphan".to_owned()]);

        let r3 = hub.register_runner().expect("r3");
        r3.mark_ready();
        ledger.put("ik-orphan-2");
        {
            let mut state = hub.lock();
            let entry = state.runners.get_mut(&r3.runner_id()).expect("r3 entry");
            for idx in 0..MAX_INBOX_PER_RUNNER {
                assert!(insert_inbox(entry, decision(&format!("fill-{idx}"))));
            }
        }
        let batch = r1.fetch().await.expect("probe delivered to r1");
        assert_eq!(
            batch
                .decisions
                .iter()
                .map(|d| d.interrupt_key.as_str())
                .collect::<Vec<_>>(),
            vec!["ik-orphan-2"]
        );
        r1.ack(&decision("ik-orphan-2"), &AckResult::Stale)
            .await
            .expect("skips full r3 inbox");
        assert_eq!(
            ledger.stale_acks(),
            vec!["ik-orphan".to_owned(), "ik-orphan-2".to_owned()]
        );
    }

    #[tokio::test]
    async fn oversized_upstream_fetch_and_runner_cap_fail_typed() {
        let ledger = MockLedger::new();
        for idx in 0..=MAX_FETCH_DECISIONS {
            ledger.put(&format!("ik-{idx}"));
        }
        let hub = Arc::new(DecisionHub::new(ledger.clone()));
        let runner = hub.register_runner().expect("first");
        runner.mark_ready();
        assert_eq!(
            runner.fetch().await.expect_err("oversized fetch faults"),
            DecisionError::Fault
        );

        let mut handles = vec![runner];
        for _ in 1..MAX_REGISTERED_RUNNERS {
            handles.push(hub.register_runner().expect("within cap"));
        }
        assert_eq!(
            hub.register_runner().err(),
            Some(RunnerLimitExceeded),
            "130th runner must be refused"
        );
    }

    #[tokio::test]
    async fn unavailable_stale_ack_reopens_and_lease_lost_propagates() {
        let ledger = MockLedger::new();
        ledger.put("ik-orphan");
        ledger.fail_next_ack.store(true, Ordering::Release);
        let hub = Arc::new(DecisionHub::new(ledger.clone()));
        let runner = hub.register_runner().expect("runner");
        runner.mark_ready();

        assert_eq!(
            runner
                .ack(&decision("ik-orphan"), &AckResult::Stale)
                .await
                .expect_err("unavailable propagates"),
            DecisionError::Unavailable
        );
        assert_eq!(ledger.stale_acks(), Vec::<String>::new());

        runner
            .ack(&decision("ik-orphan"), &AckResult::Stale)
            .await
            .expect("retry succeeds");
        assert_eq!(ledger.stale_acks(), vec!["ik-orphan".to_owned()]);

        ledger.lease_lost.store(true, Ordering::Release);
        assert_eq!(
            runner.fetch().await.expect_err("lease lost propagates"),
            DecisionError::LeaseLost
        );
    }

    #[tokio::test]
    async fn nested_restore_guard_protects_live_and_applied_grandchild_decisions() {
        for live_grandchild in [true, false] {
            let ledger = MockLedger::new();
            ledger.put("ik-outer");
            ledger.put("ik-grandchild");
            ledger.put("ik-orphan");
            let hub = Arc::new(DecisionHub::new(ledger.clone()));

            let outer = hub.register_runner().expect("outer");
            let guard = hub
                .reserve_nested_restore("p1:b0/agent")
                .expect("reserve nested restore");
            outer.set_live_keys(["ik-outer".to_owned()]);
            outer.mark_ready();

            let batch = outer.fetch().await.expect("outer fetch");
            assert_eq!(
                batch
                    .decisions
                    .iter()
                    .map(|d| d.interrupt_key.as_str())
                    .collect::<Vec<_>>(),
                vec!["ik-outer"]
            );
            outer
                .ack(&decision("ik-grandchild"), &AckResult::Stale)
                .await
                .expect("suppressed by nested restore guard");
            outer
                .ack(&decision("ik-orphan"), &AckResult::Stale)
                .await
                .expect("suppressed by nested restore guard");
            assert_eq!(ledger.stale_acks(), Vec::<String>::new());

            let inner = hub
                .register_runner_for_thread(Some("p1:b0/agent"))
                .expect("inner registers atomically");
            {
                let state = hub.lock();
                assert_eq!(state.pending_nested_restores.len(), 0);
                assert!(state.any_initializing(), "inner is still initializing");
            }
            drop(guard);

            if live_grandchild {
                inner.set_live_keys(["ik-grandchild".to_owned()]);
            }
            inner.mark_ready();

            let inner_batch = inner.fetch().await.expect("inner fetch");
            let inner_keys: Vec<_> = inner_batch
                .decisions
                .iter()
                .map(|d| d.interrupt_key.as_str())
                .collect();
            assert!(inner_keys.contains(&"ik-grandchild"));
            assert!(inner_keys.contains(&"ik-orphan"));

            if live_grandchild {
                outer
                    .ack(&decision("ik-grandchild"), &AckResult::Stale)
                    .await
                    .expect("protected by inner live_keys");
            } else {
                inner
                    .ack(
                        &decision("ik-grandchild"),
                        &AckResult::Applied {
                            child_checkpoint_id: "inner-cp".to_owned(),
                        },
                    )
                    .await
                    .expect("inner claims already-applied probe");
            }
            outer
                .ack(&decision("ik-orphan"), &AckResult::Stale)
                .await
                .expect("outer vote");
            inner
                .ack(&decision("ik-orphan"), &AckResult::Stale)
                .await
                .expect("inner vote");
            assert_eq!(ledger.stale_acks(), vec!["ik-orphan".to_owned()]);
        }
    }

    #[tokio::test]
    async fn dropping_nested_restore_guard_flushes_orphans_and_enforces_cap() {
        let ledger = MockLedger::new();
        ledger.put("ik-orphan");
        let hub = Arc::new(DecisionHub::new(ledger.clone()));
        let outer = hub.register_runner().expect("outer");
        let guard = hub.reserve_nested_restore("p1:b0/agent").expect("reserve");
        outer.mark_ready();
        let held = outer.fetch().await.expect("held while guard active");
        assert_eq!(held.decisions, Vec::<FetchedDecision>::new());

        drop(guard);
        let flushed = outer.fetch().await.expect("flushed on drop");
        assert_eq!(
            flushed
                .decisions
                .iter()
                .map(|d| d.interrupt_key.as_str())
                .collect::<Vec<_>>(),
            vec!["ik-orphan"]
        );
        outer
            .ack(&decision("ik-orphan"), &AckResult::Stale)
            .await
            .expect("acked once");
        assert_eq!(ledger.stale_acks(), vec!["ik-orphan".to_owned()]);

        let mut guards = Vec::new();
        for idx in 0..MAX_REGISTERED_RUNNERS {
            guards.push(
                hub.reserve_nested_restore(format!("p1:b{idx}/agent"))
                    .expect("within cap"),
            );
        }
        assert_eq!(
            hub.reserve_nested_restore("p1:overflow/agent").err(),
            Some(RunnerLimitExceeded)
        );
    }
}
