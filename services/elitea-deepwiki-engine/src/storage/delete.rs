//! Deleting an index: one wiki, every wiki of a project, and the listing of
//! wikis whose project is gone (ADR-0031 phase D0, issue #1243).
//!
//! Before this module nothing deleted a wiki's rows. The host's
//! `delete_wiki` removed the artifact objects, and the index stayed in this
//! database for ever: node text, symbols, edges, embeddings and the
//! `wiki_bm25_*` statistics.
//!
//! # One wiki
//!
//! [`delete_wiki`] removes the `wikis` row and every row of `wiki_nodes`,
//! `wiki_edges`, `wiki_sections` (migration 0011) and `wiki_bm25_*` for one
//! `(project_id, wiki_id)`, in ONE transaction. The transaction first takes
//! the publish's per-wiki advisory lock ([`PUBLISH_WIKI_LOCK`], the same
//! object [`publish_wiki_lock_object`] names), so it queues behind a publish
//! of that wiki and a publish queues behind it. The deletion's queue is
//! BOUNDED ([`PublishSettings::delete_lock_wait`], default 30 s): past it the
//! deletion answers [`StorageError::Busy`] ("the wiki is being published;
//! retry") and deletes nothing. A deletion whose caller went away (a stop)
//! is cancelled in the database too, not left waiting. Whichever commits last wins
//! whole: the wiki is either the published index or absent, never a mix. The
//! `wiki_bm25_*` tables have no foreign key (migration 0001), so they are
//! deleted explicitly, as the publish does; the other two would also go
//! with the `wikis` row (`ON DELETE CASCADE`), and are deleted explicitly
//! first so the result can report what was removed.
//!
//! A build that is still in progress is left alone: its row is locked by a
//! publish, and deleting it here would wait on that publish while the
//! publish waits on this deletion's advisory lock. A generation that was
//! already running when the wiki was deleted can still publish and bring the
//! wiki back; the host's `delete_wiki` removes the artifacts first, and the
//! stop of a running generation is the caller's (the host cancels the wiki's
//! or project's `generate_wiki` invocations and waits for them before it asks
//! for the deletion).
//!
//! # One project
//!
//! [`delete_project`] deletes the project's wikis one transaction at a time
//! (a project can hold thousands, and one transaction would hold as many
//! advisory locks). It lists a batch, deletes it, and lists again until no
//! wiki remains, so a wiki published while it ran is deleted too. It makes
//! at most [`ProjectLimits::max_rounds`] rounds; when the project still holds
//! wikis after that (something keeps publishing into it) it returns an error
//! that names how many remain, and the caller must treat the deletion as NOT
//! done. It is idempotent and safe to repeat after a failure.
//!
//! ## Builds in progress are left to their run
//!
//! A build whose heartbeat is LIVE (younger than
//! [`ProjectLimits::stale_after`], the sweep's threshold) belongs to a
//! generation that is still running: [`delete_project`] does not delete its
//! staged rows, because deleting them under the run only turns its publish
//! into a confusing "build no longer exists" failure. Only builds with a
//! stale heartbeat (a replica that went away; the periodic sweep would remove
//! them anyway) are deleted. The count of builds left is reported in
//! [`ProjectDeletion::live_builds`].
//!
//! What the run's publish does afterwards: a publish is an upsert of the
//! `wikis` row and a replacement of the wiki's rows, and the engine cannot
//! know the project was deleted (the product database is not its own). So a
//! generation that was running when the project was deleted and then
//! publishes RECREATES that wiki's index, for a project that no longer
//! exists. This is the existing publish behaviour and is accepted here;
//! the caller stops the project's generations before it deletes the project,
//! and the `orphans` listing finds and removes any index that comes back.
//!
//! # Orphans
//!
//! The index lives in the `deepwiki` database and the projects in the
//! product database, so the engine cannot tell by itself which projects
//! still exist. [`orphans`] takes the set of existing project ids from the
//! caller and lists the projects in this database that are not in it. It
//! reads only; [`delete_project`] is the separate, explicit step.
//!
//! # The vectors
//!
//! The dense vectors are in elitea-vector, not in this database
//! ([`crate::storage::dense`]); these functions delete rows only. The
//! `delete_wiki_index` tool deletes the wiki's namespace there after the
//! transaction committed, with the caller's bearer, and fails when it
//! cannot (a repeat is idempotent). A project's vectors are deleted by
//! elitea-main, which drops the project from elitea-vector (every source)
//! in its project-deletion journal; `delete_project_wikis` has no bearer
//! and does not touch them.

use crate::storage::build::{
    LiveRows, PUBLISH_WIKI_LOCK, PublishSettings, apply_settings, delete_live,
    publish_wiki_lock_object,
};
use crate::storage::{ProjectScope, Result, StorageError, WikiKey};
use elitea_object_ids::ProjectId;
use sqlx::postgres::PgPool;
use sqlx::types::Uuid;
use sqlx::{Connection, Row};
use std::collections::HashSet;
use std::time::Duration;

/// What [`delete_wiki`] removed.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct WikiDeletion {
    /// There was a `wikis` row. `false` for a wiki that is not indexed (never
    /// published, or already deleted), which is not an error.
    pub existed: bool,
    pub rows: LiveRows,
}

impl WikiDeletion {
    /// Rows removed from every table, the `wikis` row included.
    #[must_use]
    pub fn total_rows(&self) -> u64 {
        self.rows.nodes
            + self.rows.edges
            + self.rows.embeddings
            + self.rows.statistics
            + self.rows.sections
            + u64::from(self.existed)
    }

    /// Whether anything was removed. Rows can exist with no `wikis` row (the
    /// `wiki_bm25_*` tables have no foreign key, so a failed delete or a
    /// crashed publish can leave them), and removing them is a deletion
    /// even though [`Self::existed`] is `false`.
    #[must_use]
    pub fn deleted(&self) -> bool {
        self.total_rows() > 0
    }
}

/// What [`delete_project`] removed.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ProjectDeletion {
    /// The wiki ids that were deleted, in deletion order.
    pub wikis: Vec<String>,
    /// What each of [`Self::wikis`] lost, in the same order.
    pub per_wiki: Vec<LiveRows>,
    pub rows: LiveRows,
    /// Stale builds that were removed: staged rows of generations whose
    /// heartbeat stopped.
    pub builds: u64,
    /// Builds left alone because their heartbeat is live: a generation is
    /// still running and its publish will find the wiki deleted (and
    /// recreate it; see the module comment).
    pub live_builds: u64,
    /// Why the deletion stopped before it finished: the guard found activity
    /// newer than the project listing (see [`delete_project_guarded`]). The
    /// wikis deleted before it stay deleted; the project is NOT clean.
    pub stopped: Option<String>,
}

/// How [`delete_project`] pages and when it gives up.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct ProjectLimits {
    /// A build whose heartbeat is older than this is stale and is deleted
    /// (the build sweep's threshold, `ELITEA_DEEPWIKI_BUILD_STALE_AFTER`).
    pub stale_after: Duration,
    /// Wikis listed and deleted per round.
    pub batch: i64,
    /// The rounds made at most, so a project whose generations keep
    /// publishing cannot hold the deletion for ever.
    pub max_rounds: usize,
}

impl ProjectLimits {
    /// The defaults for a deployment whose sweep threshold is `stale_after`.
    #[must_use]
    pub fn new(stale_after: Duration) -> Self {
        Self {
            stale_after,
            batch: PROJECT_ROUND,
            max_rounds: PROJECT_ROUNDS,
        }
    }
}

/// What one attempt to delete a wiki's index did.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum WikiOutcome {
    /// The wiki's index was deleted (or was not there).
    Deleted(WikiDeletion),
    /// Nothing was deleted: the project has activity newer than the listing
    /// the deletion was guarded by (the reason names it).
    Newer(String),
}

/// Cancels the transaction's backend when the future that owns it is
/// dropped before it finished.
///
/// `sqlx` leaves a dropped query running in the server: a deletion that
/// waits on an advisory lock would go on waiting after its caller stopped
/// (the invocation was cancelled), and take the lock later for nobody. This
/// guard, armed once the transaction exists, asks the server to cancel THAT
/// transaction: the statement is matched by backend pid AND the transaction's
/// start time, so a connection the pool has reused for something else is
/// never touched.
struct CancelOnDrop {
    pool: PgPool,
    pid: i32,
    started: String,
    armed: bool,
}

impl Drop for CancelOnDrop {
    fn drop(&mut self) {
        if !self.armed {
            return;
        }
        let Ok(runtime) = tokio::runtime::Handle::try_current() else {
            return;
        };
        let pool = self.pool.clone();
        let pid = self.pid;
        let started = std::mem::take(&mut self.started);
        runtime.spawn(async move {
            let cancelled = sqlx::query(
                "SELECT CASE WHEN state = 'active' THEN pg_cancel_backend(pid) \
                             ELSE pg_terminate_backend(pid) END \
                 FROM pg_stat_activity \
                 WHERE pid = $1 AND xact_start = $2::timestamptz AND pid <> pg_backend_pid()",
            )
            .bind(pid)
            .bind(started)
            .execute(&pool)
            .await;
            if let Err(error) = cancelled {
                tracing::warn!(%error, "could not cancel an abandoned index deletion");
            }
        });
    }
}

/// `pg_advisory_xact_lock` gave up: the lock timeout (`55P03`) or the
/// statement timeout (`57014`) fired while a publish held the wiki.
pub(crate) fn is_wait_timeout(error: &sqlx::Error) -> bool {
    matches!(
        error,
        sqlx::Error::Database(db) if matches!(db.code().as_deref(), Some("55P03" | "57014"))
    )
}

/// Delete one wiki's index. See the module comment.
///
/// `settings` supplies the statement and lock timeouts (the publish's: both
/// move a whole index) and [`PublishSettings::delete_lock_wait`], the bound
/// on the wait for a publish of the same wiki.
///
/// # Errors
///
/// [`StorageError::Busy`] when a publish of the wiki held it for longer than
/// the wait; [`crate::storage::StorageError::Database`], also for a statement
/// or lock timeout. Nothing is deleted then.
pub async fn delete_wiki(
    pool: &PgPool,
    key: &WikiKey,
    settings: &PublishSettings,
) -> Result<WikiDeletion> {
    match delete_wiki_guarded(pool, key, settings, None).await? {
        WikiOutcome::Deleted(deleted) => Ok(deleted),
        // Unreachable without a guard; kept total rather than panicking.
        WikiOutcome::Newer(reason) => Err(StorageError::Delete(reason)),
    }
}

/// [`delete_wiki`], optionally guarded by a project listing time: with
/// `listed_at`, the project is checked for activity newer than it INSIDE
/// this transaction, after the wiki's lock is held. A wiki published
/// before that point is seen by the check; one published after it queues
/// behind this deletion. So a wiki the list did not know about is never
/// deleted by it.
///
/// # Errors
///
/// As [`delete_wiki`].
pub async fn delete_wiki_guarded(
    pool: &PgPool,
    key: &WikiKey,
    settings: &PublishSettings,
    listed_at: Option<&str>,
) -> Result<WikiOutcome> {
    let mut connection = pool.acquire().await?;
    let mut tx = connection.begin().await?;
    let (pid, started): (i32, String) = sqlx::query_as("SELECT pg_backend_pid(), now()::text")
        .fetch_one(&mut *tx)
        .await?;
    let mut cancel = CancelOnDrop {
        pool: pool.clone(),
        pid,
        started,
        armed: true,
    };
    let result = delete_in_transaction(&mut tx, key, settings, listed_at).await;
    // Past the last await that can be abandoned: nothing is in flight, and
    // an error means the statement finished (the transaction rolls back when
    // it is dropped), so there is nothing left to cancel.
    cancel.armed = false;
    let outcome = result?;
    if matches!(outcome, WikiOutcome::Deleted(_)) {
        tx.commit().await?;
    }
    Ok(outcome)
}

async fn delete_in_transaction(
    tx: &mut sqlx::PgTransaction<'_>,
    key: &WikiKey,
    settings: &PublishSettings,
    listed_at: Option<&str>,
) -> Result<WikiOutcome> {
    // The queue, BOUNDED: a publish of this wiki can hold the lock for as
    // long as its statements run, and a deletion that waited without a limit
    // would hold a connection and a caller for that long. The statement
    // timeout (a second longer, so the lock timeout speaks first) bounds the
    // wait too, whichever of the two the server applies to an advisory lock.
    let wait = settings.delete_lock_wait.max(Duration::from_millis(1));
    apply_settings(
        tx,
        &[
            ("lock_timeout", format!("{}ms", wait.as_millis())),
            (
                "statement_timeout",
                format!("{}ms", (wait + Duration::from_secs(1)).as_millis()),
            ),
        ],
    )
    .await?;
    if let Err(error) = sqlx::query("SELECT pg_advisory_xact_lock(hashtext($1), hashtext($2))")
        .bind(PUBLISH_WIKI_LOCK)
        .bind(publish_wiki_lock_object(key))
        .execute(&mut **tx)
        .await
    {
        if is_wait_timeout(&error) {
            return Err(StorageError::Busy(format!(
                "wiki {} is being published (its lock was not released within {}s); retry the deletion",
                key.wiki_id(),
                wait.as_secs_f64()
            )));
        }
        return Err(error.into());
    }
    apply_settings(
        tx,
        &[
            (
                "statement_timeout",
                format!("{}ms", settings.statement_timeout.as_millis().max(1)),
            ),
            (
                "lock_timeout",
                format!("{}ms", settings.lock_timeout.as_millis().max(1)),
            ),
        ],
    )
    .await?;
    if let Some(listed_at) = listed_at
        && let Some(reason) = activity_since_conn(tx, key.project_id(), listed_at).await?
    {
        // Nothing was changed; the transaction rolls back.
        return Ok(WikiOutcome::Newer(reason));
    }
    let rows = delete_live(tx, key).await?;
    // The wiki's listed stale generations go with its namespace, which the
    // caller deletes (a project's points are dropped by elitea-main).
    sqlx::query("DELETE FROM wiki_stale_generations WHERE project_id = $1 AND wiki_id = $2")
        .bind(key.project_id())
        .bind(key.wiki_id())
        .execute(&mut **tx)
        .await?;
    let existed = sqlx::query("DELETE FROM wikis WHERE project_id = $1 AND wiki_id = $2")
        .bind(key.project_id())
        .bind(key.wiki_id())
        .execute(&mut **tx)
        .await?
        .rows_affected()
        > 0;
    Ok(WikiOutcome::Deleted(WikiDeletion { existed, rows }))
}

/// Wikis deleted per listing round of [`delete_project`].
const PROJECT_ROUND: i64 = 100;

/// The rounds [`delete_project`] makes at most by default.
const PROJECT_ROUNDS: usize = 1_000;

/// The wiki ids a project's index holds, in id order.
///
/// # Errors
///
/// [`crate::storage::StorageError::Database`].
pub async fn project_wikis(pool: &PgPool, project: ProjectScope) -> Result<Vec<String>> {
    Ok(
        sqlx::query_scalar("SELECT wiki_id FROM wikis WHERE project_id = $1 ORDER BY wiki_id")
            .bind(project.uuid())
            .fetch_all(pool)
            .await?,
    )
}

/// Delete every wiki of one project, and the project's stale builds. See the
/// module comment.
///
/// # Errors
///
/// [`StorageError::Database`]; [`StorageError::Busy`] when a publish of one
/// of the wikis held it too long; or [`StorageError::Delete`] when the
/// project still holds wikis after `limits.max_rounds` rounds (the message
/// names how many). The wikis deleted before the failure stay deleted; call
/// it again to finish.
pub async fn delete_project(
    pool: &PgPool,
    project: ProjectScope,
    settings: &PublishSettings,
    limits: &ProjectLimits,
) -> Result<ProjectDeletion> {
    delete_project_guarded(pool, project, settings, limits, None).await
}

/// [`delete_project`] guarded by a project listing time (the orphan sweep).
///
/// Before EACH wiki deletion the project is checked for activity newer than
/// `listed_at`, inside that wiki's transaction and under its lock
/// ([`delete_wiki_guarded`]). The first time anything newer appears the
/// deletion stops for the project: [`ProjectDeletion::stopped`] says why, and
/// nothing further is deleted (the stale-build step included).
///
/// # Errors
///
/// As [`delete_project`].
pub async fn delete_project_guarded(
    pool: &PgPool,
    project: ProjectScope,
    settings: &PublishSettings,
    limits: &ProjectLimits,
    listed_at: Option<&str>,
) -> Result<ProjectDeletion> {
    let mut outcome = ProjectDeletion::default();
    let mut finished = false;
    'rounds: for _ in 0..limits.max_rounds {
        let batch: Vec<String> = sqlx::query_scalar(
            "SELECT wiki_id FROM wikis WHERE project_id = $1 ORDER BY wiki_id LIMIT $2",
        )
        .bind(project.uuid())
        .bind(limits.batch.max(1))
        .fetch_all(pool)
        .await?;
        if batch.is_empty() {
            finished = true;
            break;
        }
        for wiki in batch {
            let key = WikiKey::new(project, wiki.clone());
            match delete_wiki_guarded(pool, &key, settings, listed_at).await? {
                WikiOutcome::Deleted(deleted) => {
                    outcome.rows.nodes += deleted.rows.nodes;
                    outcome.rows.edges += deleted.rows.edges;
                    outcome.rows.embeddings += deleted.rows.embeddings;
                    outcome.rows.statistics += deleted.rows.statistics;
                    outcome.rows.sections += deleted.rows.sections;
                    if deleted.existed {
                        outcome.wikis.push(wiki);
                        outcome.per_wiki.push(deleted.rows);
                    }
                }
                WikiOutcome::Newer(reason) => {
                    outcome.stopped = Some(reason);
                    break 'rounds;
                }
            }
        }
    }
    if outcome.stopped.is_some() {
        return Ok(outcome);
    }
    if !finished {
        // The cap was hit with the last batch deleted: look once more.
        let remaining: i64 = sqlx::query_scalar("SELECT count(*) FROM wikis WHERE project_id = $1")
            .bind(project.uuid())
            .fetch_one(pool)
            .await?;
        if remaining > 0 {
            return Err(StorageError::Delete(format!(
                "project {} still holds {remaining} wiki(s) after {} round(s) of {} (deleted {} wiki(s) meanwhile); something keeps publishing into it. Stop its generations and run the deletion again",
                project.id(),
                limits.max_rounds,
                limits.batch.max(1),
                outcome.wikis.len()
            )));
        }
    }
    // Staged rows of generations that never published, and only those whose
    // heartbeat stopped: a live build belongs to a running generation (see
    // the module comment). A build a publish holds locked is skipped too
    // (its own sweep removes it). Guarded like a wiki: the check and the
    // delete share one transaction.
    let mut tx = pool.begin().await?;
    if let Some(listed_at) = listed_at
        && let Some(reason) = activity_since_conn(&mut tx, project.uuid(), listed_at).await?
    {
        outcome.stopped = Some(reason);
        return Ok(outcome);
    }
    outcome.builds = sqlx::query(
        "DELETE FROM deepwiki_build.builds WHERE build_id IN ( \
             SELECT build_id FROM deepwiki_build.builds \
             WHERE project_id = $1 \
               AND heartbeat_at < now() - make_interval(secs => $2) \
             FOR UPDATE SKIP LOCKED)",
    )
    .bind(project.uuid())
    .bind(limits.stale_after.as_secs_f64())
    .execute(&mut *tx)
    .await?
    .rows_affected();
    // The listed stale generations of wikis that have no `wikis` row (a
    // build of a wiki never published); elitea-main drops their points with
    // the project.
    sqlx::query("DELETE FROM wiki_stale_generations WHERE project_id = $1")
        .bind(project.uuid())
        .execute(&mut *tx)
        .await?;
    let live: i64 =
        sqlx::query_scalar("SELECT count(*) FROM deepwiki_build.builds WHERE project_id = $1")
            .bind(project.uuid())
            .fetch_one(&mut *tx)
            .await?;
    tx.commit().await?;
    outcome.live_builds = u64::try_from(live).unwrap_or(0);
    Ok(outcome)
}

/// One project that has indexed wikis.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct IndexedProject {
    pub project_id: ProjectId,
    pub wikis: i64,
    /// The newest `updated_at` among the project's wikis, RFC 3339.
    pub last_updated: String,
}

/// Every project that has wikis in the index, with its wiki count.
///
/// # Errors
///
/// [`crate::storage::StorageError::Database`].
pub async fn indexed_projects(pool: &PgPool) -> Result<Vec<IndexedProject>> {
    let rows = sqlx::query(
        "SELECT project_id, count(*) AS wikis, \
                to_char(max(updated_at) AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS\"Z\"') AS updated \
         FROM wikis GROUP BY project_id ORDER BY project_id",
    )
    .fetch_all(pool)
    .await?;
    let mut projects = Vec::with_capacity(rows.len());
    for row in rows {
        projects.push(IndexedProject {
            project_id: ProjectId::from_uuid(row.try_get("project_id")?),
            wikis: row.try_get("wikis")?,
            last_updated: row.try_get("updated")?,
        });
    }
    Ok(projects)
}

/// The indexed projects that are not in `existing`: their project was
/// deleted and the index was not. Reads only.
///
/// # Errors
///
/// [`crate::storage::StorageError::Database`].
pub async fn orphans<S: std::hash::BuildHasher>(
    pool: &PgPool,
    existing: &HashSet<ProjectId, S>,
) -> Result<Vec<IndexedProject>> {
    Ok(indexed_projects(pool)
        .await?
        .into_iter()
        .filter(|project| !existing.contains(&project.project_id))
        .collect())
}

/// The oldest project listing `orphans --delete` accepts, without
/// `--allow-stale-list`.
pub const MAX_LISTING_AGE: Duration = Duration::from_mins(10);

/// How far in the future a listing time may be (clock skew between the host
/// that took the list and the database).
const MAX_LISTING_SKEW: Duration = Duration::from_mins(1);

/// Check that a project listing taken at `listed_at` (RFC 3339, already
/// validated by the caller) is fresh enough to delete by.
///
/// A project created after the list was taken is not in it, so it looks like
/// an orphan; the older the list, the more such projects there are. A list
/// older than [`MAX_LISTING_AGE`] is refused unless `allow_stale`; one from
/// the future is always refused (the time is wrong).
///
/// # Errors
///
/// [`StorageError::Delete`] for a stale or future listing, a timestamp
/// PostgreSQL cannot read; [`StorageError::Database`].
pub async fn check_listing_fresh(pool: &PgPool, listed_at: &str, allow_stale: bool) -> Result<()> {
    let age: f64 = sqlx::query_scalar("SELECT extract(epoch FROM now() - $1::timestamptz)::float8")
        .bind(listed_at)
        .fetch_one(pool)
        .await
        .map_err(|error| match error {
            sqlx::Error::Database(_) => {
                StorageError::Delete(format!("--listed-at {listed_at:?} is not a valid time"))
            }
            other => StorageError::Database(other),
        })?;
    if age < -MAX_LISTING_SKEW.as_secs_f64() {
        return Err(StorageError::Delete(format!(
            "--listed-at {listed_at} is in the future; the list cannot have been taken then"
        )));
    }
    if age > MAX_LISTING_AGE.as_secs_f64() && !allow_stale {
        return Err(StorageError::Delete(format!(
            "the project list was taken {:.0} minute(s) ago (--listed-at {listed_at}); a project created since is not in it and would look orphaned. Take a fresh list, or pass --allow-stale-list to delete by this one",
            age / 60.0
        )));
    }
    Ok(())
}

/// Why a project must not be treated as an orphan by a list taken at
/// `listed_at`: a wiki of it was created or published, or a build of it
/// started, after that time. `None` when the project has no such activity.
///
/// # Errors
///
/// [`StorageError::Database`].
pub async fn activity_since(
    pool: &PgPool,
    project_id: Uuid,
    listed_at: &str,
) -> Result<Option<String>> {
    let mut connection = pool.acquire().await?;
    activity_since_conn(&mut connection, project_id, listed_at).await
}

/// [`activity_since`] on a given connection, so it can run inside a
/// transaction (the deletion's own, under the wiki's lock).
///
/// # Errors
///
/// [`StorageError::Database`].
pub async fn activity_since_conn(
    connection: &mut sqlx::PgConnection,
    project_id: Uuid,
    listed_at: &str,
) -> Result<Option<String>> {
    let wiki: Option<String> = sqlx::query_scalar(
        "SELECT wiki_id FROM wikis \
         WHERE project_id = $1 AND (created_at > $2::timestamptz OR updated_at > $2::timestamptz) \
         ORDER BY updated_at DESC LIMIT 1",
    )
    .bind(project_id)
    .bind(listed_at)
    .fetch_optional(&mut *connection)
    .await?;
    if let Some(wiki) = wiki {
        return Ok(Some(format!(
            "wiki {wiki} was created or published after {listed_at}"
        )));
    }
    let build: Option<String> = sqlx::query_scalar(
        "SELECT wiki_id FROM deepwiki_build.builds \
         WHERE project_id = $1 AND (started_at > $2::timestamptz OR heartbeat_at > $2::timestamptz) \
         ORDER BY started_at DESC LIMIT 1",
    )
    .bind(project_id)
    .bind(listed_at)
    .fetch_optional(&mut *connection)
    .await?;
    Ok(build.map(|wiki| format!("a build of wiki {wiki} started or is running after {listed_at}")))
}

/// What [`sweep_orphans`] is asked to do.
#[derive(Debug, Clone, Copy)]
pub struct SweepOptions<'a> {
    /// When the list of existing projects was taken (RFC 3339, validated).
    /// `None` is a dry run's choice: nothing is skipped by activity.
    pub listed_at: Option<&'a str>,
    /// Delete, rather than only report.
    pub delete: bool,
    /// Accept a list older than [`MAX_LISTING_AGE`].
    pub allow_stale_list: bool,
}

/// What [`sweep_orphans`] did, project by project.
#[derive(Debug, Default)]
pub struct SweepOutcome {
    /// Orphans deleted (`delete`), with what was removed.
    pub deleted: Vec<(IndexedProject, ProjectDeletion)>,
    /// Orphans that would be deleted (a dry run).
    pub would_delete: Vec<IndexedProject>,
    /// Projects left alone because a wiki or build of theirs is newer than
    /// the list, with the reason.
    pub skipped: Vec<(IndexedProject, String)>,
    /// Projects whose deletion failed, with the error. Non-empty means the
    /// sweep did not finish and the command must exit non-zero.
    pub failed: Vec<(IndexedProject, String)>,
}

/// List the orphans of `existing` and, with `options.delete`, delete them.
///
/// A project created after the list was taken is not in `existing` and
/// would look orphaned. The guard is two-fold: with `delete`, a list older
/// than [`MAX_LISTING_AGE`] is refused ([`check_listing_fresh`]); and every
/// project with a wiki or build created or published after `listed_at` is
/// skipped, the check made again immediately before EACH wiki's deletion,
/// inside that wiki's transaction and under its lock
/// ([`delete_project_guarded`]); the first newer activity stops the project
/// and reports it as skipped.
///
/// # Errors
///
/// [`StorageError::Delete`] for a missing, stale or invalid `listed_at` with
/// `delete`; [`StorageError::Database`]. A failed project deletion is in
/// [`SweepOutcome::failed`], not here, so one project does not stop the rest.
pub async fn sweep_orphans<S: std::hash::BuildHasher>(
    pool: &PgPool,
    existing: &HashSet<ProjectId, S>,
    options: &SweepOptions<'_>,
    settings: &PublishSettings,
    limits: &ProjectLimits,
) -> Result<SweepOutcome> {
    if options.delete {
        let Some(listed_at) = options.listed_at else {
            return Err(StorageError::Delete(
                "deleting orphans needs the time the project list was taken (--listed-at)".into(),
            ));
        };
        check_listing_fresh(pool, listed_at, options.allow_stale_list).await?;
    }
    let mut outcome = SweepOutcome::default();
    for project in orphans(pool, existing).await? {
        if let Some(listed_at) = options.listed_at
            && let Some(reason) =
                activity_since(pool, project.project_id.as_uuid(), listed_at).await?
        {
            outcome.skipped.push((project, reason));
            continue;
        }
        if !options.delete {
            outcome.would_delete.push(project);
            continue;
        }
        let Some(scope) = ProjectScope::new(project.project_id) else {
            continue;
        };
        match delete_project_guarded(pool, scope, settings, limits, options.listed_at).await {
            Ok(done) => {
                if let Some(reason) = &done.stopped {
                    // Something newer than the list appeared mid-sweep: the
                    // project may exist after all. Stopped, not failed.
                    let reason = format!(
                        "{reason} (stopped after deleting {} wiki(s))",
                        done.wikis.len()
                    );
                    outcome.skipped.push((project, reason));
                } else {
                    outcome.deleted.push((project, done));
                }
            }
            Err(error) => outcome.failed.push((project, error.to_string())),
        }
    }
    Ok(outcome)
}
