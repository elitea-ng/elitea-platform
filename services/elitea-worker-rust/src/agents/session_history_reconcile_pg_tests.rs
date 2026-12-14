//! #3692 on real `PostgreSQL`: an agent added to a chat after a model reply
//! answers its second turn.
//!
//! The first turn seeds the model's messages as history events named by
//! message. Its model call writes a history snapshot, and the active view of
//! the session then hides the seeded events the snapshot carries. The second
//! turn's reconciliation must still find them stored, and must not append
//! them again: the store holds each id once, so a second append under it is a
//! conflict that failed every later turn.

use adk_rust::Content;
use adk_rust::session::{GetRequest, Session, SessionService as _};
use sqlx::Row as _;

use super::super::request::ChatHistoryRef;
use super::super::runner_view_pg_tests::{Fixture, authority_binds, event, marker};
use super::{
    APP_NAME, HistoryBinding, NativeAgentAssemblyErrorCode, ROOT_AGENT_NAME, append_history_event,
    history_message_event_id, reconcile_history, seed_frozen_history,
};
use crate::state::SessionLimits;

const DIGEST: [u8; 32] = [7; 32];

fn reference(n: u32, readers_own: bool) -> ChatHistoryRef {
    ChatHistoryRef {
        message_id: format!("00000000-0000-4000-8000-{n:012}"),
        readers_own,
    }
}

fn binding() -> HistoryBinding {
    HistoryBinding {
        view: Some("full".to_owned()),
        settings: None,
        fresh: true,
        tagging: false,
        tagged: false,
    }
}

async fn restored(fixture: &Fixture) -> Box<dyn Session> {
    fixture
        .service
        .get(GetRequest {
            app_name: APP_NAME.to_owned(),
            user_id: "user-1".to_owned(),
            session_id: "session-1".to_owned(),
            num_recent_events: None,
            after: None,
        })
        .await
        .expect("restore the session")
}

/// Every stored row of the session, retired or not.
async fn stored_rows(fixture: &Fixture) -> Vec<String> {
    let scope = authority_binds();
    sqlx::query(
        "SELECT event_id FROM elitea_runtime.agent_session_events \
         WHERE tenant_id = $1 AND resource_project_id = $2 AND projection_project_id = $3 \
         AND capability_id = $4 AND session_family = $5 AND definition_digest = $6 \
         AND thread_id = $7 AND app_name = $8 AND user_id = $9 AND session_id = $10 \
         ORDER BY event_ordinal",
    )
    .bind(scope.0)
    .bind(scope.1)
    .bind(scope.2)
    .bind(scope.3)
    .bind(scope.4)
    .bind(scope.5.as_slice())
    .bind(scope.6)
    .bind(scope.7)
    .bind(scope.8)
    .bind(scope.9)
    .fetch_all(&fixture.db.pool)
    .await
    .expect("stored rows")
    .iter()
    .map(|row| row.get::<String, _>("event_id"))
    .collect()
}

/// The ids of the session's active view.
async fn active_ids(fixture: &Fixture) -> Vec<String> {
    restored(fixture)
        .await
        .events()
        .all()
        .into_iter()
        .map(|event| event.id)
        .collect()
}

/// The agent's first turn in a chat that began with a question to a model
/// and its reply: both seeded as history named by message, then the turn's
/// question, the snapshot its model call wrote, and its answer. Returns the
/// two seeded messages and their event ids.
async fn first_turn_after_a_model_reply(
    fixture: &Fixture,
) -> ([ChatHistoryRef; 2], Vec<Content>, [String; 2]) {
    let seeded = [reference(1, false), reference(2, false)];
    let history = vec![
        Content::new("user").with_text("Who made you?"),
        Content::new("model").with_text("Anthropic"),
    ];
    seed_frozen_history(
        fixture.service.as_ref(),
        &fixture.identity,
        history.clone(),
        &seeded,
        DIGEST,
        &binding(),
    )
    .await
    .expect("seed the first turn");
    fixture
        .append(event("turn-1-question", "user"))
        .await
        .expect("question");
    fixture
        .append(marker("snapshot-1", "", Some(ROOT_AGENT_NAME), 0))
        .await
        .expect("snapshot");
    fixture
        .append(event("turn-1-answer", ROOT_AGENT_NAME))
        .await
        .expect("answer");
    let ids = [&seeded[0], &seeded[1]]
        .map(|reference| history_message_event_id(DIGEST, &reference.message_id));
    (seeded, history, ids)
}

#[tokio::test]
async fn a_seeded_model_reply_hidden_by_a_snapshot_is_not_appended_again() {
    let Some(fixture) = Fixture::new(SessionLimits::default()).await else {
        return;
    };
    let sessions = fixture.service.as_ref();
    let identity = fixture.identity.clone();
    let ([model_question, model_reply], first, seeded) =
        first_turn_after_a_model_reply(&fixture).await;
    let active = active_ids(&fixture).await;
    for id in &seeded {
        assert!(!active.contains(id), "the snapshot hides {id}: {active:?}");
    }
    let before = stored_rows(&fixture).await;

    // Turn 2: the same history plus the agent's own first turn.
    let mut second = first;
    second.push(Content::new("user").with_text("Say your seal"));
    second.push(Content::new("model").with_text("Seal"));
    let refs = [
        model_question,
        model_reply,
        reference(3, true),
        reference(4, true),
    ];
    let session = restored(&fixture).await;

    // Without the stored-id lookup the active view alone is reconciled: the
    // hidden messages look missing, and their second append conflicts.
    let error = reconcile_history(
        sessions,
        None,
        &identity,
        session.as_ref(),
        &second,
        &refs,
        DIGEST,
        &binding(),
        false,
    )
    .await
    .expect_err("the active view alone appends a stored message again");
    assert_eq!(
        error.code(),
        NativeAgentAssemblyErrorCode::DependencyUnavailable
    );
    assert_eq!(stored_rows(&fixture).await, before);

    reconcile_history(
        sessions,
        Some(fixture.service.as_ref()),
        &identity,
        session.as_ref(),
        &second,
        &refs,
        DIGEST,
        &binding(),
        false,
    )
    .await
    .expect("the second turn reconciles");
    assert_eq!(
        stored_rows(&fixture).await,
        before,
        "nothing is appended again"
    );
    // The view the second turn reads is unchanged too: still no seeded rows.
    let active = active_ids(&fixture).await;
    for id in &seeded {
        assert!(!active.contains(id), "{id} is not brought back: {active:?}");
    }
    fixture.db.pool.close().await;
}

#[tokio::test]
async fn a_message_the_session_never_stored_is_still_appended_and_a_changed_one_conflicts() {
    let Some(fixture) = Fixture::new(SessionLimits::default()).await else {
        return;
    };
    let sessions = fixture.service.as_ref();
    let identity = fixture.identity.clone();
    let earlier = reference(11, false);
    seed_frozen_history(
        sessions,
        &identity,
        vec![Content::new("user").with_text("earlier")],
        std::slice::from_ref(&earlier),
        DIGEST,
        &binding(),
    )
    .await
    .expect("seed");
    fixture
        .append(marker("snapshot-1", "", Some(ROOT_AGENT_NAME), 0))
        .await
        .expect("snapshot");
    // Another participant wrote after the agent's turn: that message is new.
    let later = reference(12, false);
    let session = restored(&fixture).await;
    reconcile_history(
        sessions,
        Some(fixture.service.as_ref()),
        &identity,
        session.as_ref(),
        &[
            Content::new("user").with_text("earlier"),
            Content::new("user").with_text("later"),
        ],
        &[earlier.clone(), later.clone()],
        DIGEST,
        &binding(),
        false,
    )
    .await
    .expect("reconciled");
    let rows = stored_rows(&fixture).await;
    let later_id = history_message_event_id(DIGEST, &later.message_id);
    let earlier_id = history_message_event_id(DIGEST, &earlier.message_id);
    assert_eq!(
        rows.iter().filter(|id| **id == later_id).count(),
        1,
        "{rows:?}"
    );
    assert_eq!(
        rows.iter().filter(|id| **id == earlier_id).count(),
        1,
        "{rows:?}"
    );
    // The store still refuses other content under a stored id.
    let error = append_history_event(
        sessions,
        &identity,
        earlier_id,
        Content::new("user").with_text("changed"),
    )
    .await
    .expect_err("other content under a stored id");
    assert_eq!(
        error.code(),
        NativeAgentAssemblyErrorCode::DependencyUnavailable
    );
    fixture.db.pool.close().await;
}

/// Review of #3692: a lookup of more ids than the session's event cap is
/// asked in chunks, not refused; the cap stays on what is appended.
#[tokio::test]
async fn a_lookup_past_the_event_cap_is_answered_whole() {
    let limits = SessionLimits {
        max_events: 2,
        ..SessionLimits::default()
    };
    let Some(fixture) = Fixture::new(limits).await else {
        return;
    };
    fixture
        .append(event("stored", "user"))
        .await
        .expect("stored");
    let ids = ["missing-1", "missing-2", "stored", "missing-3", "missing-4"]
        .map(str::to_owned)
        .to_vec();
    let found = fixture
        .service
        .stored_event_ids(ids)
        .await
        .expect("a lookup past the cap");
    assert_eq!(found.into_iter().collect::<Vec<_>>(), ["stored"]);
    fixture.db.pool.close().await;
}
