//! The agent-state schema the PostgreSQL tests build, in the order a deployment
//! applies it.
//!
//! Migration 0020 moves every project column of the seven session tables and of
//! the sandbox tables from a number to a GUID, and it empties the session tables
//! first, so it needs all seven of them and has to run after every other
//! migration that names a project: 0017 writes `project_id > 0` checks that do
//! not hold for a GUID. A test that builds only the tables it uses would leave
//! the project columns as integers, so a fixture installs the session state here
//! (all seven tables, then 0020) and a fixture that creates more tables of its
//! own calls [`install_session_state`] after the last of them.

use sqlx::PgPool;

const CHECKPOINTS: &str =
    include_str!("../../elitea-main/migrations/agentstate/0001_agent_graph_checkpoints.sql");
const SESSIONS: &str =
    include_str!("../../elitea-main/migrations/agentstate/0002_agent_sessions.sql");
const SESSION_CAPACITY: &str =
    include_str!("../../elitea-main/migrations/agentstate/0003_full_context_session_capacity.sql");
const WIDE_THREAD_IDS: &str = include_str!(
    "../../elitea-main/migrations/agentstate/0017_widen_checkpoint_thread_ids_1024.sql"
);
const PROJECT_GUIDS: &str =
    include_str!("../../elitea-main/migrations/agentstate/0020_project_guid_columns.sql");
const RUN_ROOT_THREAD: &str = include_str!(
    "../../elitea-main/migrations/agentstate/0021_checkpoint_writer_run_root_thread.sql"
);
const SESSION_CAPACITY_COUNTERS: &str =
    include_str!("../../elitea-main/migrations/agentstate/0022_session_capacity_counters.sql");
const DUPLICATE_INDEXES: &str = include_str!(
    "../../elitea-main/migrations/agentstate/0023_drop_duplicate_descending_indexes.sql"
);

async fn exists(pool: &PgPool, table: &str) -> bool {
    sqlx::query_scalar::<_, bool>("SELECT to_regclass($1) IS NOT NULL")
        .bind(format!("elitea_runtime.{table}"))
        .fetch_one(pool)
        .await
        .expect("look up an agent-state table")
}

async fn apply(pool: &PgPool, migration: &'static str, what: &str) {
    sqlx::raw_sql(migration)
        .execute(pool)
        .await
        .unwrap_or_else(|error| panic!("apply the {what} migration: {error}"));
}

/// Builds the checkpoint and session tables (0001, 0002, 0003, 0017) unless a
/// fixture built them already, then moves the project columns of every table
/// that exists to GUIDs (0020). Call it again after more tables were created
/// (the columns that are GUIDs already stay as they are); that empties the
/// session tables, so it belongs in the setup, before a test writes a row.
pub(crate) async fn install_session_state(pool: &PgPool) {
    let checkpoints = exists(pool, "agent_graph_checkpoints").await;
    let sessions = exists(pool, "agent_sessions").await;
    assert_eq!(
        checkpoints, sessions,
        "the checkpoint and session tables are installed together"
    );
    if !checkpoints {
        apply(pool, CHECKPOINTS, "checkpoint").await;
        apply(pool, SESSIONS, "session").await;
        apply(pool, SESSION_CAPACITY, "session capacity").await;
        apply(pool, WIDE_THREAD_IDS, "thread id").await;
    }
    apply(pool, PROJECT_GUIDS, "project GUID").await;
    apply(pool, RUN_ROOT_THREAD, "writer run root thread").await;
    apply(pool, SESSION_CAPACITY_COUNTERS, "session capacity counters").await;
    apply(pool, DUPLICATE_INDEXES, "duplicate index").await;
}
