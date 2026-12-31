//! What an event write of a session keeps next to the events, so that it reads
//! no more than one event (ADR-0074 S2b, migration 0022).
//!
//! - The duplicate check compares the SHA-256 of the payload when the stored
//!   row has one, and the whole payload when it has none.
//! - The capacity check reads the count and the bytes of the stored events
//!   from the writer row (which the write holds locked) instead of scanning the
//!   events of the session.
//!
//! **Counters are a hint that is verified, never trusted.** A worker of an
//! earlier release allocates event ordinals without keeping the counters, so
//! they can stand behind. `counted_through_ordinal` says which
//! `next_event_ordinal` the counters are exact for: every write of this code
//! moves both together, a write of the earlier code moves only
//! `next_event_ordinal`. The counters are used only while the two are equal;
//! otherwise the totals are counted once from the events, under the writer row
//! lock, and stored again. A counter that is too LOW is therefore never
//! believed. One that is too HIGH (events were deleted by a worker that
//! predates this code) can only send a write to the full classification, which
//! decides exactly as before. Every decision is the one the scan gives.

use std::sync::atomic::{AtomicBool, Ordering};

use sqlx::{PgPool, Postgres, Transaction};

use super::{PostgresSessionError, PostgresSessionService, SESSION_FAMILY, storage_error};

/// Whether the session tables have the columns of migration 0022. Set once at
/// start by [`probe_columns`]; a worker that starts before the migration ran
/// (an older main service) works as before, without the counters.
static COLUMNS_PRESENT: AtomicBool = AtomicBool::new(true);

pub(crate) fn columns_present() -> bool {
    COLUMNS_PRESENT.load(Ordering::Relaxed)
}

/// What the probe found.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum ColumnsProbe {
    Present,
    /// The server said "undefined column" (SQLSTATE 42703).
    Absent,
    /// The server could not be asked, however often.
    Unknown,
}

const PROBE_TRIES: u32 = 5;
const PROBE_RETRY_DELAY: std::time::Duration = std::time::Duration::from_millis(500);

/// Ask whether the columns of migration 0022 exist. A failure that is not the
/// answer "undefined column" is asked again (a restarting server or a busy
/// pool at boot), up to five times.
pub(crate) async fn probe_columns_once(pool: &PgPool) -> ColumnsProbe {
    let probes = [
        "SELECT payload_digest FROM elitea_runtime.agent_session_events LIMIT 0",
        "SELECT event_count, stored_bytes, counted_through_ordinal \
         FROM elitea_runtime.agent_session_writers LIMIT 0",
    ];
    for probe in probes {
        let mut tries = 0;
        loop {
            match sqlx::query(probe).execute(pool).await {
                Ok(_) => break,
                Err(sqlx::Error::Database(error)) if error.code().as_deref() == Some("42703") => {
                    return ColumnsProbe::Absent;
                }
                Err(error) => {
                    tries += 1;
                    if tries >= PROBE_TRIES {
                        tracing::warn!(error = %error, "the capacity counter probe failed");
                        return ColumnsProbe::Unknown;
                    }
                    tokio::time::sleep(PROBE_RETRY_DELAY).await;
                }
            }
        }
    }
    ColumnsProbe::Present
}

/// Look for the columns of migration 0022 and remember the answer. The
/// counters stay on only when the columns were seen: an unanswered probe turns
/// them off, because a write that names a missing column fails while a write
/// without the counters only scans the session as before (a restart asks
/// again).
pub(crate) async fn probe_columns(pool: &PgPool) {
    match probe_columns_once(pool).await {
        ColumnsProbe::Present => {}
        ColumnsProbe::Absent => {
            COLUMNS_PRESENT.store(false, Ordering::Relaxed);
            tracing::warn!(
                "the session tables lack the capacity counters (agentstate migration 0022): \
                 event writes scan the session as before"
            );
        }
        ColumnsProbe::Unknown => {
            COLUMNS_PRESENT.store(false, Ordering::Relaxed);
            tracing::warn!(
                "the capacity counters could not be checked at start: event writes scan the \
                 session as before until the worker restarts"
            );
        }
    }
}

/// The SHA-256 of an encoded event payload.
pub(super) fn payload_digest(encoded: &str) -> [u8; 32] {
    let digest = ring::digest::digest(&ring::digest::SHA256, encoded.as_bytes());
    let mut out = [0_u8; 32];
    out.copy_from_slice(digest.as_ref());
    out
}

/// The writer row's counters: the count and the bytes of the stored events,
/// and the ordinal they are exact for.
const WRITER_COUNTERS_SQL: &str = r"
SELECT event_count, stored_bytes, counted_through_ordinal
FROM elitea_runtime.agent_session_writers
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
";

const STORED_TOTALS_SQL: &str = r"
SELECT count(*), COALESCE(sum(payload_bytes), 0)::bigint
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
";

const REPAIR_COUNTERS_SQL: &str = r"
UPDATE elitea_runtime.agent_session_writers
SET event_count = $11, stored_bytes = $12, counted_through_ordinal = $13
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
";

/// The deletion of a session ends its events (the foreign key cascades), so
/// the counters that are exact for the writer row start again from nothing.
const RESET_COUNTERS_SQL: &str = r"
UPDATE elitea_runtime.agent_session_writers
SET event_count = 0, stored_bytes = 0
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
  AND counted_through_ordinal = next_event_ordinal
";

impl PostgresSessionService {
    /// Whether the stored totals leave room for one more event of
    /// `candidate_bytes`, from the writer row's counters when they are exact
    /// for `next_ordinal`, from the events otherwise (and then the counters
    /// are stored again). The condition is the one the scan has always used.
    pub(super) async fn totals_admit(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        candidate_bytes: usize,
        next_ordinal: i64,
    ) -> Result<bool, PostgresSessionError> {
        let (count, bytes, counted_through) =
            sqlx::query_as::<_, (i64, i64, i64)>(WRITER_COUNTERS_SQL)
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
                .fetch_one(&mut **transaction)
                .await
                .map_err(storage_error)?;
        if counted_through == next_ordinal && self.totals_fit(count, bytes, candidate_bytes) {
            return Ok(true);
        }
        // Either the counters stand behind, or they say the session is full.
        // An older worker that deleted the session leaves counters that are
        // too high and exact-looking; counting the rows once here (a session
        // that is full is about to pay the full classification anyway) turns
        // them right again.
        let (count, bytes) = self.stored_totals(transaction).await?;
        self.store_counters(transaction, count, bytes, next_ordinal)
            .await?;
        Ok(self.totals_fit(count, bytes, candidate_bytes))
    }

    /// The condition of the old fast path: fewer stored events than the cap and
    /// the retained bytes with the candidate within the byte cap.
    pub(super) fn totals_fit(&self, count: i64, bytes: i64, candidate_bytes: usize) -> bool {
        usize::try_from(count).is_ok_and(|count| count < self.limits.max_events)
            && usize::try_from(bytes)
                .ok()
                .and_then(|bytes| bytes.checked_add(candidate_bytes))
                .is_some_and(|retained| retained <= self.limits.max_retained_event_bytes)
    }

    /// The count and the payload bytes of every stored event of the session.
    pub(super) async fn stored_totals(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
    ) -> Result<(i64, i64), PostgresSessionError> {
        sqlx::query_as::<_, (i64, i64)>(STORED_TOTALS_SQL)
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
            .fetch_one(&mut **transaction)
            .await
            .map_err(storage_error)
    }

    async fn store_counters(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        count: i64,
        bytes: i64,
        next_ordinal: i64,
    ) -> Result<(), PostgresSessionError> {
        sqlx::query(REPAIR_COUNTERS_SQL)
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
            .bind(count)
            .bind(bytes)
            .bind(next_ordinal)
            .execute(&mut **transaction)
            .await
            .map_err(storage_error)?;
        Ok(())
    }

    /// The counters of a session that was just deleted.
    pub(super) async fn reset_counters(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
    ) -> Result<(), PostgresSessionError> {
        sqlx::query(RESET_COUNTERS_SQL)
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
            .execute(&mut **transaction)
            .await
            .map_err(storage_error)?;
        Ok(())
    }
}
