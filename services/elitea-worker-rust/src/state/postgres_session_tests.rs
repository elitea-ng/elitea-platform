use elitea_object_ids::ProjectId;
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use adk_rust::session::{
    AppendEventRequest, CreateRequest, DeleteRequest, GetRequest, ListRequest, SessionService,
};
use adk_rust::{Content, Event};
use chrono::{TimeZone as _, Utc};
use serde_json::json;
use sqlx::PgPool;

use super::TestStateWriterLease;
use super::postgres_session::{
    APPLICATION_CAPABILITY_ID, PostgresSessionError, PostgresSessionService, SessionLimits,
    SessionWriterAuthority, canonical_json, decode_event, encode_event, postgres_timestamp,
};

/// The client may start timing after the server's lock wait began (see the
/// lock-timeout assertions below).
const LOCK_WAIT_CLOCK_SKEW: Duration = Duration::from_millis(50);

const TEST_DATABASE_URL: &str = "ELITEA_TEST_DATABASE_URL";
static DATABASE_SEQUENCE: AtomicU64 = AtomicU64::new(0);

pub(crate) struct IsolatedPostgres {
    pub(crate) pool: PgPool,
    admin_options: crate::test_pg::TestConnectOptions,
    pub(crate) database_name: String,
}

impl IsolatedPostgres {
    pub(crate) async fn create(database_url: &str) -> Self {
        let admin_options = crate::test_pg::connect_options(database_url)
            .expect("parse PostgreSQL session component-test URL")
            .disable_statement_logging();
        let admin_pool = crate::test_pg::pool_options()
            .max_connections(2)
            .acquire_timeout(Duration::from_secs(5))
            .connect_with(admin_options.clone())
            .await
            .expect("connect PostgreSQL session component-test administrator");
        let unique = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .expect("system time")
            .as_nanos();
        let sequence = DATABASE_SEQUENCE.fetch_add(1, Ordering::Relaxed);
        let database_name = format!(
            "elitea_rust_session_{}_{unique}_{sequence}",
            std::process::id()
        );
        sqlx::query(sqlx::AssertSqlSafe(format!(
            "CREATE DATABASE {database_name}"
        )))
        .execute(&admin_pool)
        .await
        .expect("create isolated session database");
        admin_pool.close().await;
        let pool = crate::test_pg::pool_options()
            .min_connections(1)
            .max_connections(4)
            .acquire_timeout(crate::test_pg::TEST_POOL_ACQUIRE_TIMEOUT)
            .idle_timeout(Duration::from_secs(30))
            .connect_with(admin_options.clone().database(&database_name))
            .await
            .expect("connect isolated session database");
        crate::test_pg::assert_test_session(&pool, "IsolatedPostgres::create").await;
        Self {
            pool,
            admin_options,
            database_name,
        }
    }
}

impl IsolatedPostgres {
    /// Ends every server backend of this database, as a failover does, and
    /// waits until none is left.
    pub(crate) async fn terminate_backends(&self) {
        let mut admin = crate::test_pg::connect(&self.admin_options)
            .await
            .expect("connect the administrator");
        for _ in 0..100 {
            let remaining: i64 = sqlx::query_scalar(
                "SELECT count(*) FROM (SELECT pg_terminate_backend(pid) FROM pg_stat_activity \
                 WHERE datname = $1 AND pid <> pg_backend_pid()) AS ended",
            )
            .bind(&self.database_name)
            .fetch_one(&mut admin)
            .await
            .expect("end the backends");
            if remaining == 0 {
                return;
            }
            tokio::time::sleep(Duration::from_millis(50)).await;
        }
        panic!("the backends of the database did not end");
    }
}

impl Drop for IsolatedPostgres {
    fn drop(&mut self) {
        let admin_options = self.admin_options.clone();
        let database_name = self.database_name.clone();
        std::thread::spawn(move || {
            tokio::runtime::Builder::new_current_thread()
                .enable_all()
                .build()
                .expect("build session cleanup runtime")
                .block_on(async move {
                    let _ = tokio::time::timeout(Duration::from_secs(10), async move {
                        if let Ok(admin_pool) = crate::test_pg::pool_options()
                            .max_connections(1)
                            .acquire_timeout(Duration::from_secs(5))
                            .connect_with(admin_options)
                            .await
                        {
                            let _ = sqlx::query(sqlx::AssertSqlSafe(format!(
                                "DROP DATABASE {database_name} WITH (FORCE)"
                            )))
                            .execute(&admin_pool)
                            .await;
                            admin_pool.close().await;
                        }
                    })
                    .await;
                });
        })
        .join()
        .expect("join session cleanup thread");
    }
}

pub(crate) async fn install_schema(pool: &PgPool) {
    // Every fixture hands the pool its test will use through here, so this
    // is where a hand-built UTC pool is caught however it was spelled.
    crate::test_pg::assert_test_session(pool, "postgres_session_tests::install_schema").await;
    crate::test_agentstate::install_session_state(pool).await;
}

pub(crate) fn authority_for(
    claim_id: &str,
    claim_attempt: u64,
    lease_epoch: u64,
    fence_token: [u8; 32],
) -> SessionWriterAuthority {
    authority_for_at(
        claim_id,
        claim_attempt,
        lease_epoch,
        fence_token,
        1_700_000_000_000_000 + i64::try_from(claim_attempt).expect("claim attempt") * 1_000_000,
    )
}

fn authority_for_at(
    claim_id: &str,
    claim_attempt: u64,
    lease_epoch: u64,
    fence_token: [u8; 32],
    claim_started_at_unix_micros: i64,
) -> SessionWriterAuthority {
    SessionWriterAuthority::new(
        "tenant-1".to_owned(),
        ProjectId::from_test_number(1),
        ProjectId::from_test_number(2),
        APPLICATION_CAPABILITY_ID,
        [0x11; 32],
        "thread-1".to_owned(),
        "elitea-agent-v1".to_owned(),
        "user-1".to_owned(),
        "session-1".to_owned(),
        "execution-1".to_owned(),
        1,
        claim_id.to_owned(),
        claim_attempt,
        lease_epoch,
        claim_started_at_unix_micros,
        "workload-1".to_owned(),
        "producer-1".to_owned(),
        fence_token,
    )
    .expect("valid session authority")
}

fn authority() -> SessionWriterAuthority {
    SessionWriterAuthority::new(
        "tenant-1".to_owned(),
        ProjectId::from_test_number(1),
        ProjectId::from_test_number(2),
        APPLICATION_CAPABILITY_ID,
        [0x11; 32],
        "thread-1".to_owned(),
        "elitea-agent-v1".to_owned(),
        "user-1".to_owned(),
        "session-1".to_owned(),
        "execution-1".to_owned(),
        1,
        "claim-1".to_owned(),
        1,
        1,
        1_700_000_001_000_000,
        "workload-1".to_owned(),
        "producer-1".to_owned(),
        [0x22; 32],
    )
    .expect("valid session authority")
}

#[test]
fn authority_and_limits_fail_closed_without_debugging_secrets() {
    let valid = authority();
    let display = format!("{:?}", std::any::type_name_of_val(&valid));
    assert!(!display.contains("claim-1"));
    assert!(
        SessionWriterAuthority::new(
            "tenant-1".to_owned(),
            ProjectId::from_test_number(1),
            ProjectId::from_test_number(2),
            APPLICATION_CAPABILITY_ID,
            [0; 32],
            "thread-1".to_owned(),
            "elitea-agent-v1".to_owned(),
            "user-1".to_owned(),
            "session-1".to_owned(),
            "execution-1".to_owned(),
            1,
            "claim-1".to_owned(),
            1,
            1,
            1_700_000_001_000_000,
            "workload-1".to_owned(),
            "producer-1".to_owned(),
            [0x22; 32],
        )
        .is_err()
    );
    assert_eq!(SessionLimits::default().max_events, 4096);
}

#[test]
fn complete_adk_event_round_trips_canonically() {
    let mut event = Event::with_id("event-1", "invocation-1");
    event.author = "elitea-agent".to_owned();
    event.llm_request = Some("bounded request metadata".to_owned());
    event
        .provider_metadata
        .insert("provider".to_owned(), "opaque".to_owned());
    event.llm_response.content = Some(Content::new("model").with_text("hello"));
    event
        .actions
        .state_delta
        .insert("answer".to_owned(), json!(42));

    let encoded = encode_event(&event, SessionLimits::default()).expect("encode event");
    let decoded = decode_event(&encoded, SessionLimits::default()).expect("decode event");

    assert_eq!(decoded.id, "event-1");
    assert_eq!(
        decoded.llm_request.as_deref(),
        Some("bounded request metadata")
    );
    assert_eq!(
        decoded.provider_metadata.get("provider"),
        Some(&"opaque".to_owned())
    );
    assert_eq!(decoded.actions.state_delta.get("answer"), Some(&json!(42)));
}

#[test]
fn canonical_json_sorts_nested_object_keys_and_enforces_bytes() {
    let value = json!({"z": {"b": 2, "a": 1}, "a": [{"d": 4, "c": 3}]});
    let encoded = canonical_json(&value, 1024).expect("canonical JSON");
    assert_eq!(encoded, r#"{"a":[{"c":3,"d":4}],"z":{"a":1,"b":2}}"#);
    assert!(canonical_json(&value, encoded.len() - 1).is_err());
}

#[test]
fn postgres_timestamp_retains_payload_nanoseconds_at_relational_precision() {
    let exact = Utc.timestamp_nanos(1_700_000_000_123_456_789);
    let relational = postgres_timestamp(exact).expect("PostgreSQL timestamp precision");
    assert_eq!(relational.to_rfc3339(), "2023-11-14T22:13:20.123456+00:00");
    assert_eq!(exact.timestamp_subsec_nanos(), 123_456_789);
}

#[tokio::test]
#[allow(clippy::too_many_lines)] // One ordered component story proves the durable authority handoff.
async fn postgres_session_component_story() {
    let Ok(database_url) = crate::test_pg::database_url_var(TEST_DATABASE_URL) else {
        eprintln!("skipping PostgreSQL session component test: set {TEST_DATABASE_URL}");
        return;
    };
    let database = IsolatedPostgres::create(&database_url).await;
    install_schema(&database.pool).await;
    let first_lease = Arc::new(TestStateWriterLease::current());
    let service = PostgresSessionService::activate(
        database.pool.clone(),
        authority_for("claim-1", 1, 1, [0x22; 32]),
        SessionLimits::default(),
        first_lease,
    )
    .await
    .expect("activate first session writer");
    let equal_time = PostgresSessionService::activate(
        database.pool.clone(),
        authority_for_at("claim-equal", 2, 2, [0x23; 32], 1_700_000_001_000_000),
        SessionLimits::default(),
        Arc::new(TestStateWriterLease::current()),
    )
    .await;
    assert!(matches!(
        equal_time,
        Err(PostgresSessionError::WriterNotCurrent)
    ));
    let session = service
        .create(CreateRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: "user-1".to_owned(),
            session_id: Some("session-1".to_owned()),
            state: [
                ("app:policy".to_owned(), json!("strict")),
                ("user:locale".to_owned(), json!("en")),
                ("turn".to_owned(), json!(0)),
            ]
            .into_iter()
            .collect(),
        })
        .await
        .expect("create durable session");
    let identity = session.try_identity().expect("typed session identity");
    let timestamp = Utc.timestamp_nanos(1_700_000_000_123_456_789);
    let mut first = Event::with_id("event-1", "invocation-1");
    first.timestamp = timestamp;
    first.author = "user".to_owned();
    first.llm_request = Some("request-metadata".to_owned());
    first
        .provider_metadata
        .insert("trace".to_owned(), "opaque".to_owned());
    first.llm_response.content = Some(Content::new("user").with_text("hello"));
    first
        .actions
        .state_delta
        .insert("turn".to_owned(), json!(1));
    first
        .actions
        .state_delta
        .insert("temp:discard".to_owned(), json!(true));
    service
        .append_event_for_identity(AppendEventRequest {
            identity: identity.clone(),
            event: first.clone(),
        })
        .await
        .expect("append first event");
    service
        .append_event_for_identity(AppendEventRequest {
            identity: identity.clone(),
            event: first.clone(),
        })
        .await
        .expect("exact event replay is idempotent");

    let mut conflicting = first.clone();
    conflicting.llm_response.content = Some(Content::new("user").with_text("different"));
    let conflict = service
        .append_event_for_identity(AppendEventRequest {
            identity: identity.clone(),
            event: conflicting,
        })
        .await
        .expect_err("same ID with different event must fail");
    assert_eq!(conflict.code, "session.event_conflict");

    let mut second = Event::with_id("event-2", "invocation-1");
    second.timestamp = timestamp;
    second.author = "elitea-agent".to_owned();
    second.llm_response.content = Some(Content::new("model").with_text("world"));
    second
        .actions
        .state_delta
        .insert("user:locale".to_owned(), json!("uk"));
    service
        .append_event_for_identity(AppendEventRequest {
            identity: identity.clone(),
            event: second,
        })
        .await
        .expect("append second event");

    let restored = service
        .get(GetRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: "user-1".to_owned(),
            session_id: "session-1".to_owned(),
            num_recent_events: None,
            after: None,
        })
        .await
        .expect("restore durable session");
    assert_eq!(restored.events().len(), 2);
    assert_eq!(
        restored.events().at(0).map(|event| event.id.as_str()),
        Some("event-1")
    );
    assert_eq!(
        restored.events().at(1).map(|event| event.id.as_str()),
        Some("event-2")
    );
    assert_eq!(restored.state().get("app:policy"), Some(json!("strict")));
    assert_eq!(restored.state().get("user:locale"), Some(json!("uk")));
    assert_eq!(restored.state().get("turn"), Some(json!(1)));
    assert_eq!(restored.state().get("temp:discard"), None);
    let restored_first = restored.events().at(0).expect("first restored event");
    assert_eq!(
        restored_first.llm_request.as_deref(),
        Some("request-metadata")
    );
    assert_eq!(
        restored_first.provider_metadata.get("trace"),
        Some(&"opaque".to_owned())
    );

    let recent = service
        .get(GetRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: "user-1".to_owned(),
            session_id: "session-1".to_owned(),
            num_recent_events: Some(1),
            after: None,
        })
        .await
        .expect("restore recent event");
    assert_eq!(
        recent.events().at(0).map(|event| event.id.as_str()),
        Some("event-2")
    );
    let listed = service
        .list(ListRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: "user-1".to_owned(),
            limit: Some(1),
            offset: Some(0),
        })
        .await
        .expect("list bound session");
    assert_eq!(listed.len(), 1);

    let replacement_lease = Arc::new(TestStateWriterLease::current());
    let replacement = PostgresSessionService::activate(
        database.pool.clone(),
        authority_for("claim-2", 2, 2, [0x33; 32]),
        SessionLimits::default(),
        replacement_lease.clone(),
    )
    .await
    .expect("activate replacement session writer");
    let Err(stale) = service
        .get(GetRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: "user-1".to_owned(),
            session_id: "session-1".to_owned(),
            num_recent_events: None,
            after: None,
        })
        .await
    else {
        panic!("older claim must be fenced");
    };
    assert_eq!(stale.code, "session.writer_not_current");
    replacement
        .delete(DeleteRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: "user-1".to_owned(),
            session_id: "session-1".to_owned(),
        })
        .await
        .expect("delete session and events");
    let recreated = replacement
        .create(CreateRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: "user-1".to_owned(),
            session_id: Some("session-1".to_owned()),
            state: [("turn".to_owned(), json!(2))].into_iter().collect(),
        })
        .await
        .expect("recreate session with retained app and user state");
    assert_eq!(recreated.state().get("app:policy"), Some(json!("strict")));
    assert_eq!(recreated.state().get("user:locale"), Some(json!("uk")));
    assert_eq!(recreated.state().get("turn"), Some(json!(2)));
    replacement
        .delete(DeleteRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: "user-1".to_owned(),
            session_id: "session-1".to_owned(),
        })
        .await
        .expect("delete recreated session");
    let writer_count =
        sqlx::query_scalar::<_, i64>("SELECT count(*) FROM elitea_runtime.agent_session_writers")
            .fetch_one(&database.pool)
            .await
            .expect("count retained writer");
    let event_count =
        sqlx::query_scalar::<_, i64>("SELECT count(*) FROM elitea_runtime.agent_session_events")
            .fetch_one(&database.pool)
            .await
            .expect("count deleted events");
    assert_eq!(writer_count, 1);
    assert_eq!(event_count, 0);
    replacement_lease.revoke();
    let revoked = replacement.health_check().await.expect_err("revoked lease");
    assert_eq!(revoked.code, "session.writer_not_current");
}

#[tokio::test]
async fn postgres_session_full_context_survives_writer_replacement() {
    let Ok(database_url) = crate::test_pg::database_url_var(TEST_DATABASE_URL) else {
        eprintln!("skipping PostgreSQL full context test: set {TEST_DATABASE_URL}");
        return;
    };
    let database = IsolatedPostgres::create(&database_url).await;
    install_schema(&database.pool).await;
    let service = PostgresSessionService::activate(
        database.pool.clone(),
        authority_for("claim-large-1", 1, 1, [0x22; 32]),
        SessionLimits::default(),
        Arc::new(TestStateWriterLease::current()),
    )
    .await
    .expect("activate large context writer");
    let session = service
        .create(CreateRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: "user-1".to_owned(),
            session_id: Some("session-1".to_owned()),
            state: std::collections::HashMap::default(),
        })
        .await
        .expect("create session");
    let identity = session.try_identity().expect("identity");
    let payload = json!({"request": "large model history ".repeat(220_000)});
    let mut event = Event::with_id("large-checkpoint", "invocation-1");
    event.author = "elitea-recovery".to_owned();
    event
        .actions
        .state_delta
        .insert("elitea.agent.recovery.v1".to_owned(), payload.clone());
    for _ in 0..2 {
        service
            .append_event_for_identity(AppendEventRequest {
                identity: identity.clone(),
                event: event.clone(),
            })
            .await
            .expect("large checkpoint and exact redelivery");
    }
    // Shared app/user data must retain the smaller limit and fail atomically.
    for key in ["app:oversized", "user:oversized"] {
        let mut invalid = Event::with_id(key, "invocation-1");
        invalid
            .actions
            .state_delta
            .insert(key.to_owned(), json!("x".repeat(1024 * 1024)));
        assert!(
            service
                .append_event_for_identity(AppendEventRequest {
                    identity: identity.clone(),
                    event: invalid,
                })
                .await
                .is_err()
        );
    }
    drop(service);
    let replacement = PostgresSessionService::activate(
        database.pool.clone(),
        authority_for("claim-large-2", 2, 2, [0x33; 32]),
        SessionLimits::default(),
        Arc::new(TestStateWriterLease::current()),
    )
    .await
    .expect("replace writer");
    let restored = replacement
        .get(GetRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: "user-1".to_owned(),
            session_id: "session-1".to_owned(),
            num_recent_events: None,
            after: None,
        })
        .await
        .expect("restore full context");
    assert_eq!(
        restored.state().get("elitea.agent.recovery.v1"),
        Some(payload)
    );
    assert_eq!(restored.events().len(), 1);
    assert_eq!(restored.state().get("app:oversized"), None);
    assert_eq!(restored.state().get("user:oversized"), None);
}

#[tokio::test]
async fn superseded_recovery_markers_do_not_exhaust_active_view_or_erase_replay_evidence() {
    let Ok(database_url) = crate::test_pg::database_url_var(TEST_DATABASE_URL) else {
        eprintln!("skipping PostgreSQL session component test: set {TEST_DATABASE_URL}");
        return;
    };
    let database = IsolatedPostgres::create(&database_url).await;
    install_schema(&database.pool).await;
    let limits = SessionLimits {
        max_events: 2,
        max_retained_event_bytes: 12_000,
        ..SessionLimits::default()
    };
    let service = PostgresSessionService::activate(
        database.pool.clone(),
        authority_for("claim-1", 1, 1, [0x22; 32]),
        limits,
        Arc::new(TestStateWriterLease::current()),
    )
    .await
    .unwrap();
    let session = service
        .create(CreateRequest {
            app_name: "elitea-agent-v1".into(),
            user_id: "user-1".into(),
            session_id: Some("session-1".into()),
            state: std::collections::HashMap::new(),
        })
        .await
        .unwrap();
    let identity = session.try_identity().unwrap();
    let mut message = Event::with_id("user-message", "invocation-1");
    message.author = "user".into();
    message.set_content(Content::new("user").with_text("Keep this original instruction."));
    service
        .append_event_for_identity(AppendEventRequest {
            identity: identity.clone(),
            event: message,
        })
        .await
        .unwrap();
    let mut first = None;
    for index in 0..12 {
        let mut event = Event::with_id(format!("checkpoint-{index}"), "invocation-1");
        event.author = "elitea-recovery".into();
        event.actions.state_delta.insert(
            "elitea.agent.recovery.v1".into(),
            json!({"sequence":index,"request":"x".repeat(5_000)}),
        );
        if first.is_none() {
            first = Some(event.clone());
        }
        service
            .append_event_for_identity(AppendEventRequest {
                identity: identity.clone(),
                event,
            })
            .await
            .expect("new checkpoint replaces active checkpoint capacity");
    }
    let first = first.unwrap();
    service
        .append_event_for_identity(AppendEventRequest {
            identity: identity.clone(),
            event: first.clone(),
        })
        .await
        .expect("old exact replay remains idempotent");
    let mut changed = first;
    changed
        .actions
        .state_delta
        .insert("tampered".into(), json!(true));
    assert_eq!(
        service
            .append_event_for_identity(AppendEventRequest {
                identity: identity.clone(),
                event: changed
            })
            .await
            .unwrap_err()
            .code,
        "session.event_conflict"
    );
    assert_retained_recovery_view(&service, &database.pool).await;
    database.pool.close().await;
}

async fn assert_retained_recovery_view(service: &PostgresSessionService, pool: &PgPool) {
    let restored = service
        .get(GetRequest {
            app_name: "elitea-agent-v1".into(),
            user_id: "user-1".into(),
            session_id: "session-1".into(),
            num_recent_events: None,
            after: None,
        })
        .await
        .unwrap();
    assert_eq!(restored.events().len(), 2);
    assert_eq!(restored.events().at(0).unwrap().id, "user-message");
    assert_eq!(restored.events().at(1).unwrap().id, "checkpoint-11");
    assert_eq!(
        restored.state().get("elitea.agent.recovery.v1").unwrap()["sequence"],
        11
    );
    let rows: i64 = sqlx::query_scalar("SELECT count(*) FROM elitea_runtime.agent_session_events")
        .fetch_one(pool)
        .await
        .unwrap();
    assert_eq!(rows, 13, "immutable ledger retains every original event");
    let identity = restored.try_identity().unwrap();
    let mut sibling = Event::with_id("sibling-checkpoint", "invocation-1");
    sibling.author = "elitea-recovery".into();
    sibling.branch = "other".into();
    sibling
        .actions
        .state_delta
        .insert("elitea.agent.recovery.v1".into(), json!({"sequence":12}));
    assert_eq!(
        service
            .append_event_for_identity(AppendEventRequest {
                identity: identity.clone(),
                event: sibling
            })
            .await
            .unwrap_err()
            .code,
        "session.resource_exhausted",
        "a sibling cannot supersede another branch's marker"
    );
    let mut ordinary = Event::with_id("ordinary", "invocation-1");
    ordinary.author = "elitea-recovery".into();
    ordinary.set_content(Content::new("model").with_text("Keep this result."));
    ordinary
        .actions
        .state_delta
        .insert("elitea.agent.recovery.v1".into(), json!({"sequence":12}));
    assert_eq!(
        service
            .append_event_for_identity(AppendEventRequest {
                identity,
                event: ordinary
            })
            .await
            .unwrap_err()
            .code,
        "session.resource_exhausted",
        "content-bearing events remain subject to active capacity"
    );
}

#[tokio::test]
#[allow(clippy::too_many_lines)] // One ordered story verifies repeated retirement, quota, and immutable replay.
async fn model_history_snapshots_release_capacity_without_losing_controls_or_replay() {
    let Ok(database_url) = crate::test_pg::database_url_var(TEST_DATABASE_URL) else {
        eprintln!("skipping PostgreSQL session component test: set {TEST_DATABASE_URL}");
        return;
    };
    let database = IsolatedPostgres::create(&database_url).await;
    install_schema(&database.pool).await;
    let service = PostgresSessionService::activate(
        database.pool.clone(),
        authority_for("claim-1", 1, 1, [0x22; 32]),
        SessionLimits {
            max_events: 5,
            ..SessionLimits::default()
        },
        Arc::new(TestStateWriterLease::current()),
    )
    .await
    .unwrap();
    let session = service
        .create(CreateRequest {
            app_name: "elitea-agent-v1".into(),
            user_id: "user-1".into(),
            session_id: Some("session-1".into()),
            state: std::collections::HashMap::new(),
        })
        .await
        .unwrap();
    let identity = session.try_identity().unwrap();
    let mut control = Event::with_id("control", "invocation-1");
    control.author = "agent".into();
    control.actions.transfer_to_agent = Some("child".into());
    service
        .append_event_for_identity(AppendEventRequest {
            identity: identity.clone(),
            event: control,
        })
        .await
        .unwrap();
    let mut replay = None;
    for cycle in 0..6 {
        let mut snapshot = Event::with_id(format!("snapshot-{cycle}"), "invocation-1");
        snapshot.author = "elitea-recovery".into();
        snapshot.actions.state_delta.insert(
            "elitea.agent.history_snapshot.v1".into(),
            json!({"version":1,"agent_name":"agent"}),
        );
        snapshot.actions.state_delta.insert(
            "elitea.agent.recovery.v1".into(),
            json!({
                "version":1,"execution_id":"execution-1","generation":1,
                "definition_digest":vec![34;32],"invocation_id":"invocation-1",
            "phase":"model_pending","model":{"request":adk_rust::LlmRequest::new("model",
                vec![Content::new("user").with_text("Original instruction"),
                    Content::new("model").with_text(format!("Summary {cycle}"))]
            ),"tools":{}}
            }),
        );
        service
            .append_event_for_identity(AppendEventRequest {
                identity: identity.clone(),
                event: snapshot,
            })
            .await
            .expect("a new snapshot replaces covered history capacity");
        let mut result = Event::with_id(format!("result-{cycle}"), "invocation-1");
        result.author = "agent".into();
        result.set_content(Content::new("model").with_text("Tool call response"));
        if replay.is_none() {
            replay = Some(result.clone());
        }
        service
            .append_event_for_identity(AppendEventRequest {
                identity: identity.clone(),
                event: result,
            })
            .await
            .unwrap();
        let mut boundary = Event::with_id(format!("tool-{cycle}"), "invocation-1");
        boundary.author = "elitea-recovery".into();
        boundary.actions.state_delta.insert(
            "elitea.agent.recovery.v1".into(),
            json!({"phase":"tool_may_have_started"}),
        );
        service
            .append_event_for_identity(AppendEventRequest {
                identity: identity.clone(),
                event: boundary,
            })
            .await
            .unwrap();
        let mut result = Event::with_id(format!("tool-result-{cycle}"), "invocation-1");
        result.author = "agent".into();
        result.set_content(Content::new("tool").with_text("Tool finished"));
        service
            .append_event_for_identity(AppendEventRequest {
                identity: identity.clone(),
                event: result.clone(),
            })
            .await
            .unwrap();
        result.id = format!("overflow-{cycle}");
        assert_eq!(
            service
                .append_event_for_identity(AppendEventRequest {
                    identity: identity.clone(),
                    event: result,
                })
                .await
                .unwrap_err()
                .code,
            "session.resource_exhausted",
            "the retained model snapshot must still count at a tool boundary"
        );
        let restored = service
            .get(GetRequest {
                app_name: "elitea-agent-v1".into(),
                user_id: "user-1".into(),
                session_id: "session-1".into(),
                num_recent_events: None,
                after: None,
            })
            .await
            .unwrap();
        let ids = restored
            .events()
            .all()
            .into_iter()
            .map(|event| event.id)
            .collect::<Vec<_>>();
        assert_eq!(
            ids,
            vec![
                "control".to_owned(),
                format!("snapshot-{cycle}"),
                format!("result-{cycle}"),
                format!("tool-{cycle}"),
                format!("tool-result-{cycle}")
            ]
        );
        assert_eq!(
            restored.state().get("elitea.agent.recovery.v1").unwrap()["phase"],
            "tool_may_have_started",
            "history must not replace current recovery state"
        );
    }
    let mut sibling = Event::with_id("new-branch", "invocation-1");
    sibling.author = "agent".into();
    sibling.branch = "child".into();
    sibling.set_content(Content::new("model").with_text("Sibling history"));
    assert_eq!(
        service
            .append_event_for_identity(AppendEventRequest {
                identity: identity.clone(),
                event: sibling,
            })
            .await
            .unwrap_err()
            .code,
        "session.resource_exhausted",
        "branch admission must count the complete unprojected history"
    );
    let mut replay = replay.unwrap();
    service
        .append_event_for_identity(AppendEventRequest {
            identity: identity.clone(),
            event: replay.clone(),
        })
        .await
        .expect("retired exact replay remains idempotent");
    replay.set_content(Content::new("model").with_text("Changed response"));
    assert_eq!(
        service
            .append_event_for_identity(AppendEventRequest {
                identity,
                event: replay,
            })
            .await
            .unwrap_err()
            .code,
        "session.event_conflict"
    );
    let rows: i64 = sqlx::query_scalar("SELECT count(*) FROM elitea_runtime.agent_session_events")
        .fetch_one(&database.pool)
        .await
        .unwrap();
    assert_eq!(
        rows, 25,
        "all immutable events survive active history retirement"
    );
    database.pool.close().await;
}

fn bounded_limits(writer_lock: Duration, idle: Duration) -> SessionLimits {
    SessionLimits {
        writer_lock_timeout: writer_lock,
        idle_transaction_timeout: idle,
        ..SessionLimits::default()
    }
}

#[tokio::test]
async fn session_timeouts_are_bounded_at_activation() {
    let pool = crate::test_pg::pool_options()
        .acquire_timeout(Duration::from_millis(300))
        .connect_lazy("postgres://unused@127.0.0.1:1/unused")
        .expect("lazy pool");
    // Each bound at limit + 1 (and zero) is refused.
    for (writer_lock, idle) in [
        (Duration::ZERO, Duration::from_secs(30)),
        (Duration::from_millis(60_001), Duration::from_secs(30)),
        (Duration::from_secs(10), Duration::ZERO),
        (Duration::from_secs(10), Duration::from_millis(300_001)),
    ] {
        let refused = PostgresSessionService::activate(
            pool.clone(),
            authority(),
            bounded_limits(writer_lock, idle),
            Arc::new(TestStateWriterLease::current()),
        )
        .await;
        assert!(
            matches!(refused, Err(PostgresSessionError::InvalidConfiguration)),
            "{writer_lock:?}/{idle:?} must be refused before any database work"
        );
    }
    // At the limits validation passes and the lazy pool is reached instead.
    for (writer_lock, idle) in [
        (Duration::from_millis(1), Duration::from_millis(1)),
        (Duration::from_mins(1), Duration::from_mins(5)),
    ] {
        let reached = PostgresSessionService::activate(
            pool.clone(),
            authority(),
            bounded_limits(writer_lock, idle),
            Arc::new(TestStateWriterLease::current()),
        )
        .await;
        assert!(matches!(
            reached,
            Err(PostgresSessionError::StorageUnavailable { .. })
        ));
    }
}

#[tokio::test]
async fn session_writer_lock_wait_fails_typed_instead_of_waiting_forever() {
    let Ok(database_url) = crate::test_pg::database_url_var(TEST_DATABASE_URL) else {
        eprintln!("skipping PostgreSQL session lock-bound test: set {TEST_DATABASE_URL}");
        return;
    };
    let database = IsolatedPostgres::create(&database_url).await;
    install_schema(&database.pool).await;
    let lock_timeout = Duration::from_millis(250);
    // Its own pool with a generous acquire bound: under a loaded suite a pool
    // timeout must not stand in for the lock timeout this test is about.
    let pool = crate::test_pg::pool_options()
        .max_connections(2)
        .acquire_timeout(Duration::from_mins(1))
        .connect_with(
            crate::test_pg::connect_options(&database_url)
                .expect("parse test URL")
                .disable_statement_logging()
                .database(&database.database_name),
        )
        .await
        .expect("connect session pool");
    let service = PostgresSessionService::activate(
        pool.clone(),
        authority_for("claim-1", 1, 1, [0x22; 32]),
        bounded_limits(lock_timeout, Duration::from_secs(30)),
        Arc::new(TestStateWriterLease::current()),
    )
    .await
    .expect("activate session writer");
    let session = service
        .create(CreateRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: "user-1".to_owned(),
            session_id: Some("session-1".to_owned()),
            state: std::collections::HashMap::new(),
        })
        .await
        .expect("create durable session");
    let identity = session.try_identity().expect("identity");
    let mut event = Event::with_id("bounded-event", "invocation-1");
    event.author = "user".to_owned();
    event.llm_response.content = Some(Content::new("user").with_text("hello"));

    // A stalled holder of the root writer row (the incident's backend A).
    let mut holder = database.pool.begin().await.expect("begin holder");
    sqlx::query(
        "SELECT 1 FROM elitea_runtime.agent_session_writers WHERE session_id = 'session-1' FOR UPDATE",
    )
    .fetch_one(&mut *holder)
    .await
    .expect("hold root writer");
    let started = std::time::Instant::now();
    let error = tokio::time::timeout(
        Duration::from_secs(10),
        service.append_event_for_identity(AppendEventRequest {
            identity: identity.clone(),
            event: event.clone(),
        }),
    )
    .await
    .expect("the session write must not wait forever")
    .expect_err("a stalled writer lock fails the write");
    let waited = started.elapsed();
    assert_eq!(error.code, "session.storage_unavailable");
    assert!(
        caused_by_lock_timeout(&error),
        "the failure is PostgreSQL's lock timeout, not another storage error"
    );
    // PostgreSQL's lock_timeout runs on the SERVER, from when the statement
    // starts waiting for the lock; this Instant starts on the client a little
    // later (the request still has to reach the server). So the client can
    // measure a few microseconds UNDER the timeout while the server waited
    // all of it (seen in CI: 9.9992 s against 10 s). The 55P03 check above is
    // what proves the lock timeout fired; this bound only checks the write
    // was not refused early, so it allows the client/server clock skew.
    assert!(
        waited + LOCK_WAIT_CLOCK_SKEW >= lock_timeout,
        "refused early: waited {waited:?}, lock timeout {lock_timeout:?}"
    );
    assert!(waited < Duration::from_secs(5), "{waited:?}");
    holder.rollback().await.expect("release holder");

    // The typed failure is retryable: the same event then lands exactly once.
    for _ in 0..2 {
        service
            .append_event_for_identity(AppendEventRequest {
                identity: identity.clone(),
                event: event.clone(),
            })
            .await
            .expect("retry after the holder released");
    }
    let stored = service
        .get(GetRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: "user-1".to_owned(),
            session_id: "session-1".to_owned(),
            num_recent_events: None,
            after: None,
        })
        .await
        .expect("reload");
    assert_eq!(stored.events().len(), 1);
}

/// #1534: a caller that stops polling a session write (a stream yielding
/// while a tool batch's append is pinned beside it) must not park the write
/// mid-transaction on the writer row. The write runs to its commit on its
/// own, and the next write from this process gets the row without waiting
/// out the lock timeout.
#[tokio::test(flavor = "current_thread")]
async fn a_session_write_its_caller_stops_polling_still_commits_and_releases_the_writer() {
    let Ok(database_url) = crate::test_pg::database_url_var(TEST_DATABASE_URL) else {
        eprintln!("skipping PostgreSQL unpolled session write test: set {TEST_DATABASE_URL}");
        return;
    };
    let database = IsolatedPostgres::create(&database_url).await;
    install_schema(&database.pool).await;
    let service = PostgresSessionService::activate(
        database.pool.clone(),
        authority_for("claim-1", 1, 1, [0x23; 32]),
        bounded_limits(Duration::from_secs(2), Duration::from_secs(30)),
        Arc::new(TestStateWriterLease::current()),
    )
    .await
    .expect("activate session writer");
    let session = service
        .create(CreateRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: "user-1".to_owned(),
            session_id: Some("session-1".to_owned()),
            state: std::collections::HashMap::new(),
        })
        .await
        .expect("create durable session");
    let identity = session.try_identity().expect("identity");
    let event = |id: &str| {
        let mut event = Event::with_id(id, "invocation-1");
        event.author = "user".to_owned();
        event.llm_response.content = Some(Content::new("user").with_text(id));
        event
            .actions
            .state_delta
            .insert("turn".to_owned(), json!(id));
        event
    };

    let parked = service.append_event_for_identity(AppendEventRequest {
        identity: identity.clone(),
        event: event("parked"),
    });
    let mut parked = std::pin::pin!(parked);
    // One poll starts the write; the caller then never polls it again
    // until the end, like a stream suspended at a yield.
    let first =
        std::future::poll_fn(|context| std::task::Poll::Ready(parked.as_mut().poll(context))).await;
    assert!(first.is_pending(), "the write is still in flight");
    let started = std::time::Instant::now();
    loop {
        let stored: i64 = sqlx::query_scalar(
            "SELECT count(*) FROM elitea_runtime.agent_session_events WHERE session_id = 'session-1'",
        )
        .fetch_one(&database.pool)
        .await
        .expect("count events");
        if stored == 1 {
            break;
        }
        assert!(
            started.elapsed() < Duration::from_secs(10),
            "the unpolled write never committed"
        );
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    let next = std::time::Instant::now();
    service
        .append_event_for_identity(AppendEventRequest {
            identity: identity.clone(),
            event: event("next"),
        })
        .await
        .expect("the next write takes the writer row");
    assert!(
        next.elapsed() < Duration::from_secs(2),
        "{:?}",
        next.elapsed()
    );
    parked.await.expect("the parked write committed");
    let stored = service
        .get(GetRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: "user-1".to_owned(),
            session_id: "session-1".to_owned(),
            num_recent_events: None,
            after: None,
        })
        .await
        .expect("reload");
    assert_eq!(stored.events().len(), 2);
    database.pool.close().await;
}

#[tokio::test]
async fn an_idle_session_transaction_releases_its_writer_locks() {
    let Ok(database_url) = crate::test_pg::database_url_var(TEST_DATABASE_URL) else {
        eprintln!("skipping PostgreSQL session idle-bound test: set {TEST_DATABASE_URL}");
        return;
    };
    let database = IsolatedPostgres::create(&database_url).await;
    install_schema(&database.pool).await;
    let limits = bounded_limits(Duration::from_millis(250), Duration::from_millis(300));
    let service = PostgresSessionService::activate(
        database.pool.clone(),
        authority_for("claim-1", 1, 1, [0x22; 32]),
        limits,
        Arc::new(TestStateWriterLease::current()),
    )
    .await
    .expect("activate session writer");
    drop(service);
    let mut stalled = super::postgres_session::begin_bounded(&database.pool, limits)
        .await
        .expect("bounded transaction");
    let lock_timeout = sqlx::query_scalar::<_, String>("SHOW lock_timeout")
        .fetch_one(&mut *stalled)
        .await
        .expect("show lock_timeout");
    assert_eq!(lock_timeout, "250ms");
    sqlx::query(
        "SELECT 1 FROM elitea_runtime.agent_session_writers WHERE session_id = 'session-1' FOR UPDATE",
    )
    .fetch_one(&mut *stalled)
    .await
    .expect("lock root writer");
    // Never polled again, like the suspended append in the incident.
    tokio::time::sleep(Duration::from_millis(900)).await;
    let mut contender = database.pool.begin().await.expect("begin contender");
    sqlx::query(
        "SELECT 1 FROM elitea_runtime.agent_session_writers WHERE session_id = 'session-1' FOR UPDATE NOWAIT",
    )
    .fetch_one(&mut *contender)
    .await
    .expect("PostgreSQL ended the idle holder and released the writer row");
    contender.rollback().await.expect("release contender");
    assert!(
        sqlx::query("SELECT 1")
            .execute(&mut *stalled)
            .await
            .is_err(),
        "the idle holder's connection was terminated"
    );
}

/// Whether `PostgreSQL`'s lock timeout (`55P03`) is in the error's cause chain.
fn caused_by_lock_timeout(error: &adk_rust::AdkError) -> bool {
    let mut cause = std::error::Error::source(error);
    while let Some(current) = cause {
        if let Some(sqlx::Error::Database(database)) = current.downcast_ref::<sqlx::Error>()
            && database.code().as_deref() == Some("55P03")
        {
            return true;
        }
        cause = current.source();
    }
    false
}

fn drop_routing(event: &mut Event) {
    event.provider_metadata.remove("routing");
}

#[tokio::test]
async fn a_routing_only_replay_of_a_stored_event_is_idempotent_and_any_other_change_conflicts() {
    let Ok(database_url) = crate::test_pg::database_url_var(TEST_DATABASE_URL) else {
        eprintln!("skipping PostgreSQL session replay test: set {TEST_DATABASE_URL}");
        return;
    };
    let database = IsolatedPostgres::create(&database_url).await;
    install_schema(&database.pool).await;
    let service = PostgresSessionService::activate(
        database.pool.clone(),
        authority_for("claim-replay", 1, 1, [0x31; 32]),
        SessionLimits::default(),
        Arc::new(TestStateWriterLease::current()),
    )
    .await
    .expect("activate session writer")
    .with_replay_equivalence(drop_routing);
    let session = service
        .create(CreateRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: "user-1".to_owned(),
            session_id: Some("session-1".to_owned()),
            state: std::collections::HashMap::new(),
        })
        .await
        .expect("create durable session");
    let identity = session.try_identity().expect("typed session identity");
    let mut original = Event::with_id("original-call", "invocation-1");
    original.timestamp = Utc.timestamp_nanos(1_700_000_000_123_456_789);
    original.author = "elitea-agent".to_owned();
    original.llm_response.content = Some(Content::new("model").with_text("start"));
    original
        .provider_metadata
        .insert("routing".to_owned(), "invocation-1".to_owned());
    let append = |event: Event| {
        service.append_event_for_identity(AppendEventRequest {
            identity: identity.clone(),
            event,
        })
    };
    append(original.clone()).await.expect("append original");

    // The resumed graph re-sends the same event routed to its own invocation.
    let mut replay = original.clone();
    replay
        .provider_metadata
        .insert("routing".to_owned(), "invocation-2".to_owned());
    append(replay.clone())
        .await
        .expect("routing-only replay is idempotent");

    // Anything outside the routing context is still a conflict.
    let mut other_content = replay.clone();
    other_content.llm_response.content = Some(Content::new("model").with_text("changed"));
    assert_eq!(
        append(other_content)
            .await
            .expect_err("changed content")
            .code,
        "session.event_conflict"
    );
    let mut other_timestamp = replay.clone();
    other_timestamp.timestamp = Utc.timestamp_nanos(1_700_000_001_000_000_000);
    assert_eq!(
        append(other_timestamp)
            .await
            .expect_err("changed timestamp")
            .code,
        "session.event_conflict"
    );
    let mut other_metadata = replay;
    other_metadata
        .provider_metadata
        .insert("lineage".to_owned(), "forged".to_owned());
    assert_eq!(
        append(other_metadata)
            .await
            .expect_err("changed lineage")
            .code,
        "session.event_conflict"
    );

    // The stored event stays the original, and there is exactly one.
    let restored = service
        .get(GetRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: "user-1".to_owned(),
            session_id: "session-1".to_owned(),
            num_recent_events: None,
            after: None,
        })
        .await
        .expect("restore session");
    assert_eq!(restored.events().len(), 1);
    assert_eq!(
        restored
            .events()
            .at(0)
            .and_then(|event| event.provider_metadata.get("routing")),
        Some(&"invocation-1".to_owned())
    );

    database.pool.close().await;
}
