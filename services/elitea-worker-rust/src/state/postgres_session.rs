//! Claim-bound ADK session persistence in Elitea's `PostgreSQL` runtime schema.
//!
//! This is intentionally separate from graph checkpoints. `SessionService`
//! owns conversation events and ADK state for every Runner; `Checkpointer`
//! additionally owns workflow frontier and interrupt state for graph agents.

#![allow(dead_code)] // Production assembly remains capability-gated.

use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::fmt;
use std::future::Future;
use std::sync::{Arc, LazyLock};
use std::time::Duration;

use adk_rust::session::{
    AppendEventRequest, CreateRequest, DeleteRequest, Events, GetRequest, ListRequest, Session,
    SessionService, State, extract_state_deltas, merge_states,
};
use adk_rust::{AdkError, AdkIdentity, ErrorCategory, ErrorComponent, Event};
use async_trait::async_trait;
use chrono::{DateTime, TimeZone as _, Utc};
use elitea_object_ids::ProjectId;
use serde::de::DeserializeOwned;
use serde_json::Value;
use sqlx::{PgPool, Postgres, Row, Transaction};
use thiserror::Error;
use tracing::Instrument as _;
use zeroize::Zeroizing;

use super::StateWriterLease;

mod counters;
pub(crate) use counters::probe_columns as probe_counter_columns;
#[cfg(test)]
pub(crate) use counters::{ColumnsProbe, probe_columns_once};

const SESSION_FAMILY: &str = "adk-session.2.0.0.v1";
const MAX_SHARED_STATE_BYTES: usize = 1024 * 1024;
const MAX_STATE_BYTES: usize = 8 * 1024 * 1024;
const MAX_EVENT_BYTES: usize = 16 * 1024 * 1024;
const MAX_EVENTS: usize = 4096;
const MAX_RETAINED_EVENT_BYTES: usize = 64 * 1024 * 1024;
const MAX_JSON_DEPTH: usize = 64;
const MAX_JSON_NODES: usize = 65_536;
const MAX_TENANT_BYTES: usize = 256;
const MAX_THREAD_BYTES: usize = 1024;
const MAX_IDENTITY_BYTES: usize = 256;
/// A session transaction waits at most this long for a writer or row lock.
/// Holders keep these locks for single statements, so a longer wait means a
/// stalled holder; the waiter fails with a retryable typed error instead.
pub(super) const WRITER_LOCK_TIMEOUT: Duration = Duration::from_secs(10);
const MAX_WRITER_LOCK_TIMEOUT: Duration = Duration::from_mins(1);
/// `PostgreSQL` ends a session transaction left idle this long while holding
/// writer locks, so a stalled holder cannot block takeover indefinitely.
pub(super) const IDLE_TRANSACTION_TIMEOUT: Duration = Duration::from_secs(30);
const MAX_IDLE_TRANSACTION_TIMEOUT: Duration = Duration::from_mins(5);
const MIN_SESSION_TIMEOUT: Duration = Duration::from_millis(1);
pub(super) const APPLICATION_CAPABILITY_ID: &str = "agent.execute.application.v1";
const ADHOC_CAPABILITY_ID: &str = "agent.execute.adhoc.v1";

/// Runtime bounds which can only tighten the database contract.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct SessionLimits {
    pub max_state_bytes: usize,
    pub max_event_bytes: usize,
    pub max_events: usize,
    pub max_retained_event_bytes: usize,
    pub max_json_depth: usize,
    pub max_json_nodes: usize,
    pub writer_lock_timeout: Duration,
    pub idle_transaction_timeout: Duration,
}

impl Default for SessionLimits {
    fn default() -> Self {
        Self {
            max_state_bytes: MAX_STATE_BYTES,
            max_event_bytes: MAX_EVENT_BYTES,
            max_events: MAX_EVENTS,
            max_retained_event_bytes: MAX_RETAINED_EVENT_BYTES,
            max_json_depth: MAX_JSON_DEPTH,
            max_json_nodes: MAX_JSON_NODES,
            writer_lock_timeout: WRITER_LOCK_TIMEOUT,
            idle_transaction_timeout: IDLE_TRANSACTION_TIMEOUT,
        }
    }
}

impl SessionLimits {
    fn validate(self) -> Result<Self, PostgresSessionError> {
        if self.max_state_bytes == 0
            || self.max_state_bytes > MAX_STATE_BYTES
            || self.max_event_bytes == 0
            || self.max_event_bytes > MAX_EVENT_BYTES
            || self.max_events == 0
            || self.max_events > MAX_EVENTS
            || self.max_retained_event_bytes == 0
            || self.max_retained_event_bytes > MAX_RETAINED_EVENT_BYTES
            || self.max_json_depth == 0
            || self.max_json_depth > MAX_JSON_DEPTH
            || self.max_json_nodes == 0
            || self.max_json_nodes > MAX_JSON_NODES
            || !(MIN_SESSION_TIMEOUT..=MAX_WRITER_LOCK_TIMEOUT).contains(&self.writer_lock_timeout)
            || !(MIN_SESSION_TIMEOUT..=MAX_IDLE_TRANSACTION_TIMEOUT)
                .contains(&self.idle_transaction_timeout)
        {
            return Err(PostgresSessionError::InvalidConfiguration);
        }
        Ok(self)
    }

    fn begin_statement(self) -> String {
        bounded_begin_statement(self.writer_lock_timeout, self.idle_transaction_timeout)
    }
}

/// `BEGIN` plus transaction-local bounds in one round trip. Only validated
/// integer milliseconds are formatted in, never caller text.
pub(super) fn bounded_begin_statement(writer_lock: Duration, idle: Duration) -> String {
    format!(
        "BEGIN; SET LOCAL lock_timeout = {}; SET LOCAL idle_in_transaction_session_timeout = {}",
        writer_lock.as_millis(),
        idle.as_millis()
    )
}

/// Every session transaction carries the lock-wait and idle bounds.
pub(super) async fn begin_bounded(
    pool: &PgPool,
    limits: SessionLimits,
) -> Result<Transaction<'static, Postgres>, PostgresSessionError> {
    // The statement is formatted from the configured duration limits, never
    // input. A transaction that finds a dead connection is begun once more
    // (`pool::begin`); nothing was sent before the statement.
    super::pool::begin(pool, &limits.begin_statement())
        .await
        .map_err(storage_error)
}

/// Stable, data-free failure at the Elitea session boundary.
#[derive(Debug, Error)]
pub enum PostgresSessionError {
    #[error("the PostgreSQL session configuration is invalid")]
    InvalidConfiguration,
    #[error("the PostgreSQL session identity is outside the authorized scope")]
    InvalidScope,
    #[error("the PostgreSQL session exceeds an approved resource limit")]
    ResourceExhausted,
    #[error("the PostgreSQL session writer is no longer current")]
    WriterNotCurrent,
    #[error("the PostgreSQL session event conflicts with different durable content")]
    EventConflict,
    #[error("the PostgreSQL session row is malformed or incompatible")]
    CorruptStoredState,
    #[error("PostgreSQL session storage is temporarily unavailable")]
    StorageUnavailable {
        #[source]
        source: sqlx::Error,
    },
    #[error("the PostgreSQL session operation failed")]
    StorageFailure {
        #[source]
        source: sqlx::Error,
    },
}

impl PostgresSessionError {
    #[must_use]
    pub const fn code(&self) -> &'static str {
        match self {
            Self::InvalidConfiguration => "session.invalid_configuration",
            Self::InvalidScope => "session.invalid_scope",
            Self::ResourceExhausted => "session.resource_exhausted",
            Self::WriterNotCurrent => "session.writer_not_current",
            Self::EventConflict => "session.event_conflict",
            Self::CorruptStoredState => "session.corrupt_state",
            Self::StorageUnavailable { .. } => "session.storage_unavailable",
            Self::StorageFailure { .. } => "session.storage_failure",
        }
    }

    pub(crate) fn into_adk(self) -> AdkError {
        let (category, message) = match self {
            Self::InvalidConfiguration | Self::InvalidScope => (
                ErrorCategory::InvalidInput,
                "the durable session identity or configuration is invalid",
            ),
            Self::ResourceExhausted => (
                ErrorCategory::InvalidInput,
                "the durable session reached an approved resource limit",
            ),
            Self::WriterNotCurrent => (
                ErrorCategory::Cancelled,
                "the durable session writer is no longer current",
            ),
            Self::EventConflict | Self::CorruptStoredState => (
                ErrorCategory::Internal,
                "the durable session state is inconsistent",
            ),
            Self::StorageUnavailable { .. } => (
                ErrorCategory::Unavailable,
                "durable session storage is temporarily unavailable",
            ),
            Self::StorageFailure { .. } => (
                ErrorCategory::Internal,
                "the durable session operation failed",
            ),
        };
        AdkError::new(ErrorComponent::Session, category, self.code(), message).with_source(self)
    }
}

/// One stored event with the row-local classification the active-history SQL
/// computes for it (FU-287). The incremental view applies only the global
/// retirement rules to these; it never reclassifies a payload itself.
#[derive(Clone, Debug)]
pub(crate) struct ClassifiedEvent {
    pub(crate) ordinal: i64,
    pub(crate) event: Event,
    pub(crate) payload_bytes: usize,
    pub(crate) recovery_marker: bool,
    pub(crate) branch: String,
    pub(crate) snapshot_agent: Option<String>,
    pub(crate) has_control: bool,
    pub(crate) author: Option<String>,
}

/// The committed rows after a given ordinal, and the writer's next ordinal.
#[derive(Debug)]
pub(crate) struct EventTail {
    pub(crate) head: i64,
    pub(crate) rows: Vec<ClassifiedEvent>,
    /// The tail passes the event or byte bound of a full read. Nothing was
    /// decoded (and the payloads were not transferred): read in full.
    pub(crate) too_large: bool,
}

/// The active view with its classification, in ascending ordinal order.
#[derive(Debug)]
pub(crate) struct ActiveSeed {
    pub(crate) head: i64,
    pub(crate) rows: Vec<ClassifiedEvent>,
    pub(crate) state_value: Option<Value>,
    /// The active rows pass the retained-byte bound. Nothing was decoded.
    pub(crate) too_large: bool,
}

// Test-only: skip the stored-totals fast path of `ensure_event_capacity`, so
// a measurement can time the exact classification alone. The flag belongs to
// the thread of the test that set it (a test runs on its own thread), so a
// test that turns it off never changes what a test running beside it sees.
#[cfg(test)]
thread_local! {
    static CAPACITY_FAST_PATH_OFF: std::cell::Cell<bool> = const { std::cell::Cell::new(false) };
}

#[cfg(test)]
fn capacity_fast_path_disabled() -> bool {
    CAPACITY_FAST_PATH_OFF.get()
}

/// Test-only: turn the capacity fast path off until the guard drops, which
/// restores the flag it found.
#[cfg(test)]
pub(crate) fn disable_capacity_fast_path() -> CapacityFastPathOff {
    CapacityFastPathOff(CAPACITY_FAST_PATH_OFF.replace(true))
}

#[cfg(test)]
pub(crate) struct CapacityFastPathOff(bool);

#[cfg(test)]
impl Drop for CapacityFastPathOff {
    fn drop(&mut self) {
        CAPACITY_FAST_PATH_OFF.set(self.0);
    }
}

/// The classification CTE over every row of the session.
pub(crate) fn classified_events_sql() -> &'static str {
    static SQL: LazyLock<String> = LazyLock::new(|| {
        include_str!("postgres_session_classified_events.sql").replace("{ORDINAL_AFTER}", "0")
    });
    &SQL
}

/// Classification plus the global retirement rules: the `active_events` CTE.
pub(crate) fn active_events_sql() -> &'static str {
    static SQL: LazyLock<String> = LazyLock::new(|| {
        format!(
            "{}{}",
            classified_events_sql(),
            include_str!("postgres_session_active_events.sql")
        )
    });
    &SQL
}

/// The active rows of a full read, newest first, `LIMIT $13`.
fn load_events_sql() -> &'static str {
    static SQL: LazyLock<String> = LazyLock::new(|| {
        format!(
            "{} SELECT event_payload, event_timestamp FROM active_events ORDER BY event_ordinal DESC LIMIT $13",
            active_events_sql()
        )
    });
    &SQL
}

/// The rows after `$11` with their classification, oldest first, `LIMIT $12`.
/// The payload is returned only while the rows' bytes stay within `$13`, so a
/// tail over the byte bound is neither transferred nor decoded.
fn events_since_sql() -> &'static str {
    static SQL: LazyLock<String> = LazyLock::new(|| {
        format!(
            "{} SELECT event_ordinal, \
             CASE WHEN sum(payload_bytes) OVER () <= $13 THEN event_payload END AS event_payload, \
             event_timestamp, payload_bytes, recovery_marker, branch, snapshot_agent, \
             has_control, author FROM classified ORDER BY event_ordinal ASC LIMIT $12",
            include_str!("postgres_session_classified_events.sql")
                .replace("{ORDINAL_AFTER}", "$11")
        )
    });
    &SQL
}

/// The active rows with their classification, newest first, `LIMIT $13`; the
/// payload is returned only while the active bytes stay within `$14`.
fn active_seed_sql() -> &'static str {
    static SQL: LazyLock<String> = LazyLock::new(|| {
        format!(
            "{} SELECT event_ordinal, \
             CASE WHEN sum(payload_bytes) OVER () <= $14 THEN event_payload END AS event_payload, \
             event_timestamp, payload_bytes, recovery_marker, branch, snapshot_agent, \
             has_control, author FROM active_events ORDER BY event_ordinal DESC LIMIT $13",
            active_events_sql()
        )
    });
    &SQL
}

/// One non-cloneable claim/fence binding for an exact ADK session lineage.
///
/// Raw construction is crate-private. The native invocation coordinator will
/// derive it from the accepted claim and the admitted frozen definition.
#[derive(Clone)]
pub(crate) struct SessionWriterAuthority {
    tenant_id: String,
    resource_project_id: ProjectId,
    projection_project_id: ProjectId,
    capability_id: &'static str,
    definition_digest: [u8; 32],
    thread_id: String,
    app_name: String,
    user_id: String,
    session_id: String,
    execution_id: String,
    generation: i64,
    claim_id: String,
    claim_attempt: i64,
    lease_epoch: i64,
    claim_started_at: DateTime<Utc>,
    workload_session_id: String,
    producer_id: String,
    fence_token: Zeroizing<[u8; 32]>,
}

impl SessionWriterAuthority {
    #[allow(clippy::too_many_arguments)]
    pub(crate) fn new(
        tenant_id: String,
        resource_project_id: ProjectId,
        projection_project_id: ProjectId,
        capability_id: &'static str,
        definition_digest: [u8; 32],
        thread_id: String,
        app_name: String,
        user_id: String,
        session_id: String,
        execution_id: String,
        generation: u64,
        claim_id: String,
        claim_attempt: u64,
        lease_epoch: u64,
        claim_started_at_unix_micros: i64,
        workload_session_id: String,
        producer_id: String,
        fence_token: [u8; 32],
    ) -> Result<Self, PostgresSessionError> {
        let generation =
            i64::try_from(generation).map_err(|_| PostgresSessionError::InvalidScope)?;
        let claim_attempt =
            i64::try_from(claim_attempt).map_err(|_| PostgresSessionError::InvalidScope)?;
        let lease_epoch =
            i64::try_from(lease_epoch).map_err(|_| PostgresSessionError::InvalidScope)?;
        let claim_started_at = Utc
            .timestamp_micros(claim_started_at_unix_micros)
            .single()
            .ok_or(PostgresSessionError::InvalidScope)?;
        let authority = Self {
            tenant_id,
            resource_project_id,
            projection_project_id,
            capability_id,
            definition_digest,
            thread_id,
            app_name,
            user_id,
            session_id,
            execution_id,
            generation,
            claim_id,
            claim_attempt,
            lease_epoch,
            claim_started_at,
            workload_session_id,
            producer_id,
            fence_token: Zeroizing::new(fence_token),
        };
        authority.validate()?;
        Ok(authority)
    }

    fn validate(&self) -> Result<(), PostgresSessionError> {
        if !bounded(&self.tenant_id, MAX_TENANT_BYTES)
            || !bounded(&self.thread_id, MAX_THREAD_BYTES)
            || !bounded(&self.app_name, MAX_IDENTITY_BYTES)
            || !bounded(&self.user_id, MAX_IDENTITY_BYTES)
            || !bounded(&self.session_id, MAX_IDENTITY_BYTES)
            || !bounded(&self.execution_id, MAX_IDENTITY_BYTES)
            || !bounded(&self.claim_id, MAX_IDENTITY_BYTES)
            || !bounded(&self.workload_session_id, MAX_IDENTITY_BYTES)
            || !bounded(&self.producer_id, MAX_IDENTITY_BYTES)
            || !self.resource_project_id.is_valid()
            || !self.projection_project_id.is_valid()
            || !matches!(
                self.capability_id,
                APPLICATION_CAPABILITY_ID | ADHOC_CAPABILITY_ID
            )
            || self.definition_digest.iter().all(|byte| *byte == 0)
            || self.generation <= 0
            || self.claim_attempt <= 0
            || self.lease_epoch <= 0
            || self.claim_started_at.timestamp_micros() <= 0
            || self.fence_token.iter().all(|byte| *byte == 0)
        {
            return Err(PostgresSessionError::InvalidScope);
        }
        Ok(())
    }
}

/// ADK `SessionService` activated for one supervised Elitea execution claim.
///
/// Main-authored claim time orders durable writer takeover in `agentstate`;
/// the attached live-lease guard rejects local work after cancellation,
/// supervision loss, or expiry. This deliberately avoids querying Main's
/// business tables from the separate state database.
pub struct PostgresSessionService {
    pool: PgPool,
    authority: SessionWriterAuthority,
    limits: SessionLimits,
    state_writer_lease: Arc<dyn StateWriterLease>,
    parent: Option<Arc<Self>>,
    replay_equivalence: Option<fn(&mut Event)>,
    /// Whether this writer keeps and reads the capacity counters and event
    /// digests of agentstate migration 0022 (see `counters`).
    counters: bool,
}

struct StoredSession {
    app_name: String,
    user_id: String,
    session_id: String,
    state: HashMap<String, Value>,
    events: Vec<Event>,
    updated_at: DateTime<Utc>,
}

impl Session for StoredSession {
    fn id(&self) -> &str {
        &self.session_id
    }

    fn app_name(&self) -> &str {
        &self.app_name
    }

    fn user_id(&self) -> &str {
        &self.user_id
    }

    fn state(&self) -> &dyn State {
        self
    }

    fn events(&self) -> &dyn Events {
        self
    }

    fn last_update_time(&self) -> DateTime<Utc> {
        self.updated_at
    }
}

impl State for StoredSession {
    fn get(&self, key: &str) -> Option<Value> {
        self.state.get(key).cloned()
    }

    fn set(&mut self, key: String, value: Value) {
        if adk_rust::validate_state_key(&key).is_ok() {
            self.state.insert(key, value);
        }
    }

    fn all(&self) -> HashMap<String, Value> {
        self.state.clone()
    }
}

impl Events for StoredSession {
    fn all(&self) -> Vec<Event> {
        self.events.clone()
    }

    fn len(&self) -> usize {
        self.events.len()
    }

    fn at(&self, index: usize) -> Option<&Event> {
        self.events.get(index)
    }
}

impl fmt::Debug for PostgresSessionService {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("PostgresSessionService")
            .field("session_family", &SESSION_FAMILY)
            .field("limits", &self.limits)
            .finish_non_exhaustive()
    }
}

/// Primary key of the active root row in `elitea_runtime.agent_session_writers`,
/// used to fence ordinary-agent pipeline-tool node journals against the run's
/// session claim (FU-358). Holds no secrets or fence tokens.
#[derive(Clone)]
pub(in crate::state) struct SessionWriterKey {
    pub(in crate::state) tenant_id: String,
    pub(in crate::state) resource_project_id: ProjectId,
    pub(in crate::state) projection_project_id: ProjectId,
    pub(in crate::state) capability_id: &'static str,
    pub(in crate::state) session_family: &'static str,
    pub(in crate::state) definition_digest: [u8; 32],
    pub(in crate::state) thread_id: String,
    pub(in crate::state) app_name: String,
    pub(in crate::state) user_id: String,
    pub(in crate::state) session_id: String,
}

impl PostgresSessionService {
    /// Derive the claim-fenced checkpoint binding anchored to this root session
    /// writer row so a non-member agent's pipeline-tool direct nodes journal
    /// under the exact same claim and live lease (FU-358).
    pub(in crate::state) fn checkpoint_journal_binding(
        &self,
    ) -> Result<
        (
            PgPool,
            super::CheckpointWriterAuthority,
            SessionWriterKey,
            Arc<dyn StateWriterLease>,
        ),
        super::PostgresCheckpointError,
    > {
        let root = self.parent.as_deref().unwrap_or(self);
        let auth = &root.authority;
        let generation = u64::try_from(auth.generation).map_err(|_| {
            super::PostgresCheckpointError::InvalidScope("the session generation is outside u64")
        })?;
        let claim_attempt = u64::try_from(auth.claim_attempt).map_err(|_| {
            super::PostgresCheckpointError::InvalidScope("the session claim attempt is outside u64")
        })?;
        let lease_epoch = u64::try_from(auth.lease_epoch).map_err(|_| {
            super::PostgresCheckpointError::InvalidScope("the session lease epoch is outside u64")
        })?;
        let mut fence_token = [0_u8; 32];
        fence_token.copy_from_slice(auth.fence_token.as_slice());
        let checkpoint_authority = super::CheckpointWriterAuthority::new(
            auth.tenant_id.clone(),
            auth.resource_project_id,
            auth.projection_project_id,
            auth.capability_id,
            auth.definition_digest,
            auth.thread_id.clone(),
            auth.execution_id.clone(),
            generation,
            auth.claim_id.clone(),
            claim_attempt,
            lease_epoch,
            auth.claim_started_at.timestamp_micros(),
            auth.workload_session_id.clone(),
            auth.producer_id.clone(),
            fence_token,
        )?;
        let key = SessionWriterKey {
            tenant_id: auth.tenant_id.clone(),
            resource_project_id: auth.resource_project_id,
            projection_project_id: auth.projection_project_id,
            capability_id: auth.capability_id,
            session_family: SESSION_FAMILY,
            definition_digest: auth.definition_digest,
            thread_id: auth.thread_id.clone(),
            app_name: auth.app_name.clone(),
            user_id: auth.user_id.clone(),
            session_id: auth.session_id.clone(),
        };
        Ok((
            root.pool.clone(),
            checkpoint_authority,
            key,
            Arc::clone(&root.state_writer_lease),
        ))
    }

    /// Lend a claim-fenced journal authority for saved-pipeline tools invoked
    /// by this ordinary agent turn (FU-358).
    pub(crate) fn pipeline_tool_journals(
        self: &Arc<Self>,
        checkpoint_limits: super::CheckpointLimits,
    ) -> Arc<dyn crate::agents::graph::node_recovery_runtime::PipelineToolJournalAuthority> {
        super::postgres_checkpointer::session_pipeline_tool_journals(
            Arc::clone(self),
            checkpoint_limits,
        )
    }

    /// Lend a claim-fenced DB session journal for saved-pipeline tools invoked
    /// by this ordinary agent turn (5e-4).
    pub(crate) fn db_session_journal(
        self: &Arc<Self>,
        checkpoint_limits: super::CheckpointLimits,
    ) -> Arc<dyn crate::agents::graph::db_action_runtime::DbSessionJournal> {
        super::postgres_checkpointer::session_db_session_journal(
            Arc::clone(self),
            checkpoint_limits,
        )
    }

    /// This writer, owned: what a [`Self::driven`] transaction runs on.
    fn owned(&self) -> Self {
        Self {
            pool: self.pool.clone(),
            authority: self.authority.clone(),
            limits: self.limits,
            state_writer_lease: Arc::clone(&self.state_writer_lease),
            parent: self.parent.clone(),
            replay_equivalence: self.replay_equivalence,
            counters: self.counters,
        }
    }

    /// Run one transactional session operation so that it finishes even
    /// while its caller is not polled (#1534).
    ///
    /// A caller may suspend mid-operation: a stream that yields while a tool
    /// batch is pinned beside it (the vendored LLM agent drains tool progress
    /// with `select!` and yields each event while the batch's dispatch
    /// future waits) parks a dispatch-journal or approved-call append right
    /// after it locked the writer row and updated `agent_sessions`. The
    /// Runner then persists the yielded event under that same row lock, and
    /// nothing polls the parked append to commit it: the backend sits idle in
    /// transaction until `lock_timeout` fails the run. A
    /// [`DrivenTask`](crate::agents::driven::DrivenTask) moves the operation
    /// to its own task the first time it is pending, so a transaction, once
    /// begun, runs to its commit or rollback whatever the caller does.
    /// Dropping the call still aborts it (and rolls back), as before.
    async fn driven<T, W>(
        &self,
        span: &tracing::Span,
        work: impl FnOnce(Self) -> W,
    ) -> adk_rust::Result<Result<T, PostgresSessionError>>
    where
        T: Send + 'static,
        W: Future<Output = Result<T, PostgresSessionError>> + Send + 'static,
    {
        crate::agents::driven::DrivenTask::new(work(self.owned()).instrument(span.clone())).await
    }

    /// Activate this claim as the only current writer for the exact session.
    pub(crate) async fn activate(
        pool: PgPool,
        authority: SessionWriterAuthority,
        limits: SessionLimits,
        state_writer_lease: Arc<dyn StateWriterLease>,
    ) -> Result<Self, PostgresSessionError> {
        Self::activate_with_parent(pool, authority, limits, state_writer_lease, None).await
    }

    /// Activation runs to its commit even while the caller is parked (a
    /// child session activated inside a tool batch share-locks its parent's
    /// writer row; see [`Self::driven`]).
    async fn activate_with_parent(
        pool: PgPool,
        authority: SessionWriterAuthority,
        limits: SessionLimits,
        state_writer_lease: Arc<dyn StateWriterLease>,
        parent: Option<Arc<Self>>,
    ) -> Result<Self, PostgresSessionError> {
        crate::agents::driven::DrivenTask::new(Self::activate_in_transaction(
            pool,
            authority,
            limits,
            state_writer_lease,
            parent,
        ))
        .await
        .unwrap_or_else(|_| {
            Err(PostgresSessionError::StorageFailure {
                source: sqlx::Error::WorkerCrashed,
            })
        })
    }

    async fn activate_in_transaction(
        pool: PgPool,
        authority: SessionWriterAuthority,
        limits: SessionLimits,
        state_writer_lease: Arc<dyn StateWriterLease>,
        parent: Option<Arc<Self>>,
    ) -> Result<Self, PostgresSessionError> {
        authority.validate()?;
        let limits = limits.validate()?;
        state_writer_lease
            .ensure_current()
            .map_err(|_| PostgresSessionError::WriterNotCurrent)?;
        let mut transaction = begin_bounded(&pool, limits).await?;
        if let Some(parent) = &parent {
            parent.lock_writer_row(&mut transaction, false).await?;
        }
        let activated =
            activate_writer_row(&mut transaction, &authority, authority.claim_started_at).await?;
        if activated.as_deref() != Some(authority.claim_id.as_str()) {
            return Err(PostgresSessionError::WriterNotCurrent);
        }
        state_writer_lease
            .ensure_current()
            .map_err(|_| PostgresSessionError::WriterNotCurrent)?;
        transaction.commit().await.map_err(storage_error)?;
        Ok(Self {
            pool,
            authority,
            limits,
            state_writer_lease,
            parent,
            replay_equivalence: None,
            counters: counters::columns_present(),
        })
    }

    /// Test-only: write and read like a worker that predates (`false`) or
    /// knows (`true`) the counters of migration 0022.
    #[cfg(test)]
    pub(crate) fn with_counters(mut self, counters: bool) -> Self {
        self.counters = counters;
        self
    }

    /// Treat a re-send of an already stored event as that event when the two differ only in the
    /// routing context `canonical` removes.
    ///
    /// A resumed graph re-emits the original events of the calls it owns, under the same event
    /// id, content and timestamp, but routed to the CURRENT invocation. Without this the exact
    /// append check would call every such replay a conflict and fail the resume. Any difference
    /// outside the removed routing keys is still `EventConflict`.
    #[must_use]
    pub(crate) fn with_replay_equivalence(mut self, canonical: fn(&mut Event)) -> Self {
        self.replay_equivalence = Some(canonical);
        self
    }

    /// Whether `event` is the stored event of the same id, modulo replay routing.
    async fn is_stored_replay(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        event: &Event,
    ) -> Result<bool, PostgresSessionError> {
        let Some(canonical) = self.replay_equivalence else {
            return Ok(false);
        };
        let stored = sqlx::query_scalar::<_, String>(
            r"
SELECT event_payload
FROM elitea_runtime.agent_session_events
WHERE tenant_id = $1
  AND resource_project_id = $2
  AND projection_project_id = $3
  AND capability_id = $4
  AND session_family = $5
  AND definition_digest = $6
  AND thread_id = $7
  AND app_name = $8
  AND user_id = $9
  AND session_id = $10
  AND event_id = $11
            ",
        )
        .bind(&self.authority.tenant_id)
        .bind(self.authority.resource_project_id.as_uuid())
        .bind(self.authority.projection_project_id.as_uuid())
        .bind(self.authority.capability_id)
        .bind(SESSION_FAMILY)
        .bind(self.authority.definition_digest.as_slice())
        .bind(&self.authority.thread_id)
        .bind(&self.authority.app_name)
        .bind(&self.authority.user_id)
        .bind(&self.authority.session_id)
        .bind(&event.id)
        .fetch_optional(&mut **transaction)
        .await
        .map_err(storage_error)?;
        let Some(stored) = stored else {
            return Ok(false);
        };
        let mut stored = decode_event(&stored, self.limits)?;
        let mut incoming = event.clone();
        canonical(&mut stored);
        canonical(&mut incoming);
        Ok(encode_event(&stored, self.limits)? == encode_event(&incoming, self.limits)?)
    }

    /// Derive a worker-owned model session without widening the root service scope.
    /// Both writer rows remain fenced by the same supervised execution claim.
    pub(crate) async fn model_scope(
        self: &Arc<Self>,
        identity: &AdkIdentity,
    ) -> Result<Self, PostgresSessionError> {
        self.require_app_user(identity.app_name.as_ref(), identity.user_id.as_ref())?;
        let suffix = identity.session_id.as_ref().strip_prefix("elitea-model-");
        if self.parent.is_some()
            || !suffix.is_some_and(|value| {
                value.len() == 64 && value.bytes().all(|byte| byte.is_ascii_hexdigit())
            })
        {
            return Err(PostgresSessionError::InvalidScope);
        }
        let mut authority = self.authority.clone();
        authority.session_id = identity.session_id.to_string();
        Self::activate_with_parent(
            self.pool.clone(),
            authority,
            self.limits,
            self.state_writer_lease.clone(),
            Some(self.clone()),
        )
        .await
    }

    fn require_identity(
        &self,
        app_name: &str,
        user_id: &str,
        session_id: &str,
    ) -> Result<(), PostgresSessionError> {
        if app_name != self.authority.app_name
            || user_id != self.authority.user_id
            || session_id != self.authority.session_id
        {
            return Err(PostgresSessionError::InvalidScope);
        }
        Ok(())
    }

    fn require_app_user(&self, app_name: &str, user_id: &str) -> Result<(), PostgresSessionError> {
        if app_name != self.authority.app_name || user_id != self.authority.user_id {
            return Err(PostgresSessionError::InvalidScope);
        }
        Ok(())
    }

    async fn lock_current_writer(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        exclusive: bool,
    ) -> Result<i64, PostgresSessionError> {
        // Lock the root first. Replacement cannot admit a stale child write,
        // even before this worker observes loss of its live lease.
        if let Some(parent) = &self.parent {
            parent.lock_writer_row(transaction, false).await?;
        }
        self.lock_writer_row(transaction, exclusive).await
    }

    /// Lock the writer row and return its `next_event_ordinal`: under the lock
    /// the events with a lower ordinal are exactly the committed prefix.
    async fn lock_writer_row(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        exclusive: bool,
    ) -> Result<i64, PostgresSessionError> {
        self.state_writer_lease
            .ensure_current()
            .map_err(|_| PostgresSessionError::WriterNotCurrent)?;
        let writer_sql = if exclusive {
            CURRENT_WRITER_EXCLUSIVE_SQL
        } else {
            CURRENT_WRITER_SHARED_SQL
        };
        sqlx::query_scalar::<_, i64>(writer_sql)
            .bind(&self.authority.tenant_id)
            .bind(self.authority.resource_project_id.as_uuid())
            .bind(self.authority.projection_project_id.as_uuid())
            .bind(self.authority.capability_id)
            .bind(SESSION_FAMILY)
            .bind(self.authority.definition_digest.as_slice())
            .bind(&self.authority.thread_id)
            .bind(&self.authority.app_name)
            .bind(&self.authority.user_id)
            .bind(&self.authority.session_id)
            .bind(&self.authority.claim_id)
            .bind(&self.authority.execution_id)
            .bind(self.authority.generation)
            .bind(self.authority.claim_attempt)
            .bind(self.authority.lease_epoch)
            .fetch_optional(&mut **transaction)
            .await
            .map_err(storage_error)?
            .ok_or(PostgresSessionError::WriterNotCurrent)
    }

    async fn commit_current(
        &self,
        transaction: Transaction<'_, Postgres>,
    ) -> Result<(), PostgresSessionError> {
        self.state_writer_lease
            .ensure_current()
            .map_err(|_| PostgresSessionError::WriterNotCurrent)?;
        transaction.commit().await.map_err(storage_error)
    }

    async fn create_session(
        &self,
        req: CreateRequest,
    ) -> Result<Box<dyn Session>, PostgresSessionError> {
        req.try_identity()
            .map_err(|_| PostgresSessionError::InvalidScope)?;
        let session_id = req
            .session_id
            .as_deref()
            .ok_or(PostgresSessionError::InvalidScope)?
            .to_owned();
        self.require_identity(&req.app_name, &req.user_id, &session_id)?;
        let (app_state, user_state, session_state) = extract_state_deltas(&req.state);
        validate_state(&app_state, self.limits)?;
        validate_state(&user_state, self.limits)?;
        validate_state(&session_state, self.limits)?;
        let now = Utc::now();
        let mut transaction = begin_bounded(&self.pool, self.limits).await?;
        self.lock_current_writer(&mut transaction, true).await?;
        upsert_app_state(
            &mut transaction,
            &self.authority,
            &app_state,
            now,
            self.limits,
        )
        .await?;
        upsert_user_state(
            &mut transaction,
            &self.authority,
            &user_state,
            now,
            self.limits,
        )
        .await?;
        let stored_app_state =
            load_app_state(&mut transaction, &self.authority, self.limits).await?;
        let stored_user_state =
            load_user_state(&mut transaction, &self.authority, self.limits).await?;
        let session_json = encode_state(&session_state, self.limits)?;
        sqlx::query(
            r"
INSERT INTO elitea_runtime.agent_sessions (
    tenant_id, resource_project_id, projection_project_id, capability_id,
    session_family, definition_digest, thread_id, app_name, user_id,
    session_id, state, created_at, updated_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $12)
            ",
        )
        .bind(&self.authority.tenant_id)
        .bind(self.authority.resource_project_id.as_uuid())
        .bind(self.authority.projection_project_id.as_uuid())
        .bind(self.authority.capability_id)
        .bind(SESSION_FAMILY)
        .bind(self.authority.definition_digest.as_slice())
        .bind(&self.authority.thread_id)
        .bind(&self.authority.app_name)
        .bind(&self.authority.user_id)
        .bind(&self.authority.session_id)
        .bind(&session_json)
        .bind(now)
        .execute(&mut *transaction)
        .await
        .map_err(storage_error)?;
        self.commit_current(transaction).await?;
        let merged = merge_states(&stored_app_state, &stored_user_state, &session_state);
        Ok(Box::new(StoredSession {
            app_name: req.app_name,
            user_id: req.user_id,
            session_id,
            state: merged,
            events: Vec::new(),
            updated_at: now,
        }))
    }

    async fn get_session(&self, req: GetRequest) -> Result<Box<dyn Session>, PostgresSessionError> {
        req.try_identity()
            .map_err(|_| PostgresSessionError::InvalidScope)?;
        self.require_identity(&req.app_name, &req.user_id, &req.session_id)?;
        if req
            .num_recent_events
            .is_some_and(|limit| limit > self.limits.max_events)
        {
            return Err(PostgresSessionError::ResourceExhausted);
        }
        let mut transaction = begin_bounded(&self.pool, self.limits).await?;
        self.lock_current_writer(&mut transaction, false).await?;
        let session_row = self.load_session_row(&mut transaction).await?;
        let events = self
            .load_events(&mut transaction, req.num_recent_events, req.after)
            .await?;
        let app_state = load_app_state(&mut transaction, &self.authority, self.limits).await?;
        let user_state = load_user_state(&mut transaction, &self.authority, self.limits).await?;
        self.commit_current(transaction).await?;
        let (session_state, updated_at) = session_row;
        Ok(Box::new(StoredSession {
            app_name: req.app_name,
            user_id: req.user_id,
            session_id: req.session_id,
            state: merge_states(&app_state, &user_state, &session_state),
            events,
            updated_at,
        }))
    }

    async fn load_session_row(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
    ) -> Result<(HashMap<String, Value>, DateTime<Utc>), PostgresSessionError> {
        let row = sqlx::query(
            r"
SELECT state, updated_at
FROM elitea_runtime.agent_sessions
WHERE tenant_id = $1
  AND resource_project_id = $2
  AND projection_project_id = $3
  AND capability_id = $4
  AND session_family = $5
  AND definition_digest = $6
  AND thread_id = $7
  AND app_name = $8
  AND user_id = $9
  AND session_id = $10
            ",
        )
        .bind(&self.authority.tenant_id)
        .bind(self.authority.resource_project_id.as_uuid())
        .bind(self.authority.projection_project_id.as_uuid())
        .bind(self.authority.capability_id)
        .bind(SESSION_FAMILY)
        .bind(self.authority.definition_digest.as_slice())
        .bind(&self.authority.thread_id)
        .bind(&self.authority.app_name)
        .bind(&self.authority.user_id)
        .bind(&self.authority.session_id)
        .fetch_optional(&mut **transaction)
        .await
        .map_err(storage_error)?
        .ok_or(PostgresSessionError::InvalidScope)?;
        let state = decode_state(
            &row.try_get::<String, _>("state").map_err(storage_error)?,
            self.limits,
        )?;
        let updated_at = row
            .try_get::<DateTime<Utc>, _>("updated_at")
            .map_err(storage_error)?;
        Ok((state, updated_at))
    }

    async fn load_events(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        num_recent_events: Option<usize>,
        after: Option<DateTime<Utc>>,
    ) -> Result<Vec<Event>, PostgresSessionError> {
        let requested = num_recent_events.unwrap_or(self.limits.max_events);
        let fetch_limit = requested
            .checked_add(usize::from(num_recent_events.is_none()))
            .ok_or(PostgresSessionError::ResourceExhausted)?;
        let fetch_limit =
            i64::try_from(fetch_limit).map_err(|_| PostgresSessionError::ResourceExhausted)?;
        let rows = sqlx::query(sqlx::AssertSqlSafe(load_events_sql()))
            .bind(&self.authority.tenant_id)
            .bind(self.authority.resource_project_id.as_uuid())
            .bind(self.authority.projection_project_id.as_uuid())
            .bind(self.authority.capability_id)
            .bind(SESSION_FAMILY)
            .bind(self.authority.definition_digest.as_slice())
            .bind(&self.authority.thread_id)
            .bind(&self.authority.app_name)
            .bind(&self.authority.user_id)
            .bind(&self.authority.session_id)
            .bind(Option::<&str>::None)
            .bind(false)
            .bind(fetch_limit)
            .fetch_all(&mut **transaction)
            .await
            .map_err(storage_error)?;
        if num_recent_events.is_none() && rows.len() > self.limits.max_events {
            return Err(PostgresSessionError::ResourceExhausted);
        }
        let mut events = Vec::with_capacity(rows.len().min(requested));
        for row in rows.into_iter().take(requested).rev() {
            let event = self.decode_stored_event(&row)?;
            if after.is_none_or(|after| event.timestamp >= after) {
                events.push(event);
            }
        }
        Ok(events)
    }

    /// Decode a stored event row and check its relational timestamp.
    fn decode_stored_event(
        &self,
        row: &sqlx::postgres::PgRow,
    ) -> Result<Event, PostgresSessionError> {
        let payload = row
            .try_get::<String, _>("event_payload")
            .map_err(storage_error)?;
        let timestamp = row
            .try_get::<DateTime<Utc>, _>("event_timestamp")
            .map_err(storage_error)?;
        let event = decode_event(&payload, self.limits)?;
        // PostgreSQL TIMESTAMPTZ stores microseconds while the canonical
        // event payload retains ADK's full nanosecond timestamp. Compare
        // the relational audit column at PostgreSQL precision without
        // discarding the exact timestamp returned from the payload.
        if postgres_timestamp(event.timestamp)? != timestamp {
            return Err(PostgresSessionError::CorruptStoredState);
        }
        Ok(event)
    }

    fn classified_event(
        &self,
        row: &sqlx::postgres::PgRow,
    ) -> Result<ClassifiedEvent, PostgresSessionError> {
        Ok(ClassifiedEvent {
            ordinal: row.try_get("event_ordinal").map_err(storage_error)?,
            event: self.decode_stored_event(row)?,
            payload_bytes: usize::try_from(
                row.try_get::<i64, _>("payload_bytes")
                    .map_err(storage_error)?,
            )
            .map_err(|_| PostgresSessionError::CorruptStoredState)?,
            recovery_marker: row.try_get("recovery_marker").map_err(storage_error)?,
            branch: row.try_get("branch").map_err(storage_error)?,
            snapshot_agent: row.try_get("snapshot_agent").map_err(storage_error)?,
            has_control: row.try_get("has_control").map_err(storage_error)?,
            author: row.try_get("author").map_err(storage_error)?,
        })
    }

    /// FU-287: the committed rows appended after `after`, with the head.
    ///
    /// One short transaction under the shared writer lock, so the rows are an
    /// exact prefix: ordinals `after + 1 .. head`. The rows are every new row,
    /// active or not, each with the classification the full read computes. A
    /// tail of more than `max_events` rows, or of more than
    /// `max_retained_event_bytes` payload bytes, is not decoded: the result is
    /// `too_large` and the caller reads in full. The lock is released at the
    /// commit, before the caller does any other work.
    pub(crate) async fn events_since(
        &self,
        span: &tracing::Span,
        after: i64,
    ) -> adk_rust::Result<EventTail> {
        let result = self
            .driven(span, move |writer| async move {
                writer.read_events_since(after).await
            })
            .await?;
        record_session_result(span, &result);
        result.map_err(session_read_error)
    }

    async fn read_events_since(&self, after: i64) -> Result<EventTail, PostgresSessionError> {
        let mut transaction = begin_bounded(&self.pool, self.limits).await?;
        let head = self.lock_current_writer(&mut transaction, false).await?;
        let mut rows = Vec::new();
        let mut too_large = false;
        if head - 1 > after {
            let gap = head - 1 - after;
            if usize::try_from(gap).map_or(true, |gap| gap > self.limits.max_events) {
                too_large = true;
            } else {
                let stored = sqlx::query(sqlx::AssertSqlSafe(events_since_sql()))
                    .bind(&self.authority.tenant_id)
                    .bind(self.authority.resource_project_id.as_uuid())
                    .bind(self.authority.projection_project_id.as_uuid())
                    .bind(self.authority.capability_id)
                    .bind(SESSION_FAMILY)
                    .bind(self.authority.definition_digest.as_slice())
                    .bind(&self.authority.thread_id)
                    .bind(&self.authority.app_name)
                    .bind(&self.authority.user_id)
                    .bind(&self.authority.session_id)
                    .bind(after)
                    .bind(gap)
                    .bind(i64::try_from(self.limits.max_retained_event_bytes).unwrap_or(i64::MAX))
                    .fetch_all(&mut *transaction)
                    .await
                    .map_err(storage_error)?;
                too_large = self.passes_byte_bound(&stored)?;
                if !too_large {
                    rows.reserve(stored.len());
                    for row in &stored {
                        rows.push(self.classified_event(row)?);
                    }
                }
            }
        }
        self.commit_current(transaction).await?;
        Ok(EventTail {
            head,
            rows,
            too_large,
        })
    }

    /// Whether the rows' payload bytes pass the retained-byte bound, from the
    /// stored sizes alone (the payloads of such rows were not returned).
    fn passes_byte_bound(
        &self,
        rows: &[sqlx::postgres::PgRow],
    ) -> Result<bool, PostgresSessionError> {
        let mut total = 0_usize;
        for row in rows {
            let bytes = usize::try_from(
                row.try_get::<i64, _>("payload_bytes")
                    .map_err(storage_error)?,
            )
            .map_err(|_| PostgresSessionError::CorruptStoredState)?;
            total = total.saturating_add(bytes);
        }
        Ok(total > self.limits.max_retained_event_bytes)
    }

    /// #3692: which of `ids` this session stores, active or not. A read
    /// returns the active view only, which leaves out the events a history
    /// snapshot superseded; an append checks the id against every stored row.
    /// A caller that appends events under deterministic ids asks here first,
    /// so an event the active view hides is not appended a second time.
    pub(crate) async fn stored_event_ids(
        &self,
        ids: Vec<String>,
    ) -> adk_rust::Result<BTreeSet<String>> {
        if ids.is_empty() {
            return Ok(BTreeSet::new());
        }
        let span = session_operation_span("stored_event_ids");
        let result = self
            .driven(&span, move |writer| async move {
                writer.read_stored_event_ids(ids).await
            })
            .await?;
        record_session_result(&span, &result);
        result.map_err(session_read_error)
    }

    /// Asked in chunks of at most `max_events` ids, all in one transaction,
    /// so a long history is looked up whole: the cap stays on what is
    /// appended, where its own error names it.
    async fn read_stored_event_ids(
        &self,
        ids: Vec<String>,
    ) -> Result<BTreeSet<String>, PostgresSessionError> {
        let mut transaction = begin_bounded(&self.pool, self.limits).await?;
        self.lock_current_writer(&mut transaction, false).await?;
        let mut stored = BTreeSet::new();
        for chunk in ids.chunks(self.limits.max_events.max(1)) {
            let rows = sqlx::query_scalar::<_, String>(
                r"
SELECT event_id
FROM elitea_runtime.agent_session_events
WHERE tenant_id = $1
  AND resource_project_id = $2
  AND projection_project_id = $3
  AND capability_id = $4
  AND session_family = $5
  AND definition_digest = $6
  AND thread_id = $7
  AND app_name = $8
  AND user_id = $9
  AND session_id = $10
  AND event_id = ANY($11)
                ",
            )
            .bind(&self.authority.tenant_id)
            .bind(self.authority.resource_project_id.as_uuid())
            .bind(self.authority.projection_project_id.as_uuid())
            .bind(self.authority.capability_id)
            .bind(SESSION_FAMILY)
            .bind(self.authority.definition_digest.as_slice())
            .bind(&self.authority.thread_id)
            .bind(&self.authority.app_name)
            .bind(&self.authority.user_id)
            .bind(&self.authority.session_id)
            .bind(chunk)
            .fetch_all(&mut *transaction)
            .await
            .map_err(storage_error)?;
            stored.extend(rows);
        }
        self.commit_current(transaction).await?;
        Ok(stored)
    }

    /// FU-287: the active view with its classification, the head, and the
    /// session-state value under `state_key`, all from one transaction. It
    /// bounds and orders the rows as the full read does.
    pub(crate) async fn seed_active(
        &self,
        span: &tracing::Span,
        state_key: &'static str,
    ) -> adk_rust::Result<ActiveSeed> {
        let result = self
            .driven(span, move |writer| async move {
                writer.read_active_seed(state_key).await
            })
            .await?;
        record_session_result(span, &result);
        result.map_err(session_read_error)
    }

    async fn read_active_seed(
        &self,
        state_key: &'static str,
    ) -> Result<ActiveSeed, PostgresSessionError> {
        let fetch_limit = i64::try_from(self.limits.max_events + 1)
            .map_err(|_| PostgresSessionError::ResourceExhausted)?;
        let mut transaction = begin_bounded(&self.pool, self.limits).await?;
        let head = self.lock_current_writer(&mut transaction, false).await?;
        let (mut state, _) = self.load_session_row(&mut transaction).await?;
        let stored = sqlx::query(sqlx::AssertSqlSafe(active_seed_sql()))
            .bind(&self.authority.tenant_id)
            .bind(self.authority.resource_project_id.as_uuid())
            .bind(self.authority.projection_project_id.as_uuid())
            .bind(self.authority.capability_id)
            .bind(SESSION_FAMILY)
            .bind(self.authority.definition_digest.as_slice())
            .bind(&self.authority.thread_id)
            .bind(&self.authority.app_name)
            .bind(&self.authority.user_id)
            .bind(&self.authority.session_id)
            .bind(Option::<&str>::None)
            .bind(false)
            .bind(fetch_limit)
            .bind(i64::try_from(self.limits.max_retained_event_bytes).unwrap_or(i64::MAX))
            .fetch_all(&mut *transaction)
            .await
            .map_err(storage_error)?;
        self.commit_current(transaction).await?;
        if stored.len() > self.limits.max_events {
            return Err(PostgresSessionError::ResourceExhausted);
        }
        if self.passes_byte_bound(&stored)? {
            return Ok(ActiveSeed {
                head,
                rows: Vec::new(),
                state_value: None,
                too_large: true,
            });
        }
        let mut rows = Vec::with_capacity(stored.len());
        for row in stored.iter().rev() {
            rows.push(self.classified_event(row)?);
        }
        Ok(ActiveSeed {
            head,
            rows,
            state_value: state.remove(state_key),
            too_large: false,
        })
    }

    /// Test-only: the stored size of an event, as the capacity check counts it.
    #[cfg(test)]
    pub(crate) fn encoded_event_len(&self, event: &Event) -> usize {
        encode_event(event, self.limits).map_or(0, |encoded| encoded.len())
    }

    /// Test-only: the capacity decision for `candidate` under `limits`, in a
    /// transaction which is rolled back. Nothing is written.
    #[cfg(test)]
    pub(crate) async fn capacity_decision(
        &self,
        candidate: &Event,
        limits: SessionLimits,
    ) -> Result<(), PostgresSessionError> {
        let mut writer = self.owned();
        writer.limits = limits;
        let encoded = encode_event(candidate, writer.limits)?;
        let mut transaction = begin_bounded(&writer.pool, writer.limits).await?;
        let next_ordinal = writer.lock_current_writer(&mut transaction, false).await?;
        let decision = writer
            .ensure_event_capacity(&mut transaction, encoded.len(), candidate, next_ordinal)
            .await;
        transaction.rollback().await.map_err(storage_error)?;
        decision
    }

    /// Test-only: [`Self::capacity_decision`] as a worker that keeps the
    /// counters (`true`) or one that predates them (`false`) decides it, and
    /// the number of event rows the decision read.
    #[cfg(test)]
    pub(crate) async fn capacity_decision_reading(
        &self,
        candidate: &Event,
        limits: SessionLimits,
        counters: bool,
    ) -> (Result<(), PostgresSessionError>, i64) {
        let mut writer = self.owned();
        writer.limits = limits;
        writer.counters = counters;
        let measured: Result<(Result<(), PostgresSessionError>, i64), PostgresSessionError> =
            async {
                let encoded = encode_event(candidate, writer.limits)?;
                let mut transaction = begin_bounded(&writer.pool, writer.limits).await?;
                let next_ordinal = writer.lock_current_writer(&mut transaction, false).await?;
                let before = event_rows_read(&mut transaction).await?;
                let decision = writer
                    .ensure_event_capacity(&mut transaction, encoded.len(), candidate, next_ordinal)
                    .await;
                let after = event_rows_read(&mut transaction).await?;
                transaction.rollback().await.map_err(storage_error)?;
                Ok((decision, after - before))
            }
            .await;
        measured.expect("measure the capacity decision")
    }

    /// The database this service's pool is connected to, for tests which tell
    /// concurrent runs apart.
    #[cfg(test)]
    pub(crate) fn database_name(&self) -> Option<String> {
        self.pool
            .connect_options()
            .get_database()
            .map(str::to_owned)
    }

    /// The bounds this service enforces on a session read.
    pub(crate) const fn limits(&self) -> SessionLimits {
        self.limits
    }

    /// Whether this exact event is already stored: `Ok(true)` for an idempotent re-append,
    /// `EventConflict` when the id is taken by a different event, `Ok(false)` when it is new.
    async fn is_already_stored(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        event: &Event,
        encoded_event: &str,
        digest: &[u8; 32],
    ) -> Result<bool, PostgresSessionError> {
        // A stored row with a digest is compared by it (SHA-256 of the payload:
        // equal digests are equal payloads), so the payload of up to 2 MiB is
        // not read; a row without one (an earlier worker wrote it) is compared
        // by its payload, as before.
        let exact_existing = sqlx::query_scalar::<_, bool>(if self.counters {
            DIGEST_EXISTING_EVENT_SQL
        } else {
            EXACT_EXISTING_EVENT_SQL
        })
        .bind(&self.authority.tenant_id)
        .bind(self.authority.resource_project_id.as_uuid())
        .bind(self.authority.projection_project_id.as_uuid())
        .bind(self.authority.capability_id)
        .bind(SESSION_FAMILY)
        .bind(self.authority.definition_digest.as_slice())
        .bind(&self.authority.thread_id)
        .bind(&self.authority.app_name)
        .bind(&self.authority.user_id)
        .bind(&self.authority.session_id)
        .bind(encoded_event)
        .bind(event.timestamp)
        .bind(&event.id)
        .bind(digest.as_slice())
        .fetch_optional(&mut **transaction)
        .await
        .map_err(storage_error)?;
        match exact_existing {
            Some(true) => Ok(true),
            Some(false) => {
                if self.is_stored_replay(transaction, event).await? {
                    return Ok(true);
                }
                Err(PostgresSessionError::EventConflict)
            }
            None => Ok(false),
        }
    }

    async fn append(
        &self,
        identity: &adk_rust::AdkIdentity,
        mut event: Event,
    ) -> Result<(), PostgresSessionError> {
        self.require_identity(
            identity.app_name.as_ref(),
            identity.user_id.as_ref(),
            identity.session_id.as_ref(),
        )?;
        if !bounded(&event.id, MAX_IDENTITY_BYTES)
            || !bounded(&event.invocation_id, MAX_IDENTITY_BYTES)
            || !bounded(&event.author, MAX_IDENTITY_BYTES)
            || event.branch.len() > MAX_IDENTITY_BYTES
        {
            return Err(PostgresSessionError::InvalidScope);
        }
        event
            .actions
            .state_delta
            .retain(|key, _| !key.starts_with(adk_rust::session::KEY_PREFIX_TEMP));
        let encoded_event = encode_event(&event, self.limits)?;
        let (app_delta, user_delta, session_delta) =
            extract_state_deltas(&event.actions.state_delta);
        validate_state(&app_delta, self.limits)?;
        validate_state(&user_delta, self.limits)?;
        validate_state(&session_delta, self.limits)?;

        let mut transaction = begin_bounded(&self.pool, self.limits).await?;
        let next_ordinal = self.lock_current_writer(&mut transaction, true).await?;
        let digest = counters::payload_digest(&encoded_event);
        if self
            .is_already_stored(&mut transaction, &event, &encoded_event, &digest)
            .await?
        {
            self.commit_current(transaction).await?;
            return Ok(());
        }

        self.ensure_event_capacity(&mut transaction, encoded_event.len(), &event, next_ordinal)
            .await?;
        let now = event.timestamp;
        upsert_app_state(
            &mut transaction,
            &self.authority,
            &app_delta,
            now,
            self.limits,
        )
        .await?;
        upsert_user_state(
            &mut transaction,
            &self.authority,
            &user_delta,
            now,
            self.limits,
        )
        .await?;
        self.merge_session_state(&mut transaction, &session_delta, now)
            .await?;
        let ordinal = self
            .allocate_event_ordinal(&mut transaction, encoded_event.len())
            .await?;
        insert_event(
            &mut transaction,
            &self.authority,
            &event,
            &encoded_event,
            ordinal,
            self.counters.then_some(&digest),
        )
        .await?;
        self.commit_current(transaction).await?;
        Ok(())
    }

    async fn ensure_event_capacity(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        candidate_bytes: usize,
        candidate: &Event,
        next_ordinal: i64,
    ) -> Result<(), PostgresSessionError> {
        // Fast path (FU-287): the active events are a subset of the stored
        // ones, so stored totals within the caps prove the active ones are.
        // The totals are the writer row's counters while they are exact
        // (ADR-0074 S2b, `counters`): one row, whatever the length of the
        // session. Otherwise they are counted from two integer columns per
        // stored row, never parsing a payload. Only a session near a cap pays
        // the full classification below, which applies the retirement rules
        // exactly.
        #[cfg(test)]
        let fast_path = !capacity_fast_path_disabled();
        #[cfg(not(test))]
        let fast_path = true;
        if fast_path {
            let fits = if self.counters {
                self.totals_admit(transaction, candidate_bytes, next_ordinal)
                    .await?
            } else {
                let (stored_events, stored_bytes) = self.stored_totals(transaction).await?;
                self.totals_fit(stored_events, stored_bytes, candidate_bytes)
            };
            if fits {
                return Ok(());
            }
        }
        let query = format!(
            "{} SELECT count(*), COALESCE(sum(payload_bytes), 0)::bigint FROM active_events \
             WHERE NOT ($13 AND recovery_marker AND branch = $14 \
               AND ($11::text IS NOT NULL AND NOT has_branches \
                    OR latest_snapshot IS NULL OR event_ordinal <> latest_snapshot))",
            active_events_sql()
        );
        let (count, bytes) = sqlx::query_as::<_, (i64, i64)>(sqlx::AssertSqlSafe(&*query))
            .bind(&self.authority.tenant_id)
            .bind(self.authority.resource_project_id.as_uuid())
            .bind(self.authority.projection_project_id.as_uuid())
            .bind(self.authority.capability_id)
            .bind(SESSION_FAMILY)
            .bind(self.authority.definition_digest.as_slice())
            .bind(&self.authority.thread_id)
            .bind(&self.authority.app_name)
            .bind(&self.authority.user_id)
            .bind(&self.authority.session_id)
            .bind(history_snapshot_agent(candidate))
            .bind(!candidate.branch.is_empty())
            .bind(is_recovery_marker(candidate))
            .bind(&candidate.branch)
            .fetch_one(&mut **transaction)
            .await
            .map_err(storage_error)?;
        let count = usize::try_from(count).map_err(|_| PostgresSessionError::CorruptStoredState)?;
        let retained = usize::try_from(bytes)
            .ok()
            .and_then(|bytes| bytes.checked_add(candidate_bytes))
            .ok_or(PostgresSessionError::ResourceExhausted)?;
        if count >= self.limits.max_events || retained > self.limits.max_retained_event_bytes {
            return Err(PostgresSessionError::ResourceExhausted);
        }
        Ok(())
    }

    async fn allocate_event_ordinal(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        payload_bytes: usize,
    ) -> Result<i64, PostgresSessionError> {
        // With the counters, the event is counted in the same statement, but
        // only while the counters are exact for this ordinal (`counters`): a
        // counter that stands behind stays behind until a write counts again.
        let sql = if self.counters {
            ALLOCATE_COUNTED_ORDINAL_SQL
        } else {
            ALLOCATE_ORDINAL_SQL
        };
        let mut allocation = sqlx::query_scalar::<_, i64>(sql)
            .bind(&self.authority.tenant_id)
            .bind(self.authority.resource_project_id.as_uuid())
            .bind(self.authority.projection_project_id.as_uuid())
            .bind(self.authority.capability_id)
            .bind(SESSION_FAMILY)
            .bind(self.authority.definition_digest.as_slice())
            .bind(&self.authority.thread_id)
            .bind(&self.authority.app_name)
            .bind(&self.authority.user_id)
            .bind(&self.authority.session_id);
        if self.counters {
            allocation = allocation.bind(
                i64::try_from(payload_bytes)
                    .map_err(|_| PostgresSessionError::ResourceExhausted)?,
            );
        }
        allocation
            .fetch_optional(&mut **transaction)
            .await
            .map_err(storage_error)?
            .ok_or(PostgresSessionError::ResourceExhausted)
    }

    async fn merge_session_state(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        delta: &HashMap<String, Value>,
        updated_at: DateTime<Utc>,
    ) -> Result<(), PostgresSessionError> {
        // An event without a session-state change (a user message, a model
        // answer, a recovery marker) has nothing to merge: no `FOR UPDATE`
        // read and no write of the session row. The event insert that follows
        // still needs the session to exist (its foreign key), and the writer
        // row lock the caller holds still fences the write.
        if delta.is_empty() {
            return Ok(());
        }
        let row = sqlx::query(
            r"
SELECT state
FROM elitea_runtime.agent_sessions
WHERE tenant_id = $1
  AND resource_project_id = $2
  AND projection_project_id = $3
  AND capability_id = $4
  AND session_family = $5
  AND definition_digest = $6
  AND thread_id = $7
  AND app_name = $8
  AND user_id = $9
  AND session_id = $10
FOR UPDATE
            ",
        )
        .bind(&self.authority.tenant_id)
        .bind(self.authority.resource_project_id.as_uuid())
        .bind(self.authority.projection_project_id.as_uuid())
        .bind(self.authority.capability_id)
        .bind(SESSION_FAMILY)
        .bind(self.authority.definition_digest.as_slice())
        .bind(&self.authority.thread_id)
        .bind(&self.authority.app_name)
        .bind(&self.authority.user_id)
        .bind(&self.authority.session_id)
        .fetch_optional(&mut **transaction)
        .await
        .map_err(storage_error)?
        .ok_or(PostgresSessionError::InvalidScope)?;
        let mut state = decode_state(
            &row.try_get::<String, _>("state").map_err(storage_error)?,
            self.limits,
        )?;
        state.extend(delta.clone());
        let state = encode_state(&state, self.limits)?;
        sqlx::query(
            r"
UPDATE elitea_runtime.agent_sessions
SET state = $11, updated_at = $12
WHERE tenant_id = $1
  AND resource_project_id = $2
  AND projection_project_id = $3
  AND capability_id = $4
  AND session_family = $5
  AND definition_digest = $6
  AND thread_id = $7
  AND app_name = $8
  AND user_id = $9
  AND session_id = $10
            ",
        )
        .bind(&self.authority.tenant_id)
        .bind(self.authority.resource_project_id.as_uuid())
        .bind(self.authority.projection_project_id.as_uuid())
        .bind(self.authority.capability_id)
        .bind(SESSION_FAMILY)
        .bind(self.authority.definition_digest.as_slice())
        .bind(&self.authority.thread_id)
        .bind(&self.authority.app_name)
        .bind(&self.authority.user_id)
        .bind(&self.authority.session_id)
        .bind(&state)
        .bind(updated_at)
        .execute(&mut **transaction)
        .await
        .map_err(storage_error)?;
        Ok(())
    }

    /// The session delete, under the current writer.
    async fn delete_session(&self, req: DeleteRequest) -> adk_rust::Result<()> {
        req.try_identity()?;
        self.require_identity(&req.app_name, &req.user_id, &req.session_id)
            .map_err(PostgresSessionError::into_adk)?;
        let mut transaction = begin_bounded(&self.pool, self.limits)
            .await
            .map_err(PostgresSessionError::into_adk)?;
        self.lock_current_writer(&mut transaction, true)
            .await
            .map_err(PostgresSessionError::into_adk)?;
        sqlx::query(
            r"
DELETE FROM elitea_runtime.agent_sessions
WHERE tenant_id = $1
  AND resource_project_id = $2
  AND projection_project_id = $3
  AND capability_id = $4
  AND session_family = $5
  AND definition_digest = $6
  AND thread_id = $7
  AND app_name = $8
  AND user_id = $9
  AND session_id = $10
            ",
        )
        .bind(&self.authority.tenant_id)
        .bind(self.authority.resource_project_id.as_uuid())
        .bind(self.authority.projection_project_id.as_uuid())
        .bind(self.authority.capability_id)
        .bind(SESSION_FAMILY)
        .bind(self.authority.definition_digest.as_slice())
        .bind(&self.authority.thread_id)
        .bind(&self.authority.app_name)
        .bind(&self.authority.user_id)
        .bind(&self.authority.session_id)
        .execute(&mut *transaction)
        .await
        .map_err(storage_error)
        .map_err(PostgresSessionError::into_adk)?;
        if self.counters {
            // The events went with the session (the foreign key cascades).
            self.reset_counters(&mut transaction)
                .await
                .map_err(PostgresSessionError::into_adk)?;
        }
        self.commit_current(transaction)
            .await
            .map_err(PostgresSessionError::into_adk)?;
        Ok(())
    }
}

#[async_trait]
impl SessionService for PostgresSessionService {
    async fn create(&self, req: CreateRequest) -> adk_rust::Result<Box<dyn Session>> {
        let span = session_operation_span("create");
        let result = self
            .driven(
                &span,
                |writer| async move { writer.create_session(req).await },
            )
            .await?;
        record_session_result(&span, &result);
        result.map_err(PostgresSessionError::into_adk)
    }

    async fn get(&self, req: GetRequest) -> adk_rust::Result<Box<dyn Session>> {
        let span = session_operation_span("get");
        let result = self
            .driven(&span, |writer| async move { writer.get_session(req).await })
            .await?;
        record_session_result(&span, &result);
        result.map_err(session_read_error)
    }

    async fn list(&self, req: ListRequest) -> adk_rust::Result<Vec<Box<dyn Session>>> {
        req.try_app_name()?;
        req.try_user_id()?;
        self.require_app_user(&req.app_name, &req.user_id)
            .map_err(PostgresSessionError::into_adk)?;
        let limit = req.limit.unwrap_or(1);
        if limit > self.limits.max_events {
            return Err(PostgresSessionError::ResourceExhausted.into_adk());
        }
        if limit == 0 || req.offset.unwrap_or(0) > 0 {
            return Ok(Vec::new());
        }
        let get = GetRequest {
            app_name: req.app_name,
            user_id: req.user_id,
            session_id: self.authority.session_id.clone(),
            num_recent_events: Some(0),
            after: None,
        };
        let span = session_operation_span("list");
        match self
            .driven(&span, |writer| async move { writer.get_session(get).await })
            .await?
        {
            Ok(session) => Ok(vec![session]),
            Err(PostgresSessionError::InvalidScope) => Ok(Vec::new()),
            Err(error) => Err(error.into_adk()),
        }
    }

    async fn delete(&self, req: DeleteRequest) -> adk_rust::Result<()> {
        let span = session_operation_span("delete");
        self.driven(&span, |writer| async move {
            Ok(writer.delete_session(req).await)
        })
        .await?
        .unwrap_or_else(|error: PostgresSessionError| Err(error.into_adk()))
    }

    async fn append_event(&self, session_id: &str, event: Event) -> adk_rust::Result<()> {
        self.require_identity(
            &self.authority.app_name,
            &self.authority.user_id,
            session_id,
        )
        .map_err(PostgresSessionError::into_adk)?;
        let identity = adk_rust::AdkIdentity::new(
            adk_rust::AppName::try_from(self.authority.app_name.as_str())?,
            adk_rust::UserId::try_from(self.authority.user_id.as_str())?,
            adk_rust::SessionId::try_from(self.authority.session_id.as_str())?,
        );
        let span = session_operation_span("append_event");
        let result = self
            .driven(&span, |writer| async move {
                writer.append(&identity, event).await
            })
            .await?;
        record_session_result(&span, &result);
        result.map_err(PostgresSessionError::into_adk)
    }

    async fn append_event_for_identity(&self, req: AppendEventRequest) -> adk_rust::Result<()> {
        let span = session_operation_span("append_event");
        let result = self
            .driven(&span, |writer| async move {
                writer.append(&req.identity, req.event).await
            })
            .await?;
        record_session_result(&span, &result);
        result.map_err(PostgresSessionError::into_adk)
    }

    async fn health_check(&self) -> adk_rust::Result<()> {
        let span = session_operation_span("health_check");
        self.driven(&span, |writer| async move {
            let mut transaction = begin_bounded(&writer.pool, writer.limits).await?;
            writer.lock_current_writer(&mut transaction, false).await?;
            writer.commit_current(transaction).await
        })
        .await?
        .map_err(PostgresSessionError::into_adk)
    }
}

/// A read of a session which does not exist is `session.not_found`.
pub(crate) fn session_read_error(error: PostgresSessionError) -> AdkError {
    match error {
        PostgresSessionError::InvalidScope => AdkError::new(
            ErrorComponent::Session,
            ErrorCategory::NotFound,
            "session.not_found",
            "the durable session was not found",
        ),
        other => other.into_adk(),
    }
}

/// The span of one root-session refresh (FU-287): `rows_read` and `fallback`
/// are recorded by the caller; the session reads inside it record the outcome.
pub(crate) fn refresh_span() -> tracing::Span {
    tracing::info_span!(
        "agent.session.persist",
        backend = "postgres",
        operation = "refresh",
        outcome = tracing::field::Empty,
        error_code = tracing::field::Empty,
        retryable = tracing::field::Empty,
        rows_read = tracing::field::Empty,
        fallback = tracing::field::Empty,
    )
}

fn session_operation_span(operation: &'static str) -> tracing::Span {
    tracing::info_span!(
        "agent.session.persist",
        backend = "postgres",
        operation,
        outcome = tracing::field::Empty,
        error_code = tracing::field::Empty,
        retryable = tracing::field::Empty,
    )
}

fn record_session_result<T>(span: &tracing::Span, result: &Result<T, PostgresSessionError>) {
    match result {
        Ok(_) => {
            span.record("outcome", "succeeded");
        }
        Err(error) => {
            span.record("outcome", "failed");
            span.record("error_code", error.code());
            span.record(
                "retryable",
                matches!(error, PostgresSessionError::StorageUnavailable { .. }),
            );
        }
    }
}

async fn activate_writer_row(
    transaction: &mut Transaction<'_, Postgres>,
    authority: &SessionWriterAuthority,
    claimed_at: DateTime<Utc>,
) -> Result<Option<String>, PostgresSessionError> {
    sqlx::query_scalar::<_, String>(
        r"
INSERT INTO elitea_runtime.agent_session_writers AS writer (
    tenant_id, resource_project_id, projection_project_id, capability_id,
    session_family, definition_digest, thread_id, app_name, user_id,
    session_id, writer_claim_id, writer_execution_id, writer_generation,
    writer_claim_attempt, writer_lease_epoch, writer_claimed_at
)
VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16
)
ON CONFLICT (
    tenant_id, resource_project_id, projection_project_id, capability_id,
    session_family, definition_digest, thread_id, app_name, user_id, session_id
)
DO UPDATE SET
    writer_claim_id = EXCLUDED.writer_claim_id,
    writer_execution_id = EXCLUDED.writer_execution_id,
    writer_generation = EXCLUDED.writer_generation,
    writer_claim_attempt = EXCLUDED.writer_claim_attempt,
    writer_lease_epoch = EXCLUDED.writer_lease_epoch,
    writer_claimed_at = EXCLUDED.writer_claimed_at,
    activated_at = clock_timestamp()
WHERE writer.writer_claim_id = EXCLUDED.writer_claim_id
   OR writer.writer_claimed_at < EXCLUDED.writer_claimed_at
RETURNING writer_claim_id
        ",
    )
    .bind(&authority.tenant_id)
    .bind(authority.resource_project_id.as_uuid())
    .bind(authority.projection_project_id.as_uuid())
    .bind(authority.capability_id)
    .bind(SESSION_FAMILY)
    .bind(authority.definition_digest.as_slice())
    .bind(&authority.thread_id)
    .bind(&authority.app_name)
    .bind(&authority.user_id)
    .bind(&authority.session_id)
    .bind(&authority.claim_id)
    .bind(&authority.execution_id)
    .bind(authority.generation)
    .bind(authority.claim_attempt)
    .bind(authority.lease_epoch)
    .bind(claimed_at)
    .fetch_optional(&mut **transaction)
    .await
    .map_err(storage_error)
}

async fn insert_event(
    transaction: &mut Transaction<'_, Postgres>,
    authority: &SessionWriterAuthority,
    event: &Event,
    encoded_event: &str,
    ordinal: i64,
    digest: Option<&[u8; 32]>,
) -> Result<(), PostgresSessionError> {
    // The digest column exists from agentstate migration 0022; without it the
    // statement is the one of the earlier releases.
    let insert = sqlx::query(if digest.is_some() {
        INSERT_EVENT_WITH_DIGEST_SQL
    } else {
        INSERT_EVENT_SQL
    })
    .bind(&authority.tenant_id)
    .bind(authority.resource_project_id.as_uuid())
    .bind(authority.projection_project_id.as_uuid())
    .bind(authority.capability_id)
    .bind(SESSION_FAMILY)
    .bind(authority.definition_digest.as_slice())
    .bind(&authority.thread_id)
    .bind(&authority.app_name)
    .bind(&authority.user_id)
    .bind(&authority.session_id)
    .bind(&event.id)
    .bind(ordinal)
    .bind(event.timestamp)
    .bind(encoded_event)
    .bind(&authority.claim_id)
    .bind(&authority.execution_id)
    .bind(authority.generation)
    .bind(authority.claim_attempt)
    .bind(authority.lease_epoch);
    let insert = match digest {
        Some(digest) => insert.bind(digest.as_slice()),
        None => insert,
    };
    insert
        .execute(&mut **transaction)
        .await
        .map_err(|error| match &error {
            // The session row is gone: the refusal the merge of a state change
            // gives for the same case (`merge_session_state`), which an event
            // without a state change no longer reaches.
            sqlx::Error::Database(database) if database.code().as_deref() == Some("23503") => {
                PostgresSessionError::InvalidScope
            }
            _ => storage_error(error),
        })?;
    Ok(())
}

async fn upsert_app_state(
    transaction: &mut Transaction<'_, Postgres>,
    authority: &SessionWriterAuthority,
    delta: &HashMap<String, Value>,
    updated_at: DateTime<Utc>,
    limits: SessionLimits,
) -> Result<(), PostgresSessionError> {
    let limits = SessionLimits {
        max_state_bytes: limits.max_state_bytes.min(MAX_SHARED_STATE_BYTES),
        ..limits
    };
    if delta.is_empty() {
        return Ok(());
    }
    let current = sqlx::query_scalar::<_, String>(
        r"
SELECT state
FROM elitea_runtime.agent_session_app_states
WHERE tenant_id = $1
  AND resource_project_id = $2
  AND projection_project_id = $3
  AND capability_id = $4
  AND session_family = $5
  AND definition_digest = $6
  AND app_name = $7
FOR UPDATE
        ",
    )
    .bind(&authority.tenant_id)
    .bind(authority.resource_project_id.as_uuid())
    .bind(authority.projection_project_id.as_uuid())
    .bind(authority.capability_id)
    .bind(SESSION_FAMILY)
    .bind(authority.definition_digest.as_slice())
    .bind(&authority.app_name)
    .fetch_optional(&mut **transaction)
    .await
    .map_err(storage_error)?;
    let mut state = current
        .as_deref()
        .map(|value| decode_state(value, limits))
        .transpose()?
        .unwrap_or_default();
    state.extend(delta.clone());
    let state = encode_state(&state, limits)?;
    sqlx::query(
        r"
INSERT INTO elitea_runtime.agent_session_app_states (
    tenant_id, resource_project_id, projection_project_id, capability_id,
    session_family, definition_digest, app_name, state, updated_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (
    tenant_id, resource_project_id, projection_project_id, capability_id,
    session_family, definition_digest, app_name
)
DO UPDATE SET state = EXCLUDED.state, updated_at = EXCLUDED.updated_at
        ",
    )
    .bind(&authority.tenant_id)
    .bind(authority.resource_project_id.as_uuid())
    .bind(authority.projection_project_id.as_uuid())
    .bind(authority.capability_id)
    .bind(SESSION_FAMILY)
    .bind(authority.definition_digest.as_slice())
    .bind(&authority.app_name)
    .bind(&state)
    .bind(updated_at)
    .execute(&mut **transaction)
    .await
    .map_err(storage_error)?;
    Ok(())
}

async fn upsert_user_state(
    transaction: &mut Transaction<'_, Postgres>,
    authority: &SessionWriterAuthority,
    delta: &HashMap<String, Value>,
    updated_at: DateTime<Utc>,
    limits: SessionLimits,
) -> Result<(), PostgresSessionError> {
    let limits = SessionLimits {
        max_state_bytes: limits.max_state_bytes.min(MAX_SHARED_STATE_BYTES),
        ..limits
    };
    if delta.is_empty() {
        return Ok(());
    }
    let current = sqlx::query_scalar::<_, String>(
        r"
SELECT state
FROM elitea_runtime.agent_session_user_states
WHERE tenant_id = $1
  AND resource_project_id = $2
  AND projection_project_id = $3
  AND capability_id = $4
  AND session_family = $5
  AND definition_digest = $6
  AND app_name = $7
  AND user_id = $8
FOR UPDATE
        ",
    )
    .bind(&authority.tenant_id)
    .bind(authority.resource_project_id.as_uuid())
    .bind(authority.projection_project_id.as_uuid())
    .bind(authority.capability_id)
    .bind(SESSION_FAMILY)
    .bind(authority.definition_digest.as_slice())
    .bind(&authority.app_name)
    .bind(&authority.user_id)
    .fetch_optional(&mut **transaction)
    .await
    .map_err(storage_error)?;
    let mut state = current
        .as_deref()
        .map(|value| decode_state(value, limits))
        .transpose()?
        .unwrap_or_default();
    state.extend(delta.clone());
    let state = encode_state(&state, limits)?;
    sqlx::query(
        r"
INSERT INTO elitea_runtime.agent_session_user_states (
    tenant_id, resource_project_id, projection_project_id, capability_id,
    session_family, definition_digest, app_name, user_id, state, updated_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT (
    tenant_id, resource_project_id, projection_project_id, capability_id,
    session_family, definition_digest, app_name, user_id
)
DO UPDATE SET state = EXCLUDED.state, updated_at = EXCLUDED.updated_at
        ",
    )
    .bind(&authority.tenant_id)
    .bind(authority.resource_project_id.as_uuid())
    .bind(authority.projection_project_id.as_uuid())
    .bind(authority.capability_id)
    .bind(SESSION_FAMILY)
    .bind(authority.definition_digest.as_slice())
    .bind(&authority.app_name)
    .bind(&authority.user_id)
    .bind(&state)
    .bind(updated_at)
    .execute(&mut **transaction)
    .await
    .map_err(storage_error)?;
    Ok(())
}

async fn load_app_state(
    transaction: &mut Transaction<'_, Postgres>,
    authority: &SessionWriterAuthority,
    limits: SessionLimits,
) -> Result<HashMap<String, Value>, PostgresSessionError> {
    let limits = SessionLimits {
        max_state_bytes: limits.max_state_bytes.min(MAX_SHARED_STATE_BYTES),
        ..limits
    };
    let state = sqlx::query_scalar::<_, String>(
        r"
SELECT state
FROM elitea_runtime.agent_session_app_states
WHERE tenant_id = $1
  AND resource_project_id = $2
  AND projection_project_id = $3
  AND capability_id = $4
  AND session_family = $5
  AND definition_digest = $6
  AND app_name = $7
        ",
    )
    .bind(&authority.tenant_id)
    .bind(authority.resource_project_id.as_uuid())
    .bind(authority.projection_project_id.as_uuid())
    .bind(authority.capability_id)
    .bind(SESSION_FAMILY)
    .bind(authority.definition_digest.as_slice())
    .bind(&authority.app_name)
    .fetch_optional(&mut **transaction)
    .await
    .map_err(storage_error)?;
    state
        .as_deref()
        .map(|state| decode_state(state, limits))
        .transpose()
        .map(Option::unwrap_or_default)
}

async fn load_user_state(
    transaction: &mut Transaction<'_, Postgres>,
    authority: &SessionWriterAuthority,
    limits: SessionLimits,
) -> Result<HashMap<String, Value>, PostgresSessionError> {
    let limits = SessionLimits {
        max_state_bytes: limits.max_state_bytes.min(MAX_SHARED_STATE_BYTES),
        ..limits
    };
    let state = sqlx::query_scalar::<_, String>(
        r"
SELECT state
FROM elitea_runtime.agent_session_user_states
WHERE tenant_id = $1
  AND resource_project_id = $2
  AND projection_project_id = $3
  AND capability_id = $4
  AND session_family = $5
  AND definition_digest = $6
  AND app_name = $7
  AND user_id = $8
        ",
    )
    .bind(&authority.tenant_id)
    .bind(authority.resource_project_id.as_uuid())
    .bind(authority.projection_project_id.as_uuid())
    .bind(authority.capability_id)
    .bind(SESSION_FAMILY)
    .bind(authority.definition_digest.as_slice())
    .bind(&authority.app_name)
    .bind(&authority.user_id)
    .fetch_optional(&mut **transaction)
    .await
    .map_err(storage_error)?;
    state
        .as_deref()
        .map(|state| decode_state(state, limits))
        .transpose()
        .map(Option::unwrap_or_default)
}

fn encode_state(
    state: &HashMap<String, Value>,
    limits: SessionLimits,
) -> Result<String, PostgresSessionError> {
    validate_state(state, limits)?;
    canonical_json(
        &Value::Object(
            state
                .iter()
                .map(|(key, value)| (key.clone(), value.clone()))
                .collect(),
        ),
        limits.max_state_bytes,
    )
}

fn decode_state(
    encoded: &str,
    limits: SessionLimits,
) -> Result<HashMap<String, Value>, PostgresSessionError> {
    if encoded.len() > limits.max_state_bytes {
        return Err(PostgresSessionError::CorruptStoredState);
    }
    let state = decode_json::<HashMap<String, Value>>(encoded)?;
    validate_state(&state, limits).map_err(|_| PostgresSessionError::CorruptStoredState)?;
    Ok(state)
}

pub(super) fn encode_event(
    event: &Event,
    limits: SessionLimits,
) -> Result<String, PostgresSessionError> {
    let value =
        serde_json::to_value(event).map_err(|_| PostgresSessionError::CorruptStoredState)?;
    validate_json(&value, limits)?;
    canonical_json(&value, limits.max_event_bytes)
}

pub(super) fn decode_event(
    encoded: &str,
    limits: SessionLimits,
) -> Result<Event, PostgresSessionError> {
    if encoded.len() > limits.max_event_bytes {
        return Err(PostgresSessionError::CorruptStoredState);
    }
    let value = decode_json::<Value>(encoded)?;
    validate_json(&value, limits).map_err(|_| PostgresSessionError::CorruptStoredState)?;
    serde_json::from_value(value).map_err(|_| PostgresSessionError::CorruptStoredState)
}

fn validate_state(
    state: &HashMap<String, Value>,
    limits: SessionLimits,
) -> Result<(), PostgresSessionError> {
    if state.len() > limits.max_json_nodes {
        return Err(PostgresSessionError::ResourceExhausted);
    }
    for key in state.keys() {
        adk_rust::validate_state_key(key).map_err(|_| PostgresSessionError::InvalidScope)?;
    }
    let value = Value::Object(
        state
            .iter()
            .map(|(key, value)| (key.clone(), value.clone()))
            .collect(),
    );
    validate_json(&value, limits)?;
    Ok(())
}

fn validate_json(value: &Value, limits: SessionLimits) -> Result<(), PostgresSessionError> {
    let mut stack = vec![(value, 1_usize)];
    let mut nodes = 0_usize;
    while let Some((value, depth)) = stack.pop() {
        nodes = nodes
            .checked_add(1)
            .ok_or(PostgresSessionError::ResourceExhausted)?;
        if nodes > limits.max_json_nodes || depth > limits.max_json_depth {
            return Err(PostgresSessionError::ResourceExhausted);
        }
        match value {
            Value::Array(values) => {
                stack.extend(values.iter().map(|value| (value, depth + 1)));
            }
            Value::Object(values) => {
                for (key, value) in values {
                    if key.len() > MAX_IDENTITY_BYTES {
                        return Err(PostgresSessionError::ResourceExhausted);
                    }
                    stack.push((value, depth + 1));
                }
            }
            Value::String(value) if value.len() > MAX_EVENT_BYTES => {
                return Err(PostgresSessionError::ResourceExhausted);
            }
            Value::Null | Value::Bool(_) | Value::Number(_) | Value::String(_) => {}
        }
    }
    Ok(())
}

pub(super) fn canonical_json(
    value: &Value,
    max_bytes: usize,
) -> Result<String, PostgresSessionError> {
    let canonical = canonicalize(value);
    let encoded =
        serde_json::to_string(&canonical).map_err(|_| PostgresSessionError::CorruptStoredState)?;
    if encoded.len() > max_bytes {
        return Err(PostgresSessionError::ResourceExhausted);
    }
    Ok(encoded)
}

fn canonicalize(value: &Value) -> Value {
    match value {
        Value::Array(values) => Value::Array(values.iter().map(canonicalize).collect()),
        Value::Object(values) => {
            let sorted = values
                .iter()
                .map(|(key, value)| (key.clone(), canonicalize(value)))
                .collect::<BTreeMap<_, _>>();
            Value::Object(sorted.into_iter().collect())
        }
        other => other.clone(),
    }
}

fn decode_json<T: DeserializeOwned>(encoded: &str) -> Result<T, PostgresSessionError> {
    serde_json::from_str(encoded).map_err(|_| PostgresSessionError::CorruptStoredState)
}

pub(super) fn postgres_timestamp(
    timestamp: DateTime<Utc>,
) -> Result<DateTime<Utc>, PostgresSessionError> {
    DateTime::from_timestamp_micros(timestamp.timestamp_micros())
        .ok_or(PostgresSessionError::CorruptStoredState)
}

fn bounded(value: &str, max_bytes: usize) -> bool {
    !value.is_empty() && value.len() <= max_bytes && !value.contains('\0')
}

/// Test-only: the rows of the event table this transaction has read so far
/// (sequential and index fetches), from the transaction's own statistics.
#[cfg(test)]
async fn event_rows_read(
    transaction: &mut Transaction<'_, Postgres>,
) -> Result<i64, PostgresSessionError> {
    sqlx::query_scalar::<_, i64>(
        r"
SELECT COALESCE(sum(COALESCE(seq_tup_read, 0) + COALESCE(idx_tup_fetch, 0)), 0)::bigint
FROM pg_stat_xact_user_tables
WHERE relid = 'elitea_runtime.agent_session_events'::regclass
        ",
    )
    .fetch_one(&mut **transaction)
    .await
    .map_err(storage_error)
}

fn storage_error(source: sqlx::Error) -> PostgresSessionError {
    match &source {
        sqlx::Error::Io(_)
        | sqlx::Error::Tls(_)
        | sqlx::Error::PoolTimedOut
        | sqlx::Error::PoolClosed
        | sqlx::Error::WorkerCrashed => PostgresSessionError::StorageUnavailable { source },
        sqlx::Error::Database(database)
            if matches!(
                database.code().as_deref(),
                Some("25P03" | "40001" | "40P01" | "55P03" | "57P01" | "57P02" | "57P03")
            ) =>
        {
            PostgresSessionError::StorageUnavailable { source }
        }
        _ => PostgresSessionError::StorageFailure { source },
    }
}

const INSERT_EVENT_SQL: &str = r"
INSERT INTO elitea_runtime.agent_session_events (
    tenant_id, resource_project_id, projection_project_id, capability_id,
    session_family, definition_digest, thread_id, app_name, user_id,
    session_id, event_id, event_ordinal, event_timestamp, event_payload,
    writer_claim_id, writer_execution_id, writer_generation,
    writer_claim_attempt, writer_lease_epoch
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14,
    $15, $16, $17, $18, $19
)
";

const INSERT_EVENT_WITH_DIGEST_SQL: &str = r"
INSERT INTO elitea_runtime.agent_session_events (
    tenant_id, resource_project_id, projection_project_id, capability_id,
    session_family, definition_digest, thread_id, app_name, user_id,
    session_id, event_id, event_ordinal, event_timestamp, event_payload,
    writer_claim_id, writer_execution_id, writer_generation,
    writer_claim_attempt, writer_lease_epoch, payload_digest
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14,
    $15, $16, $17, $18, $19, $20
)
";

const ALLOCATE_ORDINAL_SQL: &str = r"
UPDATE elitea_runtime.agent_session_writers
SET next_event_ordinal = next_event_ordinal + 1
WHERE tenant_id = $1
  AND resource_project_id = $2
  AND projection_project_id = $3
  AND capability_id = $4
  AND session_family = $5
  AND definition_digest = $6
  AND thread_id = $7
  AND app_name = $8
  AND user_id = $9
  AND session_id = $10
  AND next_event_ordinal < 9223372036854775807
RETURNING next_event_ordinal - 1
";

/// [`ALLOCATE_ORDINAL_SQL`] and the count of the event (`$11` payload bytes),
/// while the counters are exact for the ordinal being allocated. Every
/// expression reads the row as it was before this statement.
const ALLOCATE_COUNTED_ORDINAL_SQL: &str = r"
UPDATE elitea_runtime.agent_session_writers
SET next_event_ordinal = next_event_ordinal + 1,
    event_count = CASE WHEN counted_through_ordinal = next_event_ordinal
                       THEN event_count + 1 ELSE event_count END,
    stored_bytes = CASE WHEN counted_through_ordinal = next_event_ordinal
                        THEN stored_bytes + $11 ELSE stored_bytes END,
    counted_through_ordinal = CASE WHEN counted_through_ordinal = next_event_ordinal
                                   THEN next_event_ordinal + 1
                                   ELSE counted_through_ordinal END
WHERE tenant_id = $1
  AND resource_project_id = $2
  AND projection_project_id = $3
  AND capability_id = $4
  AND session_family = $5
  AND definition_digest = $6
  AND thread_id = $7
  AND app_name = $8
  AND user_id = $9
  AND session_id = $10
  AND next_event_ordinal < 9223372036854775807
RETURNING next_event_ordinal - 1
";

/// The stored event of an id, compared by its whole payload. `$14` is unused:
/// both statements take the same 14 parameters.
const EXACT_EXISTING_EVENT_SQL: &str = r"
SELECT event_payload = $11 AND event_timestamp = $12 AND $14::bytea IS NOT NULL
FROM elitea_runtime.agent_session_events
WHERE tenant_id = $1
  AND resource_project_id = $2
  AND projection_project_id = $3
  AND capability_id = $4
  AND session_family = $5
  AND definition_digest = $6
  AND thread_id = $7
  AND app_name = $8
  AND user_id = $9
  AND session_id = $10
  AND event_id = $13
";

/// The stored event of an id, compared by its digest when it has one (`$14`).
const DIGEST_EXISTING_EVENT_SQL: &str = r"
SELECT CASE WHEN payload_digest IS NULL THEN event_payload = $11
            ELSE payload_digest = $14 END
       AND event_timestamp = $12
FROM elitea_runtime.agent_session_events
WHERE tenant_id = $1
  AND resource_project_id = $2
  AND projection_project_id = $3
  AND capability_id = $4
  AND session_family = $5
  AND definition_digest = $6
  AND thread_id = $7
  AND app_name = $8
  AND user_id = $9
  AND session_id = $10
  AND event_id = $13
";

const CURRENT_WRITER_SHARED_SQL: &str = r"
SELECT writer.next_event_ordinal
FROM elitea_runtime.agent_session_writers AS writer
WHERE writer.tenant_id = $1
  AND writer.resource_project_id = $2
  AND writer.projection_project_id = $3
  AND writer.capability_id = $4
  AND writer.session_family = $5
  AND writer.definition_digest = $6
  AND writer.thread_id = $7
  AND writer.app_name = $8
  AND writer.user_id = $9
  AND writer.session_id = $10
  AND writer.writer_claim_id = $11
  AND writer.writer_execution_id = $12
  AND writer.writer_generation = $13
  AND writer.writer_claim_attempt = $14
  AND writer.writer_lease_epoch = $15
FOR SHARE OF writer
";

const CURRENT_WRITER_EXCLUSIVE_SQL: &str = r"
SELECT writer.next_event_ordinal
FROM elitea_runtime.agent_session_writers AS writer
WHERE writer.tenant_id = $1
  AND writer.resource_project_id = $2
  AND writer.projection_project_id = $3
  AND writer.capability_id = $4
  AND writer.session_family = $5
  AND writer.definition_digest = $6
  AND writer.thread_id = $7
  AND writer.app_name = $8
  AND writer.user_id = $9
  AND writer.session_id = $10
  AND writer.writer_claim_id = $11
  AND writer.writer_execution_id = $12
  AND writer.writer_generation = $13
  AND writer.writer_claim_attempt = $14
  AND writer.writer_lease_epoch = $15
FOR UPDATE OF writer
";

// Only internal, content-free recovery markers can supersede an earlier marker.
// The immutable event rows remain available for exact replay/conflict checks.
fn is_recovery_marker(event: &Event) -> bool {
    event.author == "elitea-recovery"
        && event.llm_response.content.is_none()
        && event
            .actions
            .state_delta
            .contains_key("elitea.agent.recovery.v1")
        && event.actions.artifact_delta.is_empty()
        && event.actions.transfer_to_agent.is_none()
        && !event.actions.escalate
        && !event.actions.skip_summarization
        && event.actions.tool_confirmation.is_none()
        && event.actions.tool_confirmation_decision.is_none()
        && event.actions.compaction.is_none()
        && event.actions.route.is_none()
        && event.long_running_tool_ids.is_empty()
}

fn history_snapshot_agent(event: &Event) -> Option<&str> {
    if !is_recovery_marker(event) || !event.branch.is_empty() {
        return None;
    }
    let descriptor = event
        .actions
        .state_delta
        .get("elitea.agent.history_snapshot.v1")?;
    let checkpoint = event.actions.state_delta.get("elitea.agent.recovery.v1")?;
    if descriptor["version"] != 1
        || checkpoint["phase"] != "model_pending"
        || !checkpoint["model"]["request"]["contents"].is_array()
    {
        return None;
    }
    descriptor["agent_name"]
        .as_str()
        .filter(|name| !name.is_empty())
}
