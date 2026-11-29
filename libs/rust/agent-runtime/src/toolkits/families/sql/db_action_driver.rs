//! Typed-bind PostgreSQL & MySQL execution driver for `type: db` pipeline nodes
//! (T-5E, step 5e-3).
//!
//! Enforces:
//! - per-execution (`<= 4`) and per-Worker (`<= 32`) connection semaphores
//! - egress-guarded TCP dial pinned to the resolved IP + strict TLS
//!   (`VerifyFull` for PostgreSQL, `VerifyIdentity` for MySQL)
//! - typed `.bind()` only — zero SQL string interpolation
//! - `BEGIN READ ONLY` / `START TRANSACTION READ ONLY` for read mode
//! - `1..=16` statements + atomic `<marker_table>` INSERT in one write
//!   transaction with backend session id capture (`pg_backend_pid()` /
//!   `CONNECTION_ID()`)
//! - bounded `<= 60s` session-gone wait + marker reconciliation

use std::future::Future;
use std::str::FromStr;
use std::sync::Arc;
use std::time::{Duration, Instant};

use elitea_egress_guard::PermitSet;
use serde_json::{Map, Value};
use sqlx::mysql::MySqlArguments;
use sqlx::postgres::PgArguments;
use sqlx::types::BigDecimal;
use sqlx::{Connection, MySql, Postgres, Statement};
use tokio::sync::{OwnedSemaphorePermit, Semaphore};
use tokio_stream::StreamExt;

use crate::egress::RunEgress;
use crate::graph::db_action::{
    BoundDbParam, DB_CONNECT_TIMEOUT_MS, DB_RECONCILE_SESSION_WAIT_MS, DB_STATEMENT_TIMEOUT_MS,
    DB_WRITE_TRANSACTION_TIMEOUT_MS, DbActionDialect, DbActionError, DbActionFrozenRuleV1,
    DbActionMode, DbResultContract, DbResultMode, MAX_DB_CONNECTIONS_PER_EXECUTION,
    MAX_DB_CONNECTIONS_PER_WORKER, MAX_DB_INLINE_OUTPUT_BYTES, MAX_DB_INLINE_ROWS,
    MAX_DB_STATEMENTS, quote_marker_table,
};

use super::client::{
    CONNECT_TIMEOUT, PREPARE_TIMEOUT, SqlClient, SqlClientError, SqlClientErrorCode,
    begin_transaction, close_connection, configure_mysql_session, prepare_statement,
};
use super::config::{SqlDialect, SqlToolkitConfig};
use super::lexer::{SqlLexError, admit_db_node_statement};
use super::project::{
    ProjectErrorCode, project_mysql_row, project_pg_row, validate_mysql_columns,
    validate_pg_columns,
};

/// Paired per-Worker (`<= 32`) and per-execution (`<= 4`) connection semaphores
/// (T-5E §3.5). Permits are acquired BEFORE TCP connect and held until close.
#[derive(Clone)]
pub struct DbConnectionLimits {
    worker: Arc<Semaphore>,
    execution: Arc<Semaphore>,
}

impl DbConnectionLimits {
    #[must_use]
    pub fn default_worker_semaphore() -> Arc<Semaphore> {
        Arc::new(Semaphore::new(MAX_DB_CONNECTIONS_PER_WORKER))
    }

    #[must_use]
    pub fn for_execution(worker: Arc<Semaphore>) -> Self {
        Self {
            worker,
            execution: Arc::new(Semaphore::new(MAX_DB_CONNECTIONS_PER_EXECUTION)),
        }
    }

    #[cfg(any(test, feature = "test-support"))]
    #[must_use]
    pub fn custom(worker_cap: usize, execution_cap: usize) -> Self {
        Self {
            worker: Arc::new(Semaphore::new(worker_cap)),
            execution: Arc::new(Semaphore::new(execution_cap)),
        }
    }

    pub async fn acquire(&self, timeout: Duration) -> Result<DbConnectionPermit, DbActionError> {
        let deadline = Instant::now() + timeout;
        let exec_wait = deadline.saturating_duration_since(Instant::now());
        let execution =
            tokio::time::timeout(exec_wait, Arc::clone(&self.execution).acquire_owned())
                .await
                .map_err(|_| DbActionError::StatementTimeout)?
                .map_err(|_| DbActionError::DependencyUnavailable)?;
        let worker_wait = deadline.saturating_duration_since(Instant::now());
        let worker = tokio::time::timeout(worker_wait, Arc::clone(&self.worker).acquire_owned())
            .await
            .map_err(|_| DbActionError::StatementTimeout)?
            .map_err(|_| DbActionError::DependencyUnavailable)?;
        Ok(DbConnectionPermit {
            _execution: execution,
            _worker: worker,
        })
    }
}

/// Active semaphore permits held for one DB connection lifetime.
pub struct DbConnectionPermit {
    _execution: OwnedSemaphorePermit,
    _worker: OwnedSemaphorePermit,
}

/// Output of a read-mode DB node execution.
#[derive(Clone, Debug, Eq, PartialEq)]
pub enum DbReadOutcome {
    Rows {
        rows: Vec<Value>,
        byte_length: usize,
    },
    FirstRow {
        row: Option<Map<String, Value>>,
        byte_length: usize,
    },
    Scalar {
        value: Value,
        byte_length: usize,
    },
    ArtifactJsonl {
        bytes: Vec<u8>,
        row_count: usize,
    },
}

/// Output of a committed write-mode DB transaction.
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct DbWriteOutcome {
    pub affected_counts: Vec<u64>,
    pub session_id: u64,
}

/// Result of bounded write-transaction reconciliation (T-5E §3.3).
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum DbReconcileOutcome {
    /// Marker row is present in `<marker_table>`: transaction committed.
    Committed,
    /// Backend session is gone and marker row is absent: safe to retry.
    VerifiedNoEffect,
    /// Marker table does not exist (`42P01` / `1146`).
    MarkerTableMissing,
    /// Session still alive past the 60 s bound or table/session list unreadable.
    Undecidable,
}

/// Public DB Action SQL client wrapping the hardened egress-guarded `SqlClient`.
pub struct DbActionSqlClient {
    inner: SqlClient,
    dialect: DbActionDialect,
}

impl DbActionSqlClient {
    /// Construct a DB Action client from a verified frozen rule snapshot.
    pub fn from_frozen_rule(
        rule: &DbActionFrozenRuleV1,
        private_permits: Arc<PermitSet>,
        egress: Arc<RunEgress>,
    ) -> Result<Self, DbActionError> {
        let settings = rule.to_sql_toolkit_settings();
        let config =
            SqlToolkitConfig::parse(&settings).map_err(|_| DbActionError::InvalidConfiguration)?;
        Ok(Self {
            inner: SqlClient::new(config, private_permits, egress),
            dialect: rule.dialect(),
        })
    }

    /// Execute one read-mode statement inside `BEGIN READ ONLY` (PostgreSQL) or
    /// `START TRANSACTION READ ONLY` (MySQL) with strictly typed `.bind()`.
    pub async fn execute_read(
        &self,
        sql: &str,
        params: &[BoundDbParam],
        result_contract: &DbResultContract,
        timeout: Duration,
        limits: &DbConnectionLimits,
    ) -> Result<DbReadOutcome, DbActionError> {
        self.execute_read_inner(sql, params, result_contract, timeout, limits, true)
            .await
    }

    /// Test-only seam bypassing lexical read-only classification to prove the
    /// database's `READ ONLY` transaction itself enforces read-only (T-5E §5).
    #[cfg(any(test, feature = "test-support"))]
    pub async fn execute_read_bypassing_lexer(
        &self,
        sql: &str,
        params: &[BoundDbParam],
        result_contract: &DbResultContract,
        timeout: Duration,
        limits: &DbConnectionLimits,
    ) -> Result<DbReadOutcome, DbActionError> {
        self.execute_read_inner(sql, params, result_contract, timeout, limits, false)
            .await
    }

    async fn execute_read_inner(
        &self,
        sql: &str,
        params: &[BoundDbParam],
        result_contract: &DbResultContract,
        timeout: Duration,
        limits: &DbConnectionLimits,
        enforce_read_only_lex: bool,
    ) -> Result<DbReadOutcome, DbActionError> {
        let admitted = admit_db_node_statement(
            sql,
            self.inner.config().dialect(),
            DbActionMode::Read,
            params.len(),
            enforce_read_only_lex,
        )
        .map_err(map_lex_error)?;
        let stmt_timeout = timeout.min(Duration::from_millis(DB_STATEMENT_TIMEOUT_MS));
        let connect_wait = stmt_timeout.min(Duration::from_millis(DB_CONNECT_TIMEOUT_MS));
        let _permit = limits.acquire(connect_wait).await?;

        match self.inner.config().dialect() {
            SqlDialect::Postgres => {
                let mut connection = self
                    .inner
                    .connect_postgres()
                    .await
                    .map_err(map_client_error)?;
                let outcome = execute_pg_read(
                    &mut connection,
                    admitted.as_str(),
                    params,
                    result_contract,
                    stmt_timeout,
                )
                .await;
                close_connection(connection).await;
                outcome
            }
            SqlDialect::MySql => {
                let mut connection = self.inner.connect_mysql().await.map_err(map_client_error)?;
                let outcome = match configure_mysql_session(&mut connection).await {
                    Ok(()) => {
                        execute_mysql_read(
                            &mut connection,
                            admitted.as_str(),
                            params,
                            result_contract,
                            stmt_timeout,
                        )
                        .await
                    }
                    Err(err) => Err(map_client_error(err)),
                };
                close_connection(connection).await;
                outcome
            }
        }
    }

    /// Execute `1..=16` statements plus an atomic `<marker_table>` INSERT inside
    /// a single transaction. Invokes `on_session_started(session_id)` AFTER
    /// `BEGIN` + marker-table preflight and strictly BEFORE statement 1 runs.
    #[allow(
        clippy::too_many_arguments,
        reason = "Explicitly separate statements, marker, effect identity, budget, limits, and journal hook."
    )]
    pub async fn execute_write<F, Fut>(
        &self,
        statements: &[(&str, &[BoundDbParam])],
        marker_table: &str,
        effect_id_hex: &str,
        tx_timeout: Duration,
        limits: &DbConnectionLimits,
        on_session_started: F,
    ) -> Result<DbWriteOutcome, DbActionError>
    where
        F: FnOnce(u64) -> Fut + Send,
        Fut: Future<Output = Result<(), DbActionError>> + Send,
    {
        if statements.is_empty() || statements.len() > MAX_DB_STATEMENTS {
            return Err(DbActionError::InvalidInput);
        }
        let quoted_marker = quote_marker_table(marker_table, self.dialect)?;
        for (sql, params) in statements {
            admit_db_node_statement(
                sql,
                self.inner.config().dialect(),
                DbActionMode::Write,
                params.len(),
                true,
            )
            .map_err(map_lex_error)?;
        }
        let budget = tx_timeout.min(Duration::from_millis(DB_WRITE_TRANSACTION_TIMEOUT_MS));
        let connect_wait = budget.min(CONNECT_TIMEOUT);
        let _permit = limits.acquire(connect_wait).await?;

        match self.inner.config().dialect() {
            SqlDialect::Postgres => {
                let mut connection = self
                    .inner
                    .connect_postgres()
                    .await
                    .map_err(map_client_error)?;
                let outcome = execute_pg_write(
                    &mut connection,
                    statements,
                    &quoted_marker,
                    effect_id_hex,
                    budget,
                    on_session_started,
                )
                .await;
                close_connection(connection).await;
                outcome
            }
            SqlDialect::MySql => {
                let mut connection = self.inner.connect_mysql().await.map_err(map_client_error)?;
                let outcome = match configure_mysql_session(&mut connection).await {
                    Ok(()) => {
                        execute_mysql_write(
                            &mut connection,
                            statements,
                            &quoted_marker,
                            effect_id_hex,
                            budget,
                            on_session_started,
                        )
                        .await
                    }
                    Err(err) => Err(map_client_error(err)),
                };
                close_connection(connection).await;
                outcome
            }
        }
    }

    /// Bounded `<= 60s` session-gone wait (`pg_stat_activity` /
    /// `information_schema.PROCESSLIST`) followed by marker-table verification.
    pub async fn reconcile_write(
        &self,
        marker_table: &str,
        effect_id_hex: &str,
        session_id: Option<u64>,
        max_wait: Duration,
        limits: &DbConnectionLimits,
    ) -> Result<DbReconcileOutcome, DbActionError> {
        let quoted_marker = quote_marker_table(marker_table, self.dialect)?;
        let wait_bound = max_wait.min(Duration::from_millis(DB_RECONCILE_SESSION_WAIT_MS));
        let deadline = Instant::now() + wait_bound;
        let connect_wait = wait_bound.min(CONNECT_TIMEOUT);
        let Ok(_permit) = limits.acquire(connect_wait).await else {
            return Ok(DbReconcileOutcome::Undecidable);
        };

        match self.inner.config().dialect() {
            SqlDialect::Postgres => {
                let Ok(mut connection) = self.inner.connect_postgres().await else {
                    return Ok(DbReconcileOutcome::Undecidable);
                };
                let outcome = reconcile_pg_write(
                    &mut connection,
                    &quoted_marker,
                    effect_id_hex,
                    session_id,
                    deadline,
                )
                .await;
                close_connection(connection).await;
                Ok(outcome)
            }
            SqlDialect::MySql => {
                let Ok(mut connection) = self.inner.connect_mysql().await else {
                    return Ok(DbReconcileOutcome::Undecidable);
                };
                let outcome = reconcile_mysql_write(
                    &mut connection,
                    &quoted_marker,
                    effect_id_hex,
                    session_id,
                    deadline,
                )
                .await;
                close_connection(connection).await;
                Ok(outcome)
            }
        }
    }
}

async fn execute_pg_read(
    connection: &mut sqlx::PgConnection,
    sql: &str,
    params: &[BoundDbParam],
    result_contract: &DbResultContract,
    timeout: Duration,
) -> Result<DbReadOutcome, DbActionError> {
    let mut tx = tokio::time::timeout(PREPARE_TIMEOUT, connection.begin_with("BEGIN READ ONLY"))
        .await
        .map_err(|_| DbActionError::StatementTimeout)?
        .map_err(|err| map_pg_or_mysql_error(&err, true))?;
    let prepared = prepare_statement(&mut tx, sql)
        .await
        .map_err(map_client_error)?;
    validate_pg_columns(prepared.columns()).map_err(|e| map_project_error(e.code()))?;
    let query = build_pg_query(sql, params)?;

    let operation = async {
        let mut stream = query.fetch(&mut *tx);
        collect_read_rows(result_contract, &mut stream, |row| {
            project_pg_row(row).map_err(|e| map_project_error(e.code()))
        })
        .await
    };
    let outcome = tokio::time::timeout(timeout, operation)
        .await
        .map_err(|_| DbActionError::StatementTimeout)?;
    let _ = tokio::time::timeout(PREPARE_TIMEOUT, tx.rollback()).await;
    outcome
}

async fn execute_mysql_read(
    connection: &mut sqlx::MySqlConnection,
    sql: &str,
    params: &[BoundDbParam],
    result_contract: &DbResultContract,
    timeout: Duration,
) -> Result<DbReadOutcome, DbActionError> {
    let mut tx = tokio::time::timeout(
        PREPARE_TIMEOUT,
        connection.begin_with("START TRANSACTION READ ONLY"),
    )
    .await
    .map_err(|_| DbActionError::StatementTimeout)?
    .map_err(|err| map_pg_or_mysql_error(&err, true))?;
    let prepared = prepare_statement(&mut tx, sql)
        .await
        .map_err(map_client_error)?;
    validate_mysql_columns(prepared.columns()).map_err(|e| map_project_error(e.code()))?;
    let query = build_mysql_query(sql, params)?;

    let operation = async {
        let mut stream = query.fetch(&mut *tx);
        collect_read_rows(result_contract, &mut stream, |row| {
            project_mysql_row(row).map_err(|e| map_project_error(e.code()))
        })
        .await
    };
    let outcome = tokio::time::timeout(timeout, operation)
        .await
        .map_err(|_| DbActionError::StatementTimeout)?;
    let _ = tokio::time::timeout(PREPARE_TIMEOUT, tx.rollback()).await;
    outcome
}

#[allow(
    clippy::too_many_lines,
    reason = "Keep bounded row/byte/artifact streaming enforcement cohesive in one loop."
)]
async fn collect_read_rows<R, S, F>(
    contract: &DbResultContract,
    stream: &mut S,
    project: F,
) -> Result<DbReadOutcome, DbActionError>
where
    S: futures::Stream<Item = Result<R, sqlx::Error>> + Unpin,
    F: Fn(&R) -> Result<Map<String, Value>, DbActionError>,
{
    match contract.mode {
        DbResultMode::Rows => {
            let max_rows = contract
                .max_rows
                .unwrap_or(MAX_DB_INLINE_ROWS)
                .min(MAX_DB_INLINE_ROWS);
            let mut rows = Vec::new();
            let mut byte_length = 2usize; // "[]"
            while let Some(item) = stream.next().await {
                let row = item.map_err(|err| map_pg_or_mysql_error(&err, true))?;
                if rows.len() >= max_rows {
                    return Err(DbActionError::ResultTooLarge);
                }
                let projected = Value::Object(project(&row)?);
                let item_bytes = serde_json::to_vec(&projected)
                    .map_err(|_| DbActionError::InvalidResponse)?
                    .len();
                byte_length = byte_length
                    .checked_add(item_bytes + usize::from(!rows.is_empty()))
                    .ok_or(DbActionError::ResultTooLarge)?;
                if byte_length > MAX_DB_INLINE_OUTPUT_BYTES {
                    return Err(DbActionError::ResultTooLarge);
                }
                rows.push(projected);
            }
            Ok(DbReadOutcome::Rows { rows, byte_length })
        }
        DbResultMode::FirstRow => {
            let Some(first) = stream.next().await else {
                return Ok(DbReadOutcome::FirstRow {
                    row: None,
                    byte_length: 4,
                });
            };
            let row = first.map_err(|err| map_pg_or_mysql_error(&err, true))?;
            let map = project(&row)?;
            let byte_length = serde_json::to_vec(&map)
                .map_err(|_| DbActionError::InvalidResponse)?
                .len();
            if byte_length > MAX_DB_INLINE_OUTPUT_BYTES {
                return Err(DbActionError::ResultTooLarge);
            }
            Ok(DbReadOutcome::FirstRow {
                row: Some(map),
                byte_length,
            })
        }
        DbResultMode::Scalar => {
            let Some(first) = stream.next().await else {
                return Ok(DbReadOutcome::Scalar {
                    value: Value::Null,
                    byte_length: 4,
                });
            };
            let row = first.map_err(|err| map_pg_or_mysql_error(&err, true))?;
            let map = project(&row)?;
            if map.len() != 1 {
                return Err(DbActionError::InvalidInput);
            }
            if let Some(second) = stream.next().await {
                let _ = second.map_err(|err| map_pg_or_mysql_error(&err, true))?;
                return Err(DbActionError::InvalidInput);
            }
            let value = map.into_values().next().unwrap_or(Value::Null);
            let byte_length = serde_json::to_vec(&value)
                .map_err(|_| DbActionError::InvalidResponse)?
                .len();
            if byte_length > MAX_DB_INLINE_OUTPUT_BYTES {
                return Err(DbActionError::ResultTooLarge);
            }
            Ok(DbReadOutcome::Scalar { value, byte_length })
        }
        DbResultMode::Artifact => Err(DbActionError::InvalidConfiguration),
        DbResultMode::AffectedCounts => Err(DbActionError::InvalidInput),
    }
}

fn validate_write_params(statements: &[(&str, &[BoundDbParam])]) -> Result<(), DbActionError> {
    for (_, params) in statements {
        for param in *params {
            if let BoundDbParam::Numeric(Some(text)) = param {
                BigDecimal::from_str(text).map_err(|_| DbActionError::InvalidInput)?;
            }
        }
    }
    Ok(())
}

fn marker_preflight_sql(quoted_marker: &str) -> String {
    format!("SELECT effect_id FROM {quoted_marker} WHERE 1 = 0")
}

async fn execute_pg_write<F, Fut>(
    connection: &mut sqlx::PgConnection,
    statements: &[(&str, &[BoundDbParam])],
    quoted_marker: &str,
    effect_id_hex: &str,
    budget: Duration,
    on_session_started: F,
) -> Result<DbWriteOutcome, DbActionError>
where
    F: FnOnce(u64) -> Fut + Send,
    Fut: Future<Output = Result<(), DbActionError>> + Send,
{
    validate_write_params(statements)?;
    let deadline = Instant::now() + budget;
    let mut tx = begin_transaction(connection)
        .await
        .map_err(map_client_error)?;

    // Capture backend PID and preflight marker table existence BEFORE any write.
    let pid: i64 = tokio::time::timeout(
        PREPARE_TIMEOUT.min(deadline.saturating_duration_since(Instant::now())),
        sqlx::query_scalar::<Postgres, i64>("SELECT pg_backend_pid()::bigint")
            .persistent(false)
            .fetch_one(&mut *tx),
    )
    .await
    .map_err(|_| DbActionError::StatementTimeout)?
    .map_err(|err| map_pg_or_mysql_error(&err, false))?;
    let session_id = u64::try_from(pid).map_err(|_| DbActionError::InvalidResponse)?;

    let preflight_sql = marker_preflight_sql(quoted_marker);
    if let Err(err) = tokio::time::timeout(
        PREPARE_TIMEOUT.min(deadline.saturating_duration_since(Instant::now())),
        sqlx::query(sqlx::AssertSqlSafe(preflight_sql))
            .persistent(false)
            .fetch_optional(&mut *tx),
    )
    .await
    .map_err(|_| DbActionError::StatementTimeout)?
    {
        let mapped = if is_marker_table_missing(&err) {
            DbActionError::MarkerTableMissing
        } else {
            map_pg_or_mysql_error(&err, false)
        };
        let _ = tokio::time::timeout(PREPARE_TIMEOUT, tx.rollback()).await;
        return Err(mapped);
    }

    // Durably persist session_id in the Worker journal BEFORE running statement 1.
    if let Err(err) = on_session_started(session_id).await {
        let _ = tokio::time::timeout(PREPARE_TIMEOUT, tx.rollback()).await;
        return Err(err);
    }

    let mut affected_counts = Vec::with_capacity(statements.len());
    for (sql, params) in statements {
        let remaining = deadline.saturating_duration_since(Instant::now());
        if remaining.is_zero() {
            return Err(DbActionError::UnknownOutcome);
        }
        let step_timeout = remaining.min(Duration::from_millis(DB_STATEMENT_TIMEOUT_MS));
        let query = build_pg_query(sql, params)?;
        match tokio::time::timeout(step_timeout, query.execute(&mut *tx)).await {
            Ok(Ok(done)) => affected_counts.push(done.rows_affected()),
            Ok(Err(err)) => {
                if err.as_database_error().is_some()
                    && tokio::time::timeout(PREPARE_TIMEOUT, tx.rollback())
                        .await
                        .is_ok_and(|res| res.is_ok())
                {
                    return Err(map_pg_or_mysql_error(&err, false));
                }
                return Err(DbActionError::UnknownOutcome);
            }
            Err(_) => return Err(DbActionError::UnknownOutcome),
        }
    }

    // Insert effect marker in the SAME transaction.
    let remaining = deadline.saturating_duration_since(Instant::now());
    if remaining.is_zero() {
        return Err(DbActionError::UnknownOutcome);
    }
    let marker_sql = format!("INSERT INTO {quoted_marker} (effect_id) VALUES ($1)");
    match tokio::time::timeout(
        remaining.min(Duration::from_millis(DB_STATEMENT_TIMEOUT_MS)),
        sqlx::query(sqlx::AssertSqlSafe(marker_sql))
            .persistent(false)
            .bind(effect_id_hex)
            .execute(&mut *tx),
    )
    .await
    {
        Ok(Ok(_)) => {}
        Ok(Err(err)) if is_marker_table_missing(&err) => {
            let _ = tokio::time::timeout(PREPARE_TIMEOUT, tx.rollback()).await;
            return Err(DbActionError::MarkerTableMissing);
        }
        _ => return Err(DbActionError::UnknownOutcome),
    }

    let commit_timeout = deadline.saturating_duration_since(Instant::now());
    if commit_timeout.is_zero() {
        return Err(DbActionError::UnknownOutcome);
    }
    match tokio::time::timeout(commit_timeout, tx.commit()).await {
        Ok(Ok(())) => Ok(DbWriteOutcome {
            affected_counts,
            session_id,
        }),
        _ => Err(DbActionError::UnknownOutcome),
    }
}

async fn execute_mysql_write<F, Fut>(
    connection: &mut sqlx::MySqlConnection,
    statements: &[(&str, &[BoundDbParam])],
    quoted_marker: &str,
    effect_id_hex: &str,
    budget: Duration,
    on_session_started: F,
) -> Result<DbWriteOutcome, DbActionError>
where
    F: FnOnce(u64) -> Fut + Send,
    Fut: Future<Output = Result<(), DbActionError>> + Send,
{
    validate_write_params(statements)?;
    let deadline = Instant::now() + budget;
    let mut tx = begin_transaction(connection)
        .await
        .map_err(map_client_error)?;

    let session_id: u64 = tokio::time::timeout(
        PREPARE_TIMEOUT.min(deadline.saturating_duration_since(Instant::now())),
        sqlx::query_scalar::<MySql, u64>("SELECT CAST(CONNECTION_ID() AS UNSIGNED)")
            .persistent(false)
            .fetch_one(&mut *tx),
    )
    .await
    .map_err(|_| DbActionError::StatementTimeout)?
    .map_err(|err| map_pg_or_mysql_error(&err, false))?;

    let preflight_sql = marker_preflight_sql(quoted_marker);
    if let Err(err) = tokio::time::timeout(
        PREPARE_TIMEOUT.min(deadline.saturating_duration_since(Instant::now())),
        sqlx::query(sqlx::AssertSqlSafe(preflight_sql))
            .persistent(false)
            .fetch_optional(&mut *tx),
    )
    .await
    .map_err(|_| DbActionError::StatementTimeout)?
    {
        let mapped = if is_marker_table_missing(&err) {
            DbActionError::MarkerTableMissing
        } else {
            map_pg_or_mysql_error(&err, false)
        };
        let _ = tokio::time::timeout(PREPARE_TIMEOUT, tx.rollback()).await;
        return Err(mapped);
    }

    if let Err(err) = on_session_started(session_id).await {
        let _ = tokio::time::timeout(PREPARE_TIMEOUT, tx.rollback()).await;
        return Err(err);
    }

    let mut affected_counts = Vec::with_capacity(statements.len());
    for (sql, params) in statements {
        let remaining = deadline.saturating_duration_since(Instant::now());
        if remaining.is_zero() {
            return Err(DbActionError::UnknownOutcome);
        }
        let step_timeout = remaining.min(Duration::from_millis(DB_STATEMENT_TIMEOUT_MS));
        let query = build_mysql_query(sql, params)?;
        match tokio::time::timeout(step_timeout, query.execute(&mut *tx)).await {
            Ok(Ok(done)) => affected_counts.push(done.rows_affected()),
            Ok(Err(err)) => {
                if err.as_database_error().is_some()
                    && tokio::time::timeout(PREPARE_TIMEOUT, tx.rollback())
                        .await
                        .is_ok_and(|res| res.is_ok())
                {
                    return Err(map_pg_or_mysql_error(&err, false));
                }
                return Err(DbActionError::UnknownOutcome);
            }
            Err(_) => return Err(DbActionError::UnknownOutcome),
        }
    }

    let remaining = deadline.saturating_duration_since(Instant::now());
    if remaining.is_zero() {
        return Err(DbActionError::UnknownOutcome);
    }
    let marker_sql = format!("INSERT INTO {quoted_marker} (effect_id) VALUES (?)");
    match tokio::time::timeout(
        remaining.min(Duration::from_millis(DB_STATEMENT_TIMEOUT_MS)),
        sqlx::query(sqlx::AssertSqlSafe(marker_sql))
            .persistent(false)
            .bind(effect_id_hex)
            .execute(&mut *tx),
    )
    .await
    {
        Ok(Ok(_)) => {}
        Ok(Err(err)) if is_marker_table_missing(&err) => {
            let _ = tokio::time::timeout(PREPARE_TIMEOUT, tx.rollback()).await;
            return Err(DbActionError::MarkerTableMissing);
        }
        _ => return Err(DbActionError::UnknownOutcome),
    }

    let commit_timeout = deadline.saturating_duration_since(Instant::now());
    if commit_timeout.is_zero() {
        return Err(DbActionError::UnknownOutcome);
    }
    match tokio::time::timeout(commit_timeout, tx.commit()).await {
        Ok(Ok(())) => Ok(DbWriteOutcome {
            affected_counts,
            session_id,
        }),
        _ => Err(DbActionError::UnknownOutcome),
    }
}

async fn reconcile_pg_write(
    connection: &mut sqlx::PgConnection,
    quoted_marker: &str,
    effect_id_hex: &str,
    session_id: Option<u64>,
    deadline: Instant,
) -> DbReconcileOutcome {
    if let Some(sid) = session_id {
        let Ok(pid) = i64::try_from(sid) else {
            return DbReconcileOutcome::Undecidable;
        };
        let mut backoff = Duration::from_millis(200);
        loop {
            let remaining = deadline.saturating_duration_since(Instant::now());
            let query_timeout = remaining.min(PREPARE_TIMEOUT);
            if query_timeout.is_zero() {
                return DbReconcileOutcome::Undecidable;
            }
            match tokio::time::timeout(
                query_timeout,
                sqlx::query_scalar::<Postgres, bool>(
                    "SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE pid = $1)",
                )
                .persistent(false)
                .bind(pid)
                .fetch_one(&mut *connection),
            )
            .await
            {
                Ok(Ok(false)) => break,
                Ok(Ok(true)) => {
                    let sleep_for = backoff.min(deadline.saturating_duration_since(Instant::now()));
                    if sleep_for.is_zero() {
                        return DbReconcileOutcome::Undecidable;
                    }
                    tokio::time::sleep(sleep_for).await;
                    backoff = (backoff * 2).min(Duration::from_secs(1));
                }
                _ => return DbReconcileOutcome::Undecidable,
            }
        }
    }

    let marker_sql = format!("SELECT 1 FROM {quoted_marker} WHERE effect_id = $1 LIMIT 1");
    let query_timeout = deadline
        .saturating_duration_since(Instant::now())
        .max(Duration::from_secs(1))
        .min(PREPARE_TIMEOUT);
    match tokio::time::timeout(
        query_timeout,
        sqlx::query_scalar::<Postgres, i32>(sqlx::AssertSqlSafe(marker_sql))
            .persistent(false)
            .bind(effect_id_hex)
            .fetch_optional(&mut *connection),
    )
    .await
    {
        Ok(Ok(Some(_))) => DbReconcileOutcome::Committed,
        Ok(Ok(None)) => DbReconcileOutcome::VerifiedNoEffect,
        Ok(Err(err)) if is_marker_table_missing(&err) => DbReconcileOutcome::MarkerTableMissing,
        _ => DbReconcileOutcome::Undecidable,
    }
}

async fn reconcile_mysql_write(
    connection: &mut sqlx::MySqlConnection,
    quoted_marker: &str,
    effect_id_hex: &str,
    session_id: Option<u64>,
    deadline: Instant,
) -> DbReconcileOutcome {
    if let Some(sid) = session_id {
        let mut backoff = Duration::from_millis(200);
        loop {
            let remaining = deadline.saturating_duration_since(Instant::now());
            let query_timeout = remaining.min(PREPARE_TIMEOUT);
            if query_timeout.is_zero() {
                return DbReconcileOutcome::Undecidable;
            }
            match tokio::time::timeout(
                query_timeout,
                sqlx::query_scalar::<MySql, i64>(
                    "SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE ID = ?",
                )
                .persistent(false)
                .bind(sid)
                .fetch_one(&mut *connection),
            )
            .await
            {
                Ok(Ok(0)) => break,
                Ok(Ok(_)) => {
                    let sleep_for = backoff.min(deadline.saturating_duration_since(Instant::now()));
                    if sleep_for.is_zero() {
                        return DbReconcileOutcome::Undecidable;
                    }
                    tokio::time::sleep(sleep_for).await;
                    backoff = (backoff * 2).min(Duration::from_secs(1));
                }
                _ => return DbReconcileOutcome::Undecidable,
            }
        }
    }

    let marker_sql = format!("SELECT 1 FROM {quoted_marker} WHERE effect_id = ? LIMIT 1");
    let query_timeout = deadline
        .saturating_duration_since(Instant::now())
        .max(Duration::from_secs(1))
        .min(PREPARE_TIMEOUT);
    match tokio::time::timeout(
        query_timeout,
        sqlx::query_scalar::<MySql, i32>(sqlx::AssertSqlSafe(marker_sql))
            .persistent(false)
            .bind(effect_id_hex)
            .fetch_optional(&mut *connection),
    )
    .await
    {
        Ok(Ok(Some(_))) => DbReconcileOutcome::Committed,
        Ok(Ok(None)) => DbReconcileOutcome::VerifiedNoEffect,
        Ok(Err(err)) if is_marker_table_missing(&err) => DbReconcileOutcome::MarkerTableMissing,
        _ => DbReconcileOutcome::Undecidable,
    }
}

fn build_pg_query<'a>(
    sql: &'a str,
    params: &'a [BoundDbParam],
) -> Result<sqlx::query::Query<'a, Postgres, PgArguments>, DbActionError> {
    let mut query = sqlx::query::<Postgres>(sqlx::AssertSqlSafe(sql)).persistent(false);
    for param in params {
        query = match param {
            BoundDbParam::Text(opt) => query.bind(opt.as_deref()),
            BoundDbParam::Int8(opt) => query.bind(*opt),
            BoundDbParam::Numeric(opt) => {
                let parsed = match opt {
                    Some(text) => {
                        Some(BigDecimal::from_str(text).map_err(|_| DbActionError::InvalidInput)?)
                    }
                    None => None,
                };
                query.bind(parsed)
            }
            BoundDbParam::Bool(opt) => query.bind(*opt),
            BoundDbParam::Timestamptz(opt) => query.bind(*opt),
            BoundDbParam::Date(opt) => query.bind(*opt),
            BoundDbParam::Uuid(opt) => query.bind(*opt),
            BoundDbParam::Json(opt) => query.bind(opt.as_ref().map(sqlx::types::Json)),
        };
    }
    Ok(query)
}

fn build_mysql_query<'a>(
    sql: &'a str,
    params: &'a [BoundDbParam],
) -> Result<sqlx::query::Query<'a, MySql, MySqlArguments>, DbActionError> {
    let mut query = sqlx::query::<MySql>(sqlx::AssertSqlSafe(sql)).persistent(false);
    for param in params {
        query = match param {
            BoundDbParam::Text(opt) => query.bind(opt.as_deref()),
            BoundDbParam::Int8(opt) => query.bind(*opt),
            BoundDbParam::Numeric(opt) => {
                let parsed = match opt {
                    Some(text) => {
                        Some(BigDecimal::from_str(text).map_err(|_| DbActionError::InvalidInput)?)
                    }
                    None => None,
                };
                query.bind(parsed)
            }
            BoundDbParam::Bool(opt) => query.bind(*opt),
            BoundDbParam::Timestamptz(opt) => query.bind(*opt),
            BoundDbParam::Date(opt) => query.bind(*opt),
            BoundDbParam::Uuid(opt) => query.bind(opt.map(|u| u.hyphenated().to_string())),
            BoundDbParam::Json(opt) => query.bind(opt.as_ref().map(sqlx::types::Json)),
        };
    }
    Ok(query)
}

fn is_marker_table_missing(error: &sqlx::Error) -> bool {
    error
        .as_database_error()
        .and_then(sqlx::error::DatabaseError::code)
        .is_some_and(|code| matches!(code.as_ref(), "42P01" | "1146" | "42S02"))
}

fn map_pg_or_mysql_error(error: &sqlx::Error, is_read: bool) -> DbActionError {
    if let Some(db) = error.as_database_error() {
        return match db.code().as_deref() {
            Some("25006" | "1792" | "1290") => DbActionError::PolicyDenied,
            Some("57014" | "55P03" | "3024" | "1205") => DbActionError::StatementTimeout,
            Some("28P01" | "28000" | "1045") => DbActionError::Authentication,
            Some("42501" | "42000" | "1044" | "1142" | "1143") => DbActionError::Authorization,
            Some("3D000" | "1049") => DbActionError::NotFound,
            Some("40001" | "40P01" | "1213") => DbActionError::DependencyUnavailable,
            _ => DbActionError::InvalidInput,
        };
    }
    match error {
        sqlx::Error::Configuration(_) | sqlx::Error::InvalidArgument(_) | sqlx::Error::Tls(_) => {
            DbActionError::InvalidConfiguration
        }
        sqlx::Error::Io(_) | sqlx::Error::Protocol(_) | sqlx::Error::WorkerCrashed => {
            if is_read {
                DbActionError::DependencyUnavailable
            } else {
                DbActionError::UnknownOutcome
            }
        }
        _ => DbActionError::InvalidResponse,
    }
}

const fn map_lex_error(error: SqlLexError) -> DbActionError {
    match error {
        SqlLexError::ReadOnlyViolation | SqlLexError::DisallowedStatement => {
            DbActionError::PolicyDenied
        }
        SqlLexError::Invalid
        | SqlLexError::ResourceExhausted
        | SqlLexError::MultipleStatements
        | SqlLexError::TransactionControl
        | SqlLexError::PlaceholderMismatch => DbActionError::InvalidInput,
    }
}

#[allow(
    clippy::needless_pass_by_value,
    reason = "Used directly as `.map_err(map_client_error)` across sqlx connect/session paths."
)]
const fn map_client_error(error: SqlClientError) -> DbActionError {
    match error.code_internal() {
        SqlClientErrorCode::InvalidConfiguration => DbActionError::InvalidConfiguration,
        SqlClientErrorCode::EgressRefused => DbActionError::EgressRefused,
        SqlClientErrorCode::InvalidInput => DbActionError::InvalidInput,
        SqlClientErrorCode::Authentication => DbActionError::Authentication,
        SqlClientErrorCode::Authorization => DbActionError::Authorization,
        SqlClientErrorCode::NotFound => DbActionError::NotFound,
        SqlClientErrorCode::Timeout => DbActionError::StatementTimeout,
        SqlClientErrorCode::DependencyUnavailable => DbActionError::DependencyUnavailable,
        SqlClientErrorCode::InvalidResponse => DbActionError::InvalidResponse,
        SqlClientErrorCode::ResourceExhausted => DbActionError::ResultTooLarge,
        SqlClientErrorCode::UnsupportedType => DbActionError::UnsupportedType,
        SqlClientErrorCode::UnknownOutcome => DbActionError::UnknownOutcome,
    }
}

const fn map_project_error(code: ProjectErrorCode) -> DbActionError {
    match code {
        ProjectErrorCode::InvalidResponse => DbActionError::InvalidResponse,
        ProjectErrorCode::ResourceExhausted => DbActionError::ResultTooLarge,
        ProjectErrorCode::UnsupportedType => DbActionError::UnsupportedType,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[tokio::test]
    async fn per_execution_connection_semaphore_caps_at_4_and_5th_waits_until_release() {
        let limits =
            DbConnectionLimits::for_execution(DbConnectionLimits::default_worker_semaphore());
        let p1 = limits.acquire(Duration::from_secs(1)).await.expect("p1");
        let p2 = limits.acquire(Duration::from_secs(1)).await.expect("p2");
        let p3 = limits.acquire(Duration::from_secs(1)).await.expect("p3");
        let p4 = limits.acquire(Duration::from_secs(1)).await.expect("p4");

        // 5th times out cleanly while 4 are held.
        let fifth_timeout = limits.acquire(Duration::from_millis(30)).await;
        assert_eq!(fifth_timeout.err(), Some(DbActionError::StatementTimeout));

        // Releasing one unblocks the waiting 5th without failing.
        let limits_clone = limits.clone();
        let waiter =
            tokio::spawn(async move { limits_clone.acquire(Duration::from_secs(2)).await.is_ok() });
        tokio::time::sleep(Duration::from_millis(20)).await;
        drop(p1);
        assert!(waiter.await.expect("join"));
        drop((p2, p3, p4));
    }

    #[tokio::test]
    async fn per_worker_connection_semaphore_caps_at_32_across_executions() {
        let worker = DbConnectionLimits::default_worker_semaphore();
        let mut held = Vec::new();
        for _ in 0..8 {
            let exec = DbConnectionLimits::for_execution(Arc::clone(&worker));
            for _ in 0..4 {
                held.push(exec.acquire(Duration::from_secs(1)).await.expect("permit"));
            }
        }
        assert_eq!(held.len(), MAX_DB_CONNECTIONS_PER_WORKER);
        let ninth_exec = DbConnectionLimits::for_execution(Arc::clone(&worker));
        assert_eq!(
            ninth_exec.acquire(Duration::from_millis(30)).await.err(),
            Some(DbActionError::StatementTimeout)
        );
        drop(held);
    }

    #[test]
    fn no_bind_free_execute_on_db_action_driver_path() {
        // Every user SQL query in the production code of this module goes through
        // build_pg_query / build_mysql_query which bind every parameter via `.bind(...)`.
        let prod = include_str!("db_action_driver.rs")
            .split("#[cfg(test)]")
            .next()
            .expect("production section");
        assert!(prod.contains("build_pg_query"));
        assert!(prod.contains("build_mysql_query"));
        assert!(!prod.contains("statement.query().fetch"));
        assert!(!prod.contains("statement.query().execute"));
    }

    #[derive(Debug)]
    struct FakeDbError {
        code: &'static str,
    }

    impl std::fmt::Display for FakeDbError {
        fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
            f.write_str("fake db error")
        }
    }

    impl std::error::Error for FakeDbError {}

    impl sqlx::error::DatabaseError for FakeDbError {
        #[allow(
            clippy::unnecessary_literal_bound,
            reason = "Trait signature sqlx::error::DatabaseError::message requires &str."
        )]
        fn message(&self) -> &str {
            "fake db error"
        }

        fn code(&self) -> Option<std::borrow::Cow<'_, str>> {
            Some(std::borrow::Cow::Borrowed(self.code))
        }

        fn as_error(&self) -> &(dyn std::error::Error + Send + Sync + 'static) {
            self
        }

        fn as_error_mut(&mut self) -> &mut (dyn std::error::Error + Send + Sync + 'static) {
            self
        }

        fn into_error(self: Box<Self>) -> Box<dyn std::error::Error + Send + Sync + 'static> {
            self
        }

        fn kind(&self) -> sqlx::error::ErrorKind {
            sqlx::error::ErrorKind::Other
        }
    }

    #[test]
    fn missing_user_table_maps_to_invalid_input_not_marker_table_missing() {
        for code in ["42P01", "1146", "42S02"] {
            let err = sqlx::Error::Database(Box::new(FakeDbError { code }));
            assert!(is_marker_table_missing(&err));
            assert_eq!(
                map_pg_or_mysql_error(&err, true),
                DbActionError::InvalidInput
            );
            assert_eq!(
                map_pg_or_mysql_error(&err, false),
                DbActionError::InvalidInput
            );
        }
        assert_eq!(
            marker_preflight_sql("\"etl\".\"elitea_effects\""),
            "SELECT effect_id FROM \"etl\".\"elitea_effects\" WHERE 1 = 0"
        );
    }

    #[test]
    fn write_param_preflight_validates_all_numeric_values_before_dispatch() {
        let ok_params = [BoundDbParam::Numeric(Some("123.45".to_owned()))];
        let bad_params = [BoundDbParam::Numeric(Some("not-a-number".to_owned()))];
        assert!(validate_write_params(&[("INSERT INTO t VALUES ($1)", &ok_params)]).is_ok());
        assert_eq!(
            validate_write_params(&[
                ("INSERT INTO t VALUES ($1)", &ok_params),
                ("INSERT INTO t2 VALUES ($1)", &bad_params),
            ]),
            Err(DbActionError::InvalidInput)
        );
    }
}
