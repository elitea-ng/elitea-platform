//! The `agentstate` pool: how it is opened, and how a transaction is begun on
//! it (ADR-0074, S2a).
//!
//! Three properties, each with a reason:
//!
//! - **No named statements.** The pool may sit behind `PgBouncer` in
//!   transaction mode, where two statements of one connection can run on
//!   different server backends. A statement the driver named and cached on its
//!   connection is then unknown to the next backend (`42P05` or `26000`), so
//!   the statement cache is off and every statement is sent unnamed.
//! - **No round trip per checkout for a connection in use.** A connection that
//!   was used a moment ago is handed out as it is; only one that has been idle
//!   for [`PING_AFTER_IDLE`] is tested first, and a dead one is replaced.
//! - **A transaction that could not begin is begun again.** A connection
//!   that died since its last use (a database failover, a reset by a proxy)
//!   fails on the first statement of the transaction, `BEGIN`. Nothing was
//!   sent before it, so the transaction is begun again on another connection.
//!   A failover ends every idle connection at once, so there is one retry per
//!   connection the pool holds, not a single one.
//!
//! The rule for a retry, in one place: only the statement that begins a
//! transaction is retried, and only when the error says the connection is
//! gone. A statement inside a transaction is never retried here, because it
//! may be a write that reached the server: the caller sees the error, the
//! transaction is lost with its connection, and the fenced write path of the
//! session and checkpoint services decides what happens next.

use std::time::{Duration, Instant};

use sqlx::postgres::{PgConnectOptions, PgPoolOptions};
use sqlx::{AssertSqlSafe, Connection as _, PgPool, Postgres, SqlSafeStr as _, Transaction};

/// A pooled connection that has been idle for at least this long is tested
/// (one round trip) before it is handed out. Shorter idle times skip the test.
pub(crate) const PING_AFTER_IDLE: Duration = Duration::from_secs(5);

/// The options of every `agentstate` connection: unnamed statements only.
pub(crate) fn connect_options(options: PgConnectOptions) -> PgConnectOptions {
    options.statement_cache_capacity(0)
}

/// The pool options of the `agentstate` pool.
pub(crate) fn pool_options(max_connections: u32, acquire_timeout: Duration) -> PgPoolOptions {
    PgPoolOptions::new()
        .max_connections(max_connections)
        .acquire_timeout(acquire_timeout)
        .test_before_acquire(false)
        .before_acquire(|connection, metadata| {
            Box::pin(async move {
                if metadata.idle_for >= PING_AFTER_IDLE {
                    connection.ping().await?;
                }
                Ok(true)
            })
        })
}

/// Whether `error` says the connection is gone, so that a statement which was
/// never sent on it may be sent on another. The database codes are the ones of
/// a connection that failed or a server that is shutting down.
pub(crate) fn connection_lost(error: &sqlx::Error) -> bool {
    match error {
        sqlx::Error::Io(_) => true,
        sqlx::Error::Database(database) => matches!(
            database.code().as_deref(),
            Some("08000" | "08003" | "08006" | "57P01" | "57P02" | "57P03")
        ),
        _ => false,
    }
}

/// Begin a transaction with `statement`; a dead connection is replaced and the
/// statement sent again (see the module's rule). The wait for a free
/// connection is recorded.
pub(crate) async fn begin(
    pool: &PgPool,
    statement: &str,
) -> Result<Transaction<'static, Postgres>, sqlx::Error> {
    begin_counted(pool, statement)
        .await
        .map(|(transaction, _)| transaction)
}

/// [`begin`], and how many connections it took. A failover ends every idle
/// connection at once, and a connection that fails is closed when it returns
/// to the pool, so each retry meets one dead connection fewer: at most one
/// retry per connection the pool holds, and one more for a new one.
pub(crate) async fn begin_counted(
    pool: &PgPool,
    statement: &str,
) -> Result<(Transaction<'static, Postgres>, u32), sqlx::Error> {
    let mut retries_left = pool.size();
    let mut attempts = 0_u32;
    loop {
        attempts += 1;
        let waiting = Instant::now();
        let connection = pool.acquire().await?;
        crate::metrics::global().agentstate_acquire_waited(waiting.elapsed());
        let begun = Transaction::begin(
            connection,
            Some(AssertSqlSafe(statement.to_owned()).into_sql_str()),
        )
        .await;
        match begun {
            Ok(transaction) => return Ok((transaction, attempts)),
            Err(error) if retries_left > 0 && connection_lost(&error) => retries_left -= 1,
            Err(error) => return Err(error),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn only_a_lost_connection_is_retried() {
        let reset = sqlx::Error::Io(std::io::Error::from(std::io::ErrorKind::ConnectionReset));
        assert!(connection_lost(&reset));
        assert!(!connection_lost(&sqlx::Error::PoolTimedOut));
        assert!(!connection_lost(&sqlx::Error::RowNotFound));
        assert!(!connection_lost(&sqlx::Error::PoolClosed));
    }
}
