//! ADR-0074 S2a and S2b on real `PostgreSQL`: what a session write skips, and
//! what its capacity check reads.

use std::time::Duration;

use serde_json::json;

use super::runner_view_pg_tests::{Fixture, event};
use crate::state::SessionLimits;

#[tokio::test]
async fn an_event_without_a_state_change_does_not_lock_the_session_row() {
    let limits = SessionLimits {
        writer_lock_timeout: Duration::from_millis(500),
        ..SessionLimits::default()
    };
    let Some(fixture) = Fixture::new(limits).await else {
        return;
    };
    // Another transaction holds the session row for update-without-key: it
    // conflicts with `SELECT ... FOR UPDATE` (what a state merge takes) and
    // not with the key-share lock the event insert takes for its foreign key.
    let mut holder = fixture.db.pool.begin().await.expect("begin the holder");
    sqlx::query(
        "SELECT 1 FROM elitea_runtime.agent_sessions WHERE session_id = 'session-1' \
         FOR NO KEY UPDATE",
    )
    .fetch_one(&mut *holder)
    .await
    .expect("hold the session row");

    fixture
        .append(event("plain", "user"))
        .await
        .expect("an event without a state change merges nothing and waits for nothing");

    let mut changing = event("changing", "agent");
    changing
        .actions
        .state_delta
        .insert("turn".to_owned(), json!(1));
    let refused = fixture
        .append(changing.clone())
        .await
        .expect_err("a state change merges, and waits for the held row");
    assert_eq!(refused.code, "session.storage_unavailable");

    holder.rollback().await.expect("release the holder");
    fixture
        .append(changing)
        .await
        .expect("the state change is written once the row is free");
    fixture.db.pool.close().await;
}
