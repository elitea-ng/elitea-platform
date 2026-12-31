//! ADR-0074 S2a and S2b on real `PostgreSQL`: what a session write skips, and
//! what its capacity check reads.

use std::sync::Arc;
use std::time::Duration;

use adk_rust::session::{AppendEventRequest, DeleteRequest, SessionService as _};
use adk_rust::{Content, Event};
use serde_json::json;

use super::runner_view_pg_tests::{APP, Fixture, Rng, branch_event, control_event, event, marker};
use crate::state::postgres_session_tests::authority_for;
use crate::state::{PostgresSessionService, SessionLimits, TestStateWriterLease};

/// `(next_event_ordinal, event_count, stored_bytes, counted_through_ordinal)`
/// of the session's writer row.
async fn writer_row(fixture: &Fixture) -> (i64, i64, i64, i64) {
    sqlx::query_as::<_, (i64, i64, i64, i64)>(
        "SELECT next_event_ordinal, event_count, stored_bytes, counted_through_ordinal \
         FROM elitea_runtime.agent_session_writers WHERE session_id = 'session-1'",
    )
    .fetch_one(&fixture.db.pool)
    .await
    .expect("read the writer row")
}

/// `(count, bytes)` of the stored events of the session, counted from the events.
async fn stored_totals(fixture: &Fixture) -> (i64, i64) {
    sqlx::query_as::<_, (i64, i64)>(
        "SELECT count(*), COALESCE(sum(payload_bytes), 0)::bigint \
         FROM elitea_runtime.agent_session_events WHERE session_id = 'session-1'",
    )
    .fetch_one(&fixture.db.pool)
    .await
    .expect("count the stored events")
}

/// A writer of the session as a worker of the release before the counters
/// writes: it scans, compares whole payloads and keeps no counter.
async fn earlier_writer(fixture: &Fixture, limits: SessionLimits) -> PostgresSessionService {
    PostgresSessionService::activate(
        fixture.db.pool.clone(),
        authority_for("claim-1", 1, 1, [0x22; 32]),
        limits,
        Arc::new(TestStateWriterLease::current()),
    )
    .await
    .expect("activate the earlier writer")
    .with_counters(false)
}

async fn append_with(
    writer: &PostgresSessionService,
    fixture: &Fixture,
    event: Event,
) -> adk_rust::Result<()> {
    writer
        .append_event_for_identity(AppendEventRequest {
            identity: fixture.identity.clone(),
            event,
        })
        .await
}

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

#[tokio::test]
async fn the_writer_row_counts_every_event_and_each_event_keeps_its_digest() {
    let Some(fixture) = Fixture::new(SessionLimits::default()).await else {
        return;
    };
    for index in 0..5_usize {
        let author = if index % 2 == 0 { "user" } else { "agent" };
        fixture
            .append(event(&format!("e{index}"), author))
            .await
            .expect("append");
    }
    let (next, count, bytes, counted) = writer_row(&fixture).await;
    assert_eq!((next, counted), (6, 6), "exact for the next ordinal");
    assert_eq!((count, bytes), stored_totals(&fixture).await);
    assert_eq!(count, 5);
    let wrong: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM elitea_runtime.agent_session_events \
         WHERE payload_digest IS DISTINCT FROM sha256(convert_to(event_payload, 'UTF8'))",
    )
    .fetch_one(&fixture.db.pool)
    .await
    .expect("compare the digests");
    assert_eq!(wrong, 0, "every digest is the SHA-256 of its payload");
    fixture.db.pool.close().await;
}

#[tokio::test]
async fn a_duplicate_is_known_by_its_digest_and_a_row_without_one_by_its_payload() {
    let Some(fixture) = Fixture::new(SessionLimits::default()).await else {
        return;
    };
    let first = event("dup", "user");
    fixture.append(first.clone()).await.expect("first write");
    fixture
        .append(first.clone())
        .await
        .expect("the same event again changes nothing");
    let mut changed = first.clone();
    changed.set_content(Content::new("user").with_text("a different text"));
    let conflict = fixture
        .append(changed.clone())
        .await
        .expect_err("the same id with another payload conflicts");
    assert_eq!(conflict.code, "session.event_conflict");
    assert_eq!(stored_totals(&fixture).await.0, 1);

    sqlx::query("UPDATE elitea_runtime.agent_session_events SET payload_digest = NULL")
        .execute(&fixture.db.pool)
        .await
        .expect("forget the digest, as a row of an earlier worker");
    fixture
        .append(first)
        .await
        .expect("a row without a digest still recognises its own payload");
    let conflict = fixture
        .append(changed)
        .await
        .expect_err("and still refuses another one");
    assert_eq!(conflict.code, "session.event_conflict");
    fixture.db.pool.close().await;
}

#[tokio::test]
async fn counters_that_stand_behind_never_admit_past_a_cap() {
    let limits = SessionLimits {
        max_events: 4,
        ..SessionLimits::default()
    };
    let Some(fixture) = Fixture::new(limits).await else {
        return;
    };
    let earlier = earlier_writer(&fixture, limits).await;
    for index in 0..4_usize {
        append_with(&earlier, &fixture, event(&format!("old{index}"), "user"))
            .await
            .expect("the earlier writer fills the session");
    }
    let (next, count, _, counted) = writer_row(&fixture).await;
    assert_eq!(
        (next, count, counted),
        (5, 0, 1),
        "the counters stand behind"
    );
    let unmarked: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM elitea_runtime.agent_session_events WHERE payload_digest IS NULL",
    )
    .fetch_one(&fixture.db.pool)
    .await
    .expect("count the events without a digest");
    assert_eq!(unmarked, 4);

    let refused = fixture
        .append(event("fifth", "user"))
        .await
        .expect_err("the cap holds although the counters say the session is empty");
    let earlier_refusal = append_with(&earlier, &fixture, event("fifth", "user"))
        .await
        .expect_err("the earlier writer refuses it too");
    assert_eq!(refused.code, earlier_refusal.code);
    assert_eq!(stored_totals(&fixture).await.0, 4);
    fixture.db.pool.close().await;
}

#[tokio::test]
async fn a_write_counts_the_session_again_when_the_counters_stand_behind() {
    let Some(fixture) = Fixture::new(SessionLimits::default()).await else {
        return;
    };
    let earlier = earlier_writer(&fixture, SessionLimits::default()).await;
    for index in 0..3_usize {
        append_with(&earlier, &fixture, event(&format!("old{index}"), "user"))
            .await
            .expect("earlier write");
    }
    fixture.append(event("new", "agent")).await.expect("write");
    let (next, count, bytes, counted) = writer_row(&fixture).await;
    assert_eq!((next, counted), (5, 5), "exact again");
    assert_eq!((count, bytes), stored_totals(&fixture).await);
    assert_eq!(count, 4);
    fixture.db.pool.close().await;
}

#[tokio::test]
async fn deleting_the_session_starts_the_counters_again() {
    let Some(fixture) = Fixture::new(SessionLimits::default()).await else {
        return;
    };
    for index in 0..3_usize {
        fixture
            .append(event(&format!("e{index}"), "user"))
            .await
            .expect("append");
    }
    fixture
        .service
        .delete(DeleteRequest {
            app_name: APP.to_owned(),
            user_id: "user-1".to_owned(),
            session_id: "session-1".to_owned(),
        })
        .await
        .expect("delete the session");
    let (next, count, bytes, counted) = writer_row(&fixture).await;
    assert_eq!((count, bytes), (0, 0));
    assert_eq!(next, counted, "still exact: no event is left");
    fixture.db.pool.close().await;
}

/// The rows of the event table one capacity decision reads, in a session of
/// 4,000 events: the scan reads every row, the counters read none.
#[tokio::test]
async fn the_capacity_check_of_a_long_session_reads_no_event_row() {
    let Some(fixture) = Fixture::new(SessionLimits::default()).await else {
        return;
    };
    for index in 0..4_000_usize {
        let author = if index % 2 == 0 { "user" } else { "agent" };
        fixture
            .append(event(&format!("e{index}"), author))
            .await
            .expect("append");
    }
    let candidate = event("next", "user");
    let (counted, counted_rows) = fixture
        .service
        .capacity_decision_reading(&candidate, SessionLimits::default(), true)
        .await;
    let (scanned, scanned_rows) = fixture
        .service
        .capacity_decision_reading(&candidate, SessionLimits::default(), false)
        .await;
    eprintln!("S2B_ROWS_READ session_events=4000 with_counters={counted_rows} scan={scanned_rows}");
    assert!(counted.is_ok() && scanned.is_ok());
    assert_eq!(counted_rows, 0, "the counters are read from the writer row");
    assert!(scanned_rows >= 4_000, "the scan reads every event row");
    fixture.db.pool.close().await;
}

fn candidate(rng: &mut Rng, id: &str) -> Event {
    match rng.below(6) {
        0 => event(id, "user"),
        1 => event(id, "agent"),
        2 => control_event(id),
        3 => marker(id, "", None, rng.below(400)),
        4 => marker(id, "", Some("agent"), rng.below(400)),
        _ => branch_event(id, "b1"),
    }
}

/// 10,000 decisions with caps at the edge of the stored totals, over a session
/// written by both kinds of worker (so the counters are exact, then behind):
/// the counters decide as the scan does, with the same error.
#[tokio::test]
async fn counters_decide_like_the_scan_in_ten_thousand_cases() {
    let Some(fixture) = Fixture::new(SessionLimits::default()).await else {
        return;
    };
    let earlier = earlier_writer(&fixture, SessionLimits::default()).await;
    let mut rng = Rng(0xA076_1D64_78BD_642F);
    let (mut stored_events, mut stored_bytes) = (0_i64, 0_i64);
    let (mut admitted, mut refused) = (0_usize, 0_usize);
    for step in 0..10_000_usize {
        if step % 100 == 0 {
            let growth = candidate(&mut rng, &format!("g{step:05}"));
            if rng.below(2) == 0 {
                fixture.append(growth).await.expect("grow");
            } else {
                append_with(&earlier, &fixture, growth)
                    .await
                    .expect("grow, as the earlier worker");
            }
            (stored_events, stored_bytes) = stored_totals(&fixture).await;
        }
        let next = candidate(&mut rng, &format!("c{step:05}"));
        let length = i64::try_from(fixture.service.encoded_event_len(&next)).expect("length");
        let event_cap = usize::try_from(
            (stored_events + 1 + i64::try_from(rng.below(3)).expect("small") - 1).max(1),
        )
        .expect("cap");
        let byte_cap = usize::try_from(
            (stored_bytes + length + i64::try_from(rng.below(5)).expect("small") - 2).max(1),
        )
        .expect("cap");
        let limits = SessionLimits {
            max_events: event_cap,
            max_retained_event_bytes: byte_cap,
            ..SessionLimits::default()
        };
        let (with_counters, _) = fixture
            .service
            .capacity_decision_reading(&next, limits, true)
            .await;
        let (scanned, _) = fixture
            .service
            .capacity_decision_reading(&next, limits, false)
            .await;
        let (with_counters, scanned) = (
            with_counters.map_err(|error| error.code()),
            scanned.map_err(|error| error.code()),
        );
        assert_eq!(
            with_counters, scanned,
            "step {step}: caps ({event_cap} events, {byte_cap} bytes) over stored \
             ({stored_events}, {stored_bytes})"
        );
        if scanned.is_ok() {
            admitted += 1;
        } else {
            refused += 1;
        }
    }
    eprintln!("S2B_DECISIONS cases=10000 admitted={admitted} refused={refused}");
    assert!(admitted > 0 && refused > 0, "the caps straddle the totals");
    fixture.db.pool.close().await;
}

#[tokio::test]
async fn counters_that_are_too_high_are_counted_again_when_they_say_full() {
    let limits = SessionLimits {
        max_events: 4,
        ..SessionLimits::default()
    };
    let Some(fixture) = Fixture::new(limits).await else {
        return;
    };
    fixture.append(event("one", "user")).await.expect("write");
    fixture.append(event("two", "agent")).await.expect("write");
    // What an older worker leaves when it deletes the session: counters that
    // look exact (counted through the next ordinal) but are too high.
    sqlx::query(
        "UPDATE elitea_runtime.agent_session_writers SET event_count = 50 \
         WHERE session_id = 'session-1'",
    )
    .execute(&fixture.db.pool)
    .await
    .expect("raise the counters");

    fixture
        .append(event("three", "user"))
        .await
        .expect("a session with room is not refused because of a wrong counter");
    let (next, count, bytes, counted) = writer_row(&fixture).await;
    assert_eq!((next, counted), (4, 4), "exact again");
    assert_eq!((count, bytes), stored_totals(&fixture).await);
    assert_eq!(count, 3);
    fixture.db.pool.close().await;
}

#[tokio::test]
async fn the_probe_tells_present_absent_and_unknown_columns_apart() {
    use crate::state::{ColumnsProbe, probe_columns_once};
    let Some(fixture) = Fixture::new(SessionLimits::default()).await else {
        return;
    };
    assert_eq!(
        probe_columns_once(&fixture.db.pool).await,
        ColumnsProbe::Present
    );
    sqlx::query(
        "ALTER TABLE elitea_runtime.agent_session_writers \
         DROP COLUMN counted_through_ordinal CASCADE",
    )
    .execute(&fixture.db.pool)
    .await
    .expect("drop the column");
    assert_eq!(
        probe_columns_once(&fixture.db.pool).await,
        ColumnsProbe::Absent
    );
    fixture.db.pool.close().await;
    // A closed pool cannot be asked, however often: unknown, never "present".
    assert_eq!(
        probe_columns_once(&fixture.db.pool).await,
        ColumnsProbe::Unknown
    );
}
