//! The park event of a root fan-out run, produced by the real path
//! (`ApplicationEventStreamingAgent` and `take_root_park_event`) and stored in
//! a real PostgreSQL session, for the moment between the park event and the
//! release of the lease: a worker that ends there, a worker that has lost
//! its lease, and a batch that mixes the two kinds of pause.

use std::time::Duration;

use adk_rust::AdkIdentity;
use adk_rust::session::{AppendEventRequest, CreateRequest, GetRequest, SessionService};
use elitea_agent_runtime::graph::fanout::decision_hub::{DecisionHub, NestedRestoreGuard};

use super::pipeline_call_lineage_transport_tests::{
    DummyInvCtx, EmptyDecisionSource, NoopWakeLlm, ScriptedAgent, append_wake_batch,
    assert_stale_decision_error, fanout_wake_fixture, wake_journal, wake_test_receipt,
};
use super::*;
use crate::agents::dispatch_journal::{DispatchJournal, DispatchOwner};
use crate::agents::graph::fanout_wake::FanoutWake;
use crate::agents::request::{AgentExecutionKind, UserInput};
use crate::state::postgres_session_tests::{IsolatedPostgres, authority_for, install_schema};
use crate::state::{PostgresSessionService, SessionLimits, TestStateWriterLease};

const EXECUTION: &str = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
const APP: &str = "elitea-agent-v1";
const USER: &str = "user-1";
const SESSION: &str = "session-1";

fn card(branch: &str, interrupt_id: &str) -> Value {
    json!({
        "schema": super::super::graph::FANOUT_PARKED_SCHEMA,
        "interrupt_id": interrupt_id,
        "interrupt_key": "k".repeat(64),
        "container_invocation_id": "inv-agent",
        "parent_call_id": "call-pt1",
        "branch": branch,
        "thread_id": "conv/pt1:abc",
        "decision_revision_seen": 1,
    })
}

fn result_event(id: &str, call_id: &str, payload: Value) -> Event {
    let mut event = Event::with_id(id, "inv-root");
    event.branch = APPLICATION_BRANCH_ROOT.to_owned();
    event.author = "root".to_owned();
    event.llm_response.content = Some(Content {
        role: "tool".to_owned(),
        parts: vec![Part::FunctionResponse {
            function_response: adk_rust::FunctionResponseData::new("scoped_agent", payload),
            id: Some(call_id.to_owned()),
            annotations: None,
        }],
    });
    event
}

fn parked_payload(branch: &str) -> Value {
    json!({
        NESTED_INTERRUPT_RESULT_KEY: ["int-1"],
        FANOUT_MEMBER_CARDS_KEY: [card(branch, "int-1")],
    })
}

/// The root agent calls the pipeline tool and the call answers with its card.
fn parked_script(root_call: &Event, branch: &str) -> Vec<Event> {
    vec![
        root_call.clone(),
        result_event("root-result-1", "call-agent", parked_payload(branch)),
    ]
}

/// Runs the real streaming agent over `script` and returns everything it
/// yields; a stream that does not end is a failure of the test.
async fn run_stream(
    script: Vec<Event>,
    apps: &ApplicationToolPresentationCatalog,
    identity: Option<(&str, u64)>,
    guards: Vec<NestedRestoreGuard>,
) -> Vec<adk_rust::Result<Event>> {
    let session: Box<dyn Session> = Box::new(ApplicationToolSession::new(
        "s".to_owned(),
        "app".to_owned(),
        "u".to_owned(),
        Vec::new(),
        HashMap::new(),
    ));
    let ctx: Arc<dyn InvocationContext> = Arc::new(DummyInvCtx {
        agent: Arc::new(ScriptedAgent {
            events: std::sync::Mutex::new(Some(Vec::new())),
        }),
        session,
        user_content: Content::new("user"),
        run_config: RunConfig::default(),
    });
    let (_tx, rx) = mpsc::channel(4);
    let mut streaming = ApplicationEventStreamingAgent::new(
        Arc::new(ScriptedAgent {
            events: std::sync::Mutex::new(Some(script.into_iter().map(Ok).collect())),
        }),
        ApplicationEventReceiver::from_receiver(rx),
        apps.clone(),
    )
    .with_restore_guards(guards);
    if let Some((execution, generation)) = identity {
        streaming = streaming.with_execution_identity(execution.to_owned(), generation);
    }
    let mut out = streaming.run(ctx).await.expect("run the root stream");
    let mut yielded = Vec::new();
    loop {
        match tokio::time::timeout(Duration::from_secs(10), out.next()).await {
            Ok(Some(item)) => yielded.push(item),
            Ok(None) => return yielded,
            Err(elapsed) => panic!("the root stream did not end: {elapsed}"),
        }
    }
}

fn is_park(event: &Event) -> bool {
    event
        .provider_metadata
        .contains_key(ROOT_FANOUT_PARK_METADATA_KEY)
}

async fn append(
    service: &PostgresSessionService,
    identity: &AdkIdentity,
    event: &Event,
) -> adk_rust::Result<()> {
    // The session store refuses an event without an author; the fixtures'
    // calls have none.
    let mut event = event.clone();
    if event.author.is_empty() {
        event.author = "root".to_owned();
    }
    service
        .append_event_for_identity(AppendEventRequest {
            identity: identity.clone(),
            event,
        })
        .await
}

async fn stored_events(service: &PostgresSessionService) -> Vec<Event> {
    let restored = service
        .get(GetRequest {
            app_name: APP.to_owned(),
            user_id: USER.to_owned(),
            session_id: SESSION.to_owned(),
            num_recent_events: None,
            after: None,
        })
        .await
        .expect("restore the session");
    restored.events().all()
}

async fn activate(
    db: &IsolatedPostgres,
    claim: (&str, u64),
    fence: u8,
    lease: Arc<TestStateWriterLease>,
) -> PostgresSessionService {
    PostgresSessionService::activate(
        db.pool.clone(),
        authority_for(claim.0, claim.1, claim.1, [fence; 32]),
        SessionLimits::default(),
        lease,
    )
    .await
    .expect("activate the session writer")
}

async fn create_session(service: &PostgresSessionService) -> AdkIdentity {
    service
        .create(CreateRequest {
            app_name: APP.to_owned(),
            user_id: USER.to_owned(),
            session_id: Some(SESSION.to_owned()),
            state: HashMap::new(),
        })
        .await
        .expect("create the session")
        .try_identity()
        .expect("typed session identity")
}

fn wake_for(execution: &str, generation: u64) -> FanoutWake {
    let mut request = crate::agents::assembly_tests::ordinary_request(AgentExecutionKind::Adhoc);
    request.payload.user_input = UserInput::Text(String::new());
    request.payload.meta.insert(
        crate::agents::graph::fanout_wake::FANOUT_WAKE_META_KEY.to_owned(),
        json!({
            "schema": "elitea.pipeline.fanout-wake.v1",
            "response_message_id": "11111111-1111-4111-8111-111111111111",
            "decision_revision": 1,
            "parked_execution_id": execution,
            "parked_generation": generation,
        }),
    );
    FanoutWake::from_payload(&request.payload)
        .expect("valid wake")
        .expect("present wake")
}

fn target<'a>(
    coordinator: &'a ApplicationResumeCoordinator,
    journal: &'a DispatchJournal,
    sensitive: &'a SensitiveToolCatalog,
) -> RootApplicationResumeTarget<'a> {
    RootApplicationResumeTarget {
        coordinator,
        delegate: Arc::new(NoopWakeLlm),
        journal,
        parent_agent: "root",
        sensitive_tools: sensitive,
    }
}

fn identity_of(receipt: &RootFanoutParkReceipt) -> Value {
    json!([receipt.parked_execution_id, receipt.parked_generation])
}

/// Claim 1 parks: its output is stored, then the worker ends and never
/// releases its lease. Claim 2 takes over, runs the turn again and parks
/// again with its own identity. Returns claim 2's service and the session.
async fn park_twice(
    db: &IsolatedPostgres,
    fixture: &[Event],
    apps: &ApplicationToolPresentationCatalog,
    script: Vec<Event>,
) -> (PostgresSessionService, AdkIdentity) {
    // Claim 1 parks. Its output is stored, then the worker ends: the lease is
    // never released by it.
    let worker_1 = activate(
        db,
        ("claim-1", 1),
        0x22,
        Arc::new(TestStateWriterLease::current()),
    )
    .await;
    let identity = create_session(&worker_1).await;
    let first = run_stream(script.clone(), apps, Some((EXECUTION, 1)), Vec::new()).await;
    assert_eq!(first.len(), 2, "the call, then the park event");
    let first: Vec<Event> = first.into_iter().map(|item| item.expect("event")).collect();
    assert!(is_park(&first[1]) && !is_park(&first[0]));
    append(&worker_1, &identity, &first[0]).await.expect("call");
    append(&worker_1, &identity, &fixture[1])
        .await
        .expect("nested call");
    append(&worker_1, &identity, &first[1])
        .await
        .expect("park event of claim 1");
    drop(worker_1);

    // Claim 2 takes over and runs the turn again: the call is stored, the
    // pipeline parks again, and the new park event carries the new identity.
    let worker_2 = activate(
        db,
        ("claim-2", 2),
        0x33,
        Arc::new(TestStateWriterLease::current()),
    )
    .await;
    let second = run_stream(script, apps, Some((EXECUTION, 2)), Vec::new()).await;
    let second: Vec<Event> = second
        .into_iter()
        .map(|item| item.expect("event"))
        .collect();
    assert!(is_park(&second[1]));
    append(&worker_2, &identity, &second[0])
        .await
        .expect("the stored call replays unchanged");
    append(&worker_2, &identity, &second[1])
        .await
        .expect("park event of claim 2");

    (worker_2, identity)
}

/// The worker ends after the park event is stored and before the lease is
/// released. The next claim runs the same turn, parks again with its own
/// identity, and only that receipt can be woken, once.
#[tokio::test(flavor = "current_thread")]
async fn a_worker_that_ends_after_its_park_event_is_replaced_by_a_claim_that_parks_again() {
    let Ok(url) = crate::test_pg::database_url_var("ELITEA_TEST_DATABASE_URL") else {
        eprintln!("SKIP: set ELITEA_TEST_DATABASE_URL for the root park crash proof");
        return;
    };
    let db = IsolatedPostgres::create(&url).await;
    install_schema(&db.pool).await;
    let (fixture, apps, branch) = fanout_wake_fixture();
    let script = parked_script(&fixture[0], &branch);

    let (worker_2, identity) = park_twice(&db, &fixture, &apps, script).await;
    let events = stored_events(&worker_2).await;
    let parks: Vec<usize> = (0..events.len()).filter(|&i| is_park(&events[i])).collect();
    assert_eq!(parks.len(), 2, "both park events are stored");
    let receipt_1 = find_root_fanout_park_receipt(&events[..=parks[0]])
        .expect("parse")
        .expect("receipt of claim 1");
    assert!(
        receipt_1 == wake_test_receipt(branch.clone()),
        "the real path builds the receipt the hand-built tests assume"
    );
    let latest = find_root_fanout_park_receipt(&events)
        .expect("parse")
        .expect("latest receipt");
    assert_eq!(latest.parked_generation, 2, "the latest receipt counts");
    assert!(
        latest.routes == receipt_1.routes,
        "the second park routes the same way"
    );

    // Only the wake that names the latest park is the parked writer's.
    assert!(!wake_for(EXECUTION, 1).is_parked_writer(Some(&identity_of(&latest))));
    assert!(wake_for(EXECUTION, 2).is_parked_writer(Some(&identity_of(&latest))));

    let sessions = Arc::new(adk_rust::session::InMemorySessionService::new());
    let owner_3 = DispatchOwner::new("c".repeat(32), 3);
    let owner_4 = DispatchOwner::new("d".repeat(32), 4);
    let sensitive = SensitiveToolCatalog::default();
    let journal_3 = wake_journal(&sessions, owner_3.clone());
    let journal_4 = wake_journal(&sessions, owner_4);

    // The receipt of claim 1 is superseded by the second park.
    let coordinator = ApplicationResumeCoordinator::default();
    let stale = prepare_nested_fanout_wake_resume(
        &events,
        &receipt_1,
        &apps,
        target(&coordinator, &journal_3, &sensitive),
    )
    .await
    .err()
    .expect("the first receipt is no longer the latest");
    assert_stale_decision_error(&stale);

    // The latest receipt wakes the run; the wake stores its batch.
    let coordinator = ApplicationResumeCoordinator::default();
    let woken = prepare_nested_fanout_wake_resume(
        &events,
        &latest,
        &apps,
        target(&coordinator, &journal_3, &sensitive),
    )
    .await
    .expect("the latest receipt wakes the run");
    assert_eq!(
        woken.replay_batch.interrupt_ids,
        BTreeSet::from(["int-1".to_owned()])
    );
    let mut continued = events.clone();
    append_wake_batch(&mut continued, "e3", "inv-e3", &owner_3, &["int-1"]);
    for event in &continued[events.len()..] {
        append(&worker_2, &identity, event)
            .await
            .expect("store the wake batch");
    }
    let continued = stored_events(&worker_2).await;

    // The same wake claimed again continues its own batch; another wake does
    // not continue the run a second time.
    let coordinator = ApplicationResumeCoordinator::default();
    prepare_nested_fanout_wake_resume(
        &continued,
        &latest,
        &apps,
        target(&coordinator, &journal_3, &sensitive),
    )
    .await
    .expect("the owner of the wake reclaims it");
    let coordinator = ApplicationResumeCoordinator::default();
    let foreign = prepare_nested_fanout_wake_resume(
        &continued,
        &latest,
        &apps,
        target(&coordinator, &journal_4, &sensitive),
    )
    .await
    .err()
    .expect("a second wake must not continue the run again");
    assert_stale_decision_error(&foreign);
    db.pool.close().await;
}

/// A worker that lost its lease, or whose claim was replaced, cannot store a
/// park event, so no receipt exists for a wake to match.
#[tokio::test(flavor = "current_thread")]
async fn a_worker_that_lost_its_lease_cannot_store_a_park_event() {
    let Ok(url) = crate::test_pg::database_url_var("ELITEA_TEST_DATABASE_URL") else {
        eprintln!("SKIP: set ELITEA_TEST_DATABASE_URL for the root park lease proof");
        return;
    };
    let db = IsolatedPostgres::create(&url).await;
    install_schema(&db.pool).await;
    let (fixture, apps, branch) = fanout_wake_fixture();
    let output = run_stream(
        parked_script(&fixture[0], &branch),
        &apps,
        Some((EXECUTION, 1)),
        Vec::new(),
    )
    .await;
    let output: Vec<Event> = output
        .into_iter()
        .map(|item| item.expect("event"))
        .collect();
    let park = &output[1];
    assert!(is_park(park));

    // The lease is revoked before the park event is written.
    let lease = Arc::new(TestStateWriterLease::current());
    let worker = activate(&db, ("claim-1", 1), 0x22, Arc::clone(&lease)).await;
    let identity = create_session(&worker).await;
    append(&worker, &identity, &output[0]).await.expect("call");
    lease.revoke();
    let revoked = append(&worker, &identity, park)
        .await
        .expect_err("a revoked lease cannot write the park event");
    assert_eq!(revoked.code, "session.writer_not_current");

    // A newer claim replaces the writer; the old one still holds a lease that
    // looks current, yet it is fenced by the claim.
    let old_lease = Arc::new(TestStateWriterLease::current());
    let old = activate(&db, ("claim-3", 3), 0x44, old_lease).await;
    let replacement = activate(
        &db,
        ("claim-4", 4),
        0x55,
        Arc::new(TestStateWriterLease::current()),
    )
    .await;
    let fenced = append(&old, &identity, park)
        .await
        .expect_err("a replaced claim cannot write the park event");
    assert_eq!(fenced.code, "session.writer_not_current");

    let events = stored_events(&replacement).await;
    assert!(
        events.iter().all(|event| !is_park(event)),
        "no park event was stored"
    );
    assert!(
        find_root_fanout_park_receipt(&events)
            .expect("parse")
            .is_none(),
        "so a wake finds no receipt to match"
    );
    db.pool.close().await;
}

/// A batch whose calls park with fan-out cards and pause the older way ends
/// with one clear error, in either order, and releases its restore guards.
#[tokio::test(flavor = "current_thread")]
async fn a_batch_with_fanout_cards_and_an_older_pause_ends_with_an_error() {
    let (fixture, apps, branch) = fanout_wake_fixture();
    let mut two_calls = fixture[0].clone();
    if let Some(content) = two_calls.llm_response.content.as_mut() {
        content.parts.push(Part::FunctionCall {
            name: "scoped_agent".to_owned(),
            args: json!({"task": "second"}),
            id: Some("call-second".to_owned()),
            thought_signature: None,
        });
    }
    let older = json!({NESTED_INTERRUPT_RESULT_KEY: ["int-older"]});
    let cards = parked_payload(&branch);
    let orders = [
        [
            ("call-agent", cards.clone()),
            ("call-second", older.clone()),
        ],
        [("call-agent", older), ("call-second", cards)],
    ];
    for order in orders {
        let hub = Arc::new(DecisionHub::new(Arc::new(EmptyDecisionSource)));
        let guard = hub.reserve_nested_restore("conv/pt1:abc").expect("guard");
        let script = vec![
            two_calls.clone(),
            result_event("result-1", order[0].0, order[0].1.clone()),
            result_event("result-2", order[1].0, order[1].1.clone()),
        ];
        let yielded = run_stream(script, &apps, Some((EXECUTION, 1)), vec![guard]).await;
        let Some(Err(error)) = yielded.last() else {
            panic!("the mixed batch must end with an error");
        };
        assert_eq!(error.code, application_event_channel_error().code);
        assert!(
            yielded[..yielded.len() - 1]
                .iter()
                .all(|item| item.as_ref().is_ok_and(|event| !is_park(event))),
            "no park event is written for a mixed batch"
        );
        assert!(!hub.has_pending_nested_restores());
    }
}

/// A park without the execution identity of the claim is refused at once.
#[tokio::test(flavor = "current_thread")]
async fn a_park_without_the_identity_of_its_claim_ends_with_an_error() {
    let (fixture, apps, branch) = fanout_wake_fixture();
    let yielded = run_stream(parked_script(&fixture[0], &branch), &apps, None, Vec::new()).await;
    let Some(Err(error)) = yielded.last() else {
        panic!("the park must be refused");
    };
    assert_eq!(error.code, application_event_channel_error().code);
    assert!(
        yielded
            .iter()
            .all(|item| !matches!(item, Ok(event) if is_park(event))),
        "no park event is written without the identity"
    );
}
