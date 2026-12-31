//! The `agentstate` pool against a real server: unnamed statements, and a
//! transaction that begins again when the server ended its connections.

use super::pool::begin_counted;
use super::postgres_session_tests::IsolatedPostgres;

const TEST_DATABASE_URL: &str = "ELITEA_TEST_DATABASE_URL";

#[tokio::test]
async fn the_pool_sends_no_named_statements() {
    let Ok(url) = crate::test_pg::database_url_var(TEST_DATABASE_URL) else {
        eprintln!("skipping the pool test: set {TEST_DATABASE_URL}");
        return;
    };
    let database = IsolatedPostgres::create(&url).await;
    let mut connection = database.pool.acquire().await.expect("a connection");
    for round in 0..3_i32 {
        let echoed: i32 = sqlx::query_scalar("SELECT $1::int")
            .bind(round)
            .fetch_one(&mut *connection)
            .await
            .expect("a parameterized statement");
        assert_eq!(echoed, round);
    }
    // Behind PgBouncer in transaction mode a statement the driver named on its
    // connection is unknown to the next server backend. An unnamed one is not
    // kept, so the connection has none.
    let named: i64 = sqlx::query_scalar("SELECT count(*) FROM pg_prepared_statements")
        .fetch_one(&mut *connection)
        .await
        .expect("count the prepared statements");
    assert_eq!(named, 0, "the pool must not name statements");
}

#[tokio::test]
async fn a_transaction_begins_again_after_the_server_ended_every_connection() {
    let Ok(url) = crate::test_pg::database_url_var(TEST_DATABASE_URL) else {
        eprintln!("skipping the pool test: set {TEST_DATABASE_URL}");
        return;
    };
    let database = IsolatedPostgres::create(&url).await;
    // Two idle connections, used a moment ago, as the pool holds them in a run.
    let first = database.pool.acquire().await.expect("first connection");
    let second = database.pool.acquire().await.expect("second connection");
    drop((first, second));
    // A failover: the server ends every connection of the database.
    database.terminate_backends().await;

    let (mut transaction, attempts) = begin_counted(&database.pool, "BEGIN")
        .await
        .expect("the transaction begins on a live connection");
    assert!(
        attempts >= 2,
        "the first attempt met a dead connection (attempts: {attempts})"
    );
    let alive: i32 = sqlx::query_scalar("SELECT 1")
        .fetch_one(&mut *transaction)
        .await
        .expect("a statement in the new transaction");
    assert_eq!(alive, 1);
    transaction.rollback().await.expect("roll back");
}

#[tokio::test]
async fn a_statement_inside_a_transaction_is_never_sent_again() {
    let Ok(url) = crate::test_pg::database_url_var(TEST_DATABASE_URL) else {
        eprintln!("skipping the pool test: set {TEST_DATABASE_URL}");
        return;
    };
    let database = IsolatedPostgres::create(&url).await;
    sqlx::query("CREATE TABLE pool_probe (n INTEGER NOT NULL)")
        .execute(&database.pool)
        .await
        .expect("create the probe table");
    let (mut transaction, _) = begin_counted(&database.pool, "BEGIN").await.expect("begin");
    database.terminate_backends().await;
    // The write may or may not have reached the server before the connection
    // ended; the caller is told, and nothing sends it a second time.
    let written = sqlx::query("INSERT INTO pool_probe (n) VALUES (1)")
        .execute(&mut *transaction)
        .await;
    assert!(written.is_err(), "the connection is gone");
    drop(transaction);
    let (mut reader, _) = begin_counted(&database.pool, "BEGIN")
        .await
        .expect("begin a reader");
    let stored: i64 = sqlx::query_scalar("SELECT count(*) FROM pool_probe")
        .fetch_one(&mut *reader)
        .await
        .expect("count the rows");
    assert_eq!(stored, 0, "an unfinished transaction leaves nothing behind");
}
