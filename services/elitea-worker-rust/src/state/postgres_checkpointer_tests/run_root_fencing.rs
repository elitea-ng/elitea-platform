//! Every thread a run opens below its root is fenced by the run's root writer, not
//! by its own parent: a claim superseded at the root cannot open new threads even
//! while its in-process lease and its older child threads are still current.
use super::*;
use crate::agents::graph::node_recovery::NodeRecoveryPolicy;
use crate::agents::graph::node_recovery_runtime::{NodeAttemptActivation, NodeRecoveryFactory};

async fn database() -> IsolatedPostgres {
    let url = crate::test_pg::database_url_var(TEST_DATABASE_URL)
        .expect("ELITEA_TEST_DATABASE_URL is required");
    let database = IsolatedPostgres::create(&url).await;
    install_test_schema(&database.pool).await;
    database
}

async fn root(pool: PgPool, claim_attempt: u64) -> PostgresCheckpointer {
    PostgresCheckpointer::activate(
        pool,
        writer(
            "execution-1",
            &format!("claim-{claim_attempt}"),
            claim_attempt,
            claim_attempt,
            [0x41; 32],
            [0x61; 32],
        ),
        CheckpointLimits::default(),
        Arc::new(TestStateWriterLease::current()),
    )
    .await
    .expect("activate the run root writer")
}

async fn writers(pool: &PgPool, thread_pattern: &str) -> i64 {
    sqlx::query_scalar(
        "SELECT count(*) FROM elitea_runtime.agent_graph_checkpoint_writers WHERE thread_id LIKE $1",
    )
    .bind(thread_pattern)
    .fetch_one(pool)
    .await
    .expect("count checkpoint writers")
}

#[tokio::test]
#[ignore = "requires isolated PostgreSQL database creation through ELITEA_TEST_DATABASE_URL"]
async fn superseded_claim_cannot_activate_application_child_threads() {
    let database = database().await;
    let claim_a = root(database.pool.clone(), 1).await;
    let claim_b = root(database.pool.clone(), 2).await;

    let Err(error) = claim_a
        .with_application_children(["delegate"].into_iter())
        .await
    else {
        panic!("a superseded claim activated an application child thread");
    };
    assert!(
        matches!(error, PostgresCheckpointError::WriterNotCurrent),
        "{error:?}"
    );
    assert_eq!(writers(&database.pool, "thread-1/%").await, 0);

    claim_b
        .with_application_children(["delegate"].into_iter())
        .await
        .expect("the current owner activates its child thread");
    assert_eq!(writers(&database.pool, "thread-1/%").await, 1);
}

#[tokio::test]
#[ignore = "requires isolated PostgreSQL database creation through ELITEA_TEST_DATABASE_URL"]
async fn child_thread_of_a_superseded_run_cannot_open_new_threads() {
    let database = database().await;
    let family = root(database.pool.clone(), 2)
        .await
        .with_application_children(["delegate"].into_iter())
        .await
        .expect("activate the child thread before the takeover");
    let child = family
        .for_thread("thread-1/delegate")
        .expect("admitted child thread");

    // A newer claim takes over the run root only. The old child thread is still
    // owned by the old claim, so only the run root can refuse what it opens next.
    let _claim_c = root(database.pool.clone(), 3).await;

    let activation = NodeAttemptActivation {
        root_thread_id: "thread-1/delegate".to_owned(),
        node_id: "lookup".to_owned(),
        step: 2,
        node_digest: [0x07; 32],
        input_digest: [0x09; 32],
        visit: Some([0x0b; 32]),
    };
    let Err(error) = child
        .open(&activation, &NodeRecoveryPolicy::default())
        .await
    else {
        panic!("a child thread of a superseded run opened a node journal");
    };
    assert!(error.to_string().contains("writer_not_current"), "{error}");
    assert_eq!(writers(&database.pool, "n1:%").await, 0);
}

/// FU-248: a run root's node journal identity is unchanged by saved-child
/// journals (journals already written stay addressable), and a child's visit
/// changes the identity.
#[test]
fn a_root_node_journal_keeps_its_identity_and_a_child_visit_changes_it() {
    let authority = writer("execution-1", "claim-1", 1, 1, [0x41; 32], [0x61; 32]);
    let mut activation = NodeAttemptActivation {
        root_thread_id: "thread-1".to_owned(),
        node_id: "lookup".to_owned(),
        step: 2,
        node_digest: [0x07; 32],
        input_digest: [0x09; 32],
        visit: None,
    };
    let policy = NodeRecoveryPolicy::default();
    let root = crate::state::postgres_checkpointer::journal_activation_id(
        &authority,
        &activation,
        &policy,
    )
    .expect("root identity");
    let hex = root.iter().fold(String::new(), |mut hex, byte| {
        use std::fmt::Write as _;
        let _ = write!(hex, "{byte:02x}");
        hex
    });
    assert_eq!(hex, PINNED_ROOT_JOURNAL_ID);
    activation.visit = Some([0x0b; 32]);
    let visited = crate::state::postgres_checkpointer::journal_activation_id(
        &authority,
        &activation,
        &policy,
    )
    .expect("child identity");
    activation.visit = Some([0x0c; 32]);
    let other = crate::state::postgres_checkpointer::journal_activation_id(
        &authority,
        &activation,
        &policy,
    )
    .expect("other visit");
    assert_ne!(visited, root);
    assert_ne!(visited, other);
}

/// The identity a root journal has: SHA-256 over the journal domain and the
/// length-prefixed scope, with the two project ids as their canonical GUID text
/// (`00000000-0000-0000-0000-000000000001`). Before the GUID move they were
/// 4-byte big-endian numbers, which gave `0e7d4375...` for the same writer.
const PINNED_ROOT_JOURNAL_ID: &str =
    "d23c5ff1a12d0233ff39b372512815d76f40bbec61a5240b84e6c06a70154909";

/// FU-248: a child thread's journal opens only with its visit, and the run
/// root's only without one. There is no unscoped fallback either way.
#[tokio::test]
#[ignore = "requires isolated PostgreSQL database creation through ELITEA_TEST_DATABASE_URL"]
async fn node_journals_are_visit_scoped_in_a_child_and_unscoped_on_the_root() {
    let database = database().await;
    let family = root(database.pool.clone(), 1)
        .await
        .with_application_children(["delegate"].into_iter())
        .await
        .expect("activate the child thread");
    let activation = |thread: &str, visit: Option<[u8; 32]>| NodeAttemptActivation {
        root_thread_id: thread.to_owned(),
        node_id: "lookup".to_owned(),
        step: 2,
        node_digest: [0x07; 32],
        input_digest: [0x09; 32],
        visit,
    };
    let policy = NodeRecoveryPolicy::default();
    let child = family
        .for_thread("thread-1/delegate")
        .expect("child thread");
    let run_root = family.for_thread("thread-1").expect("run root");
    for (opener, activation) in [
        (child, activation("thread-1/delegate", None)),
        (run_root, activation("thread-1", Some([0x0b; 32]))),
    ] {
        let Err(error) = opener.open(&activation, &policy).await else {
            panic!("a journal opened outside its visit scope");
        };
        assert!(error.to_string().contains("unscoped_child"), "{error}");
    }
    child
        .open(&activation("thread-1/delegate", Some([0x0b; 32])), &policy)
        .await
        .expect("a child journal opens with its visit");
    run_root
        .open(&activation("thread-1", None), &policy)
        .await
        .expect("a root journal opens without one");
}

/// REVIEW-1541 R2: the journal factories lent to saved children, called as
/// they are lent (`Arc<dyn NodeRecoveryFactory>`), open journals only for
/// their own admitted threads, and only while the claim owns the run: the run
/// root's family refuses an unadmitted thread and a branch's thread, a fixed
/// Parallel branch family refuses the root family's threads, and both refuse
/// once the claim is superseded. No refused open writes a journal row.
#[tokio::test]
#[ignore = "requires isolated PostgreSQL database creation through ELITEA_TEST_DATABASE_URL"]
async fn lent_journal_factories_open_only_their_own_admitted_threads_under_the_claim() {
    let database = database().await;
    let family = Arc::new(
        root(database.pool.clone(), 1)
            .await
            .with_application_children(["delegate", "fetch_short"].into_iter())
            .await
            .expect("activate the admitted child threads"),
    );
    let parallel = ParallelNodeDefinition::from_yaml(
        r"
id: gather
type: parallel
branches:
  - id: short
    node: fetch_short
  - id: long
    node: fetch_long
max_concurrency: 2
wait: all
error_policy: fail_after_drain
output: [gathered]
transition: END
        ",
    )
    .expect("parallel fixture");
    let parallel_activation = ParallelActivation {
        root_thread_id: "thread-1".to_owned(),
        node_id: parallel.id().to_owned(),
        step: 4,
        config_digest: parallel.config_digest(),
        map: None,
    };
    let origin = family
        .child_origin(&parallel_activation)
        .expect("parallel child origin");
    let branch = family
        .for_branch(
            &parallel_activation,
            &parallel.branches()[0],
            0,
            &[0x42; 32],
            &origin,
        )
        .await
        .expect("activate the branch family");
    let branch_child = format!("{}/fetch_short", branch.thread_id);
    assert!(
        branch.admitted_threads.contains(&branch_child),
        "{branch_child}"
    );
    let root_lent: Arc<dyn NodeRecoveryFactory> = family.clone();
    let branch_lent = branch
        .node_recovery
        .clone()
        .expect("the branch family is lent");
    let activation = |thread: &str| NodeAttemptActivation {
        root_thread_id: thread.to_owned(),
        node_id: "lookup".to_owned(),
        step: 2,
        node_digest: [0x07; 32],
        input_digest: [0x09; 32],
        visit: Some([0x0b; 32]),
    };
    let policy = NodeRecoveryPolicy::default();
    for (lent, thread) in [
        (&root_lent, "thread-1/unadmitted".to_owned()),
        (&root_lent, branch_child.clone()),
        (&branch_lent, "thread-1/delegate".to_owned()),
        (&branch_lent, format!("{}/unadmitted", branch.thread_id)),
    ] {
        assert!(
            lent.open(&activation(&thread), &policy).await.is_err(),
            "a lent factory opened a journal for {thread}"
        );
    }
    assert_eq!(writers(&database.pool, "n1:%").await, 0);
    // Each opens its own admitted thread.
    root_lent
        .open(&activation("thread-1/delegate"), &policy)
        .await
        .expect("the root family opens its child's journal");
    branch_lent
        .open(&activation(&branch_child), &policy)
        .await
        .expect("the branch family opens its member child's journal");
    assert_eq!(writers(&database.pool, "n1:%").await, 2);

    // A newer claim takes the run root: neither lent factory opens again.
    let _claim_2 = root(database.pool.clone(), 2).await;
    let mut other = activation("thread-1/delegate");
    other.step = 3;
    let mut branch_other = activation(&branch_child);
    branch_other.step = 3;
    for (lent, activation) in [(&root_lent, other), (&branch_lent, branch_other)] {
        let Err(error) = lent.open(&activation, &policy).await else {
            panic!("a lent factory of a superseded claim opened a journal");
        };
        assert!(error.to_string().contains("writer_not_current"), "{error}");
    }
    assert_eq!(writers(&database.pool, "n1:%").await, 2);
}

/// FU-358: pipeline-tool node journals use a distinct domain tag from run-root
/// and subgraph node journals, so a tool call can never collide with a root or
/// subgraph journal even if a model picks a call id matching a graph node name.
#[test]
fn pipeline_tool_journal_identity_is_domain_separated_from_root_and_subgraph_journals() {
    let authority = writer("execution-1", "claim-1", 1, 1, [0x41; 32], [0x61; 32]);
    let mut activation = NodeAttemptActivation {
        root_thread_id: "thread-1/delegate".to_owned(),
        node_id: "lookup".to_owned(),
        step: 2,
        node_digest: [0x07; 32],
        input_digest: [0x09; 32],
        visit: Some([0x0b; 32]),
    };
    let policy = NodeRecoveryPolicy::default();
    let subgraph_id = crate::state::postgres_checkpointer::journal_activation_id(
        &authority,
        &activation,
        &policy,
    )
    .expect("subgraph identity");
    let tool_id = crate::state::postgres_checkpointer::pipeline_tool_journal_activation_id(
        &authority,
        &activation,
        &policy,
    )
    .expect("pipeline tool identity");
    assert_ne!(tool_id, subgraph_id);

    activation.visit = Some([0x0c; 32]);
    let other_visit = crate::state::postgres_checkpointer::pipeline_tool_journal_activation_id(
        &authority,
        &activation,
        &policy,
    )
    .expect("other visit identity");
    assert_ne!(tool_id, other_visit);

    activation.visit = Some([0x0b; 32]);
    activation.root_thread_id = "thread-1/call-2".to_owned();
    let other_call = crate::state::postgres_checkpointer::pipeline_tool_journal_activation_id(
        &authority,
        &activation,
        &policy,
    )
    .expect("other call identity");
    assert_ne!(tool_id, other_call);
}

struct CountAttemptBody {
    invocations: Arc<std::sync::atomic::AtomicUsize>,
}

#[async_trait::async_trait]
impl adk_rust::graph::Node for CountAttemptBody {
    fn name(&self) -> &'static str {
        "lookup"
    }
    async fn execute(
        &self,
        _: &adk_rust::graph::NodeContext,
    ) -> Result<adk_rust::graph::NodeOutput, adk_rust::graph::GraphError> {
        unreachable!()
    }
}

#[async_trait::async_trait]
impl crate::agents::graph::node_recovery_runtime::NodeAttemptBody for CountAttemptBody {
    async fn execute_attempt(
        &self,
        _: &adk_rust::graph::NodeContext,
        _: &crate::agents::graph::node_recovery_runtime::NodeAttemptAuthority,
    ) -> Result<adk_rust::graph::NodeOutput, crate::agents::graph::node_recovery::NodeFailure> {
        self.invocations
            .fetch_add(1, std::sync::atomic::Ordering::SeqCst);
        Ok(adk_rust::graph::NodeOutput::new().with_update("result", serde_json::json!("ok")))
    }
}

fn tool_activation(thread: &str, step: u64, visit: Option<[u8; 32]>) -> NodeAttemptActivation {
    NodeAttemptActivation {
        root_thread_id: thread.to_owned(),
        node_id: "lookup".to_owned(),
        step,
        node_digest: [0x07; 32],
        input_digest: [0x09; 32],
        visit,
    }
}

/// FU-358 (pipeline root): `ApplicationCheckpointers` lends a call-scoped
/// journal factory that admits only the call's own thread and statically
/// admitted descendants, enforces a non-empty visit, and caps distinct
/// journals per call at `MAX_PIPELINE_TOOL_JOURNALS_PER_CALL` (64).
#[tokio::test]
#[ignore = "requires isolated PostgreSQL database creation through ELITEA_TEST_DATABASE_URL"]
async fn pipeline_tool_journals_enforce_scope_and_per_call_cap() {
    use crate::agents::graph::node_recovery_runtime::PipelineToolJournalAuthority as _;
    use std::collections::BTreeSet;

    let database = database().await;
    let family = Arc::new(
        root(database.pool.clone(), 1)
            .await
            .with_application_children(["delegate"].into_iter())
            .await
            .expect("activate root family"),
    );
    let lent = family
        .for_pipeline_tool_call(
            "thread-1/call-1".to_owned(),
            BTreeSet::from(["sub".to_owned()]),
        )
        .expect("call-scoped journal factory");
    let policy = NodeRecoveryPolicy::default();

    for bad in [
        tool_activation("thread-1", 0, None),
        tool_activation("thread-1", 0, Some([0x0b; 32])),
        tool_activation("thread-1/delegate", 0, Some([0x0b; 32])),
        tool_activation("thread-1/call-2", 0, Some([0x0b; 32])),
        tool_activation("thread-1/call-1/unadmitted", 0, Some([0x0b; 32])),
        tool_activation("thread-1/call-1", 0, None),
    ] {
        assert!(lent.open(&bad, &policy).await.is_err(), "{bad:?}");
    }
    assert_eq!(writers(&database.pool, "n1:%").await, 0);

    lent.open(
        &tool_activation("thread-1/call-1/sub", 0, Some([0x0c; 32])),
        &policy,
    )
    .await
    .expect("descendant opens");
    for step in 0..63_u64 {
        lent.open(
            &tool_activation("thread-1/call-1", step, Some([0x0b; 32])),
            &policy,
        )
        .await
        .expect("within per-call cap");
    }
    lent.open(
        &tool_activation("thread-1/call-1", 0, Some([0x0b; 32])),
        &policy,
    )
    .await
    .expect("re-opening same journal stays within cap");
    let cap_err = lent
        .open(
            &tool_activation("thread-1/call-1", 63, Some([0x0b; 32])),
            &policy,
        )
        .await
        .err()
        .expect("65th journal refused");
    assert!(cap_err.to_string().contains("journal_limit"), "{cap_err}");
    assert_eq!(writers(&database.pool, "n1:%").await, 64);
}

/// FU-358 (pipeline root): takeover of the run root fences both new journal
/// opens and already-opened journal handles under the superseded claim.
#[tokio::test]
#[ignore = "requires isolated PostgreSQL database creation through ELITEA_TEST_DATABASE_URL"]
async fn pipeline_tool_journals_fence_new_and_opened_handles_after_root_takeover() {
    use crate::agents::graph::node_recovery_runtime::{
        PipelineToolJournalAuthority as _, RecoverableNode,
    };
    use adk_rust::graph::{ExecutionConfig, Node as _, NodeContext};
    use std::collections::{BTreeSet, HashMap};
    use std::sync::atomic::{AtomicUsize, Ordering};

    let database = database().await;
    let family = Arc::new(
        root(database.pool.clone(), 1)
            .await
            .with_application_children(["delegate"].into_iter())
            .await
            .expect("activate root family"),
    );
    let policy = NodeRecoveryPolicy::default();
    let second_call = family
        .for_pipeline_tool_call("thread-1/call-2".to_owned(), BTreeSet::new())
        .expect("second call factory");
    let opened_before_takeover = second_call
        .open(
            &tool_activation("thread-1/call-2", 0, Some([0x0d; 32])),
            &policy,
        )
        .await
        .expect("claim 1 opens before takeover");
    let _claim_2 = root(database.pool.clone(), 2).await;

    let open_err = second_call
        .open(
            &tool_activation("thread-1/call-2", 1, Some([0x0d; 32])),
            &policy,
        )
        .await
        .err()
        .expect("superseded claim cannot open");
    assert!(
        open_err.to_string().contains("writer_not_current"),
        "{open_err}"
    );
    let stale_handle_err = opened_before_takeover
        .verify_applied_revision(0)
        .await
        .expect_err("already-opened journal handle must also be fenced after root takeover");
    assert!(
        stale_handle_err.to_string().contains("writer_not_current"),
        "{stale_handle_err}"
    );

    let invocations = Arc::new(AtomicUsize::new(0));
    let recoverable = RecoverableNode::new(
        Arc::new(CountAttemptBody {
            invocations: Arc::clone(&invocations),
        }),
        [0x07; 32],
        policy,
        Arc::clone(&second_call),
        None,
    );
    let ctx = NodeContext::new(
        HashMap::from([(
            crate::agents::graph::APPLICATION_VISIT_STATE_KEY.to_owned(),
            serde_json::json!("0d".repeat(32)),
        )]),
        ExecutionConfig::new("thread-1/call-2"),
        0,
    );
    let exec_err = recoverable
        .execute(&ctx)
        .await
        .err()
        .expect("superseded claim cannot execute");
    assert!(
        exec_err.to_string().contains("writer_not_current"),
        "{exec_err}"
    );
    assert_eq!(invocations.load(Ordering::SeqCst), 0);
}

/// FU-358 (ordinary chat root): `PostgresSessionService::pipeline_tool_journals`
/// fences `n1:` journals against `agent_session_writers` with zero upfront
/// checkpoint rows, and takeover of `agent_session_writers` alone fences claim 1
/// on both new opens and already-opened journals.
#[tokio::test]
#[ignore = "requires isolated PostgreSQL database creation through ELITEA_TEST_DATABASE_URL"]
async fn ordinary_session_pipeline_tool_journals_enforce_session_root_fence_and_takeover() {
    use crate::state::postgres_session_tests::install_schema as install_session_schema;
    use crate::state::{PostgresSessionService, SessionLimits, SessionWriterAuthority};
    use std::collections::BTreeSet;

    let database = database().await;
    install_session_schema(&database.pool).await;

    let activate_session = |attempt: u64| {
        let pool = database.pool.clone();
        async move {
            let auth = SessionWriterAuthority::new(
                "tenant-1".to_owned(),
                ProjectId::from_test_number(11),
                ProjectId::from_test_number(11),
                APPLICATION_CAPABILITY_ID,
                [0x41; 32],
                "thread-1".to_owned(),
                "elitea-agent".to_owned(),
                "user-1".to_owned(),
                "session-1".to_owned(),
                "execution-1".to_owned(),
                1,
                format!("claim-{attempt}"),
                attempt,
                attempt,
                1_700_000_000_000_000 + i64::try_from(attempt).unwrap(),
                format!("workload-{attempt}"),
                format!("producer-{attempt}"),
                [0x61; 32],
            )
            .expect("session writer authority");
            Arc::new(
                PostgresSessionService::activate(
                    pool,
                    auth,
                    SessionLimits::default(),
                    Arc::new(TestStateWriterLease::current()),
                )
                .await
                .expect("activate session"),
            )
        }
    };

    let session_1 = activate_session(1).await;
    // Zero checkpoint writer rows exist before any pipeline tool runs.
    assert_eq!(writers(&database.pool, "%").await, 0);

    let authority_1 = session_1.pipeline_tool_journals(CheckpointLimits::default());
    assert!(
        authority_1
            .for_pipeline_tool_call("thread-1".to_owned(), BTreeSet::new())
            .is_err(),
        "must refuse session root thread"
    );
    let factory_1 = authority_1
        .for_pipeline_tool_call("thread-1/call-1".to_owned(), BTreeSet::new())
        .expect("call factory");
    let policy = NodeRecoveryPolicy::default();
    let activation = NodeAttemptActivation {
        root_thread_id: "thread-1/call-1".to_owned(),
        node_id: "rev".to_owned(),
        step: 0,
        node_digest: [0x11; 32],
        input_digest: [0x22; 32],
        visit: Some([0x33; 32]),
    };
    let mut unscoped = activation.clone();
    unscoped.visit = None;
    assert!(factory_1.open(&unscoped, &policy).await.is_err());

    let opened_1 = factory_1
        .open(&activation, &policy)
        .await
        .expect("claim 1 opens journal under session writer");
    assert_eq!(writers(&database.pool, "n1:%").await, 1);

    // Claim 2 takes over ONLY `agent_session_writers`.
    let session_2 = activate_session(2).await;

    // Claim 1 is now fenced on both already-opened handles and new opens against `agent_session_writers`.
    let stale_err = opened_1
        .verify_applied_revision(0)
        .await
        .expect_err("already-opened session journal fenced after session takeover");
    assert!(
        stale_err.to_string().contains("writer_not_current"),
        "{stale_err}"
    );
    let mut next_step = activation.clone();
    next_step.step = 1;
    let err = factory_1
        .open(&next_step, &policy)
        .await
        .err()
        .expect("claim 1 fenced after session takeover");
    assert!(err.to_string().contains("writer_not_current"), "{err}");

    // Claim 2 opens the exact same journal cleanly under its own session claim.
    let factory_2 = session_2
        .pipeline_tool_journals(CheckpointLimits::default())
        .for_pipeline_tool_call("thread-1/call-1".to_owned(), BTreeSet::new())
        .expect("claim 2 call factory");
    factory_2
        .open(&activation, &policy)
        .await
        .expect("claim 2 takes over the same journal");
    assert_eq!(writers(&database.pool, "n1:%").await, 1);
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
#[ignore = "requires isolated PostgreSQL database creation through ELITEA_TEST_DATABASE_URL"]
async fn activate_children_enforces_129_thread_limit_idempotently_and_under_concurrency() {
    let database = database().await;
    let root = PostgresCheckpointer::activate(
        database.pool.clone(),
        writer("execution-1", "claim-1", 1, 1, [0x41; 32], [0x61; 32]),
        CheckpointLimits::default(),
        Arc::new(TestStateWriterLease::current()),
    )
    .await
    .expect("activate root");
    let auth_for = |thread: &str| {
        root.child_authority_for_test(thread.to_owned())
            .expect("child authority")
    };
    let batch_127: Vec<_> = (0..127).map(|i| auth_for(&format!("c-{i}"))).collect();
    root.activate_children_for_test(batch_127)
        .await
        .expect("1 root + 127 children == 128 succeeds");

    // Two concurrent activations race for the final 129th slot under FOR UPDATE.
    let barrier = Arc::new(tokio::sync::Barrier::new(2));
    let left_root = root.owned().expect("owned");
    let right_root = root.owned().expect("owned");
    let left_auth = auth_for("c-race-a");
    let right_auth = auth_for("c-race-b");
    let b1 = Arc::clone(&barrier);
    let b2 = Arc::clone(&barrier);
    let (left, right) = tokio::join!(
        async move {
            b1.wait().await;
            left_root.activate_children_for_test(vec![left_auth]).await
        },
        async move {
            b2.wait().await;
            right_root
                .activate_children_for_test(vec![right_auth])
                .await
        }
    );
    let results = [left, right];
    let ok_count = results.iter().filter(|r| r.is_ok()).count();
    let refused_count = results
        .iter()
        .filter(|r| {
            matches!(
                r,
                Err(PostgresCheckpointError::ResourceExhausted(
                    "the run's child thread limit is exceeded"
                ))
            )
        })
        .count();
    assert_eq!(ok_count, 1, "exactly one racer wins slot 129");
    assert_eq!(refused_count, 1, "exactly one racer is refused slot 130");
    assert_eq!(writers(&database.pool, "%").await, 129);

    // Re-admission of an already persisted thread at 129 is idempotent.
    root.activate_children_for_test(vec![auth_for("c-0")])
        .await
        .expect("idempotent re-admission at 129");

    // A brand new 130th thread fails with ResourceExhausted.
    let err = root
        .activate_children_for_test(vec![auth_for("c-130")])
        .await
        .expect_err("130th thread refused");
    assert!(matches!(
        err,
        PostgresCheckpointError::ResourceExhausted("the run's child thread limit is exceeded")
    ));

    assert_continuation_and_single_activation_limit(&database.pool).await;
}

async fn assert_continuation_and_single_activation_limit(pool: &PgPool) {
    // Cross-execution continuation (`execution-2`, `claim-2`) resuming the
    // SAME origin execution (`execution-1`) still sees all 129 live rows.
    let root_2 = PostgresCheckpointer::activate(
        pool.clone(),
        writer("execution-2", "claim-2", 2, 2, [0x41; 32], [0x61; 32]),
        CheckpointLimits::default(),
        Arc::new(TestStateWriterLease::current()),
    )
    .await
    .expect("activate continuation root");
    let auth_2 = |thread: &str| {
        root_2
            .child_authority_for_test(thread.to_owned())
            .expect("child authority 2")
    };
    root_2
        .activate_children_with_origin_for_test(vec![auth_2("c-0")], Some("execution-1"))
        .await
        .expect("idempotent re-admission across execution continuation");
    let err = root_2
        .activate_children_with_origin_for_test(vec![auth_2("c-130")], Some("execution-1"))
        .await
        .expect_err("130th thread refused across continuation of same origin");
    assert!(matches!(
        err,
        PostgresCheckpointError::ResourceExhausted("the run's child thread limit is exceeded")
    ));

    // A fresh message on the same chat (`origin = execution-2`) is isolated
    // from `execution-1`'s live child rows.
    root_2
        .activate_children_with_origin_for_test(vec![auth_2("msg2-c-0")], Some("execution-2"))
        .await
        .expect("fresh origin execution in same chat succeeds");

    // Single-thread `activate_under_root_for_origin` enforces the same 129 cap
    // for live graph threads within `execution-1` while excluding auxiliary
    // `n1:` / `d1:` / `/pt1=ledger` rows.
    let single_err = PostgresCheckpointer::activate_under_root_for_origin(
        pool.clone(),
        auth_2("c-130-single"),
        "thread-1",
        Some("execution-1"),
        CheckpointLimits::default(),
        Arc::new(TestStateWriterLease::current()),
        &Arc::new(crate::state::postgres_checkpointer::CheckpointIoCounters::default()),
    )
    .await
    .expect_err("activate_under_root_for_origin must refuse 130th live graph thread");
    assert!(matches!(
        single_err,
        PostgresCheckpointError::ResourceExhausted("the run's child thread limit is exceeded")
    ));
    PostgresCheckpointer::activate_under_root_for_origin(
        pool.clone(),
        auth_2("n1:aux-journal-at-129"),
        "thread-1",
        Some("execution-1"),
        CheckpointLimits::default(),
        Arc::new(TestStateWriterLease::current()),
        &Arc::new(crate::state::postgres_checkpointer::CheckpointIoCounters::default()),
    )
    .await
    .expect("auxiliary n1: journal does not consume graph thread budget");

    // Settling `execution-1` children frees their budget slots while keeping
    // every writer row intact as the stale-writer fence.
    root_2
        .settle_children_for_test("execution-1", vec!["c-0".to_owned()])
        .await
        .expect("settle c-0");
    assert_eq!(writers(pool, "c-%").await, 128);
    let settled_at: Option<chrono::DateTime<chrono::Utc>> = sqlx::query_scalar(
        "SELECT budget_settled_at FROM elitea_runtime.agent_graph_checkpoint_writers WHERE thread_id = 'c-0'",
    )
    .fetch_one(pool)
    .await
    .expect("query budget_settled_at");
    assert!(settled_at.is_some(), "settled row must carry timestamp");
    root_2
        .activate_children_with_origin_for_test(vec![auth_2("c-130")], Some("execution-1"))
        .await
        .expect("settling frees slot for sequential child under same origin");
    assert_eq!(writers(pool, "c-%").await, 129);
    assert_origin_sync_on_reactivation(pool, &root_2).await;
}

async fn assert_origin_sync_on_reactivation(pool: &PgPool, root_2: &PostgresCheckpointer) {
    let auth_2 = |thread: &str| {
        root_2
            .child_authority_for_test(thread.to_owned())
            .expect("child authority 2")
    };
    // Reactivating an unsettled child from a newer execution preserves its
    // original `budget_origin_execution_id` in both Postgres and memory.
    let unsettled_first = PostgresCheckpointer::activate_under_root_for_origin(
        pool.clone(),
        auth_2("origin-sync-unsettled"),
        "thread-1",
        Some("exec-a"),
        CheckpointLimits::default(),
        Arc::new(TestStateWriterLease::current()),
        &Arc::new(crate::state::postgres_checkpointer::CheckpointIoCounters::default()),
    )
    .await
    .expect("activate unsettled child under exec-a");
    assert_eq!(
        unsettled_first.effective_execution_budget_origin(),
        "exec-a"
    );
    let unsettled_reactivated = PostgresCheckpointer::activate_under_root_for_origin(
        pool.clone(),
        auth_2("origin-sync-unsettled"),
        "thread-1",
        Some("exec-b"),
        CheckpointLimits::default(),
        Arc::new(TestStateWriterLease::current()),
        &Arc::new(crate::state::postgres_checkpointer::CheckpointIoCounters::default()),
    )
    .await
    .expect("reactivate unsettled child under exec-b");
    assert_eq!(
        unsettled_reactivated.effective_execution_budget_origin(),
        "exec-a",
        "returned handle must sync persisted origin for unsettled row"
    );
    let unsettled_db_origin: Option<String> = sqlx::query_scalar(
        "SELECT budget_origin_execution_id FROM elitea_runtime.agent_graph_checkpoint_writers WHERE thread_id = 'origin-sync-unsettled'",
    )
    .fetch_one(pool)
    .await
    .expect("query unsettled origin");
    assert_eq!(unsettled_db_origin.as_deref(), Some("exec-a"));

    // Reactivating an already-settled child under a new origin clears
    // `budget_settled_at` and updates `budget_origin_execution_id` in both
    // Postgres and the returned handle.
    let settled_first = root_2
        .activate_children_with_origin_for_test(vec![auth_2("origin-sync-settled")], Some("exec-a"))
        .await
        .expect("activate settled test child under exec-a")
        .pop()
        .expect("one child");
    assert_eq!(settled_first.effective_execution_budget_origin(), "exec-a");
    root_2
        .settle_children_for_test("exec-a", vec!["origin-sync-settled".to_owned()])
        .await
        .expect("settle origin-sync-settled");
    let settled_reactivated = root_2
        .activate_children_with_origin_for_test(vec![auth_2("origin-sync-settled")], Some("exec-b"))
        .await
        .expect("reactivate settled test child under exec-b")
        .pop()
        .expect("one child");
    assert_eq!(
        settled_reactivated.effective_execution_budget_origin(),
        "exec-b",
        "returned handle must adopt new origin after settling"
    );
    let (settled_db_origin, settled_db_at): (Option<String>, Option<chrono::DateTime<chrono::Utc>>) =
        sqlx::query_as(
            "SELECT budget_origin_execution_id, budget_settled_at FROM elitea_runtime.agent_graph_checkpoint_writers WHERE thread_id = 'origin-sync-settled'",
        )
        .fetch_one(pool)
        .await
        .expect("query settled origin and timestamp");
    assert_eq!(settled_db_origin.as_deref(), Some("exec-b"));
    assert!(settled_db_at.is_none());
    assert_settle_scoping_and_prefix_isolation(pool, root_2).await;
}

async fn assert_settle_scoping_and_prefix_isolation(pool: &PgPool, root_2: &PostgresCheckpointer) {
    let auth_2 = |thread: &str| {
        root_2
            .child_authority_for_test(thread.to_owned())
            .expect("child authority 2")
    };
    // Cross-origin settle must leave `origin-sync-unsettled` (`exec-a`) live.
    root_2
        .settle_children_for_test("exec-other", vec!["origin-sync-unsettled".to_owned()])
        .await
        .expect("cross-origin settle is a no-op");
    let cross_origin_settled: Option<chrono::DateTime<chrono::Utc>> = sqlx::query_scalar(
        "SELECT budget_settled_at FROM elitea_runtime.agent_graph_checkpoint_writers WHERE thread_id = 'origin-sync-unsettled'",
    )
    .fetch_one(pool)
    .await
    .expect("query origin-sync-unsettled");
    assert!(cross_origin_settled.is_none());

    // Prefix isolation: settling `m1:abc` settles itself and `m1:abc/agent/pt1:xyz`,
    // while leaving sibling `m1:abcdef` and auxiliary `m1:abc/pt1=ledger` unsettled.
    root_2
        .activate_children_with_origin_for_test(
            vec![
                auth_2("m1:abc"),
                auth_2("m1:abcdef"),
                auth_2("m1:abc/agent/pt1:xyz"),
                auth_2("m1:abc/pt1=ledger"),
            ],
            Some("exec-prefix"),
        )
        .await
        .expect("activate prefix isolation rows");
    root_2
        .settle_children_for_test("exec-prefix", vec!["m1:abc".to_owned()])
        .await
        .expect("settle m1:abc");
    for (thread, expect_settled) in [
        ("m1:abc", true),
        ("m1:abc/agent/pt1:xyz", true),
        ("m1:abcdef", false),
        ("m1:abc/pt1=ledger", false),
    ] {
        let settled_at: Option<chrono::DateTime<chrono::Utc>> = sqlx::query_scalar(
            "SELECT budget_settled_at FROM elitea_runtime.agent_graph_checkpoint_writers WHERE thread_id = $1",
        )
        .bind(thread)
        .fetch_one(pool)
        .await
        .expect("query prefix row");
        assert_eq!(settled_at.is_some(), expect_settled, "{thread}");
    }
}

struct ChatMapBranches {
    pause_execution: String,
    current_execution: String,
}

#[async_trait::async_trait]
impl crate::agents::graph::ParallelBranchGraphFactory for ChatMapBranches {
    fn validate_branch(
        &self,
        _branch: &crate::agents::graph::ParallelBranchDefinition,
    ) -> Result<(), adk_rust::graph::GraphError> {
        Ok(())
    }

    fn requires_application_family(
        &self,
        _branch: &crate::agents::graph::ParallelBranchDefinition,
    ) -> bool {
        false
    }

    fn owned_definition_digest(
        &self,
        branch: &crate::agents::graph::ParallelBranchDefinition,
    ) -> Result<[u8; 32], adk_rust::graph::GraphError> {
        let mut digest = [0_u8; 32];
        digest.copy_from_slice(
            ring::digest::digest(&ring::digest::SHA256, branch.node().as_bytes()).as_ref(),
        );
        Ok(digest)
    }

    fn compile_branch(
        &self,
        branch: &crate::agents::graph::ParallelBranchDefinition,
        execution: crate::agents::graph::ParallelBranchExecution,
    ) -> Result<adk_rust::graph::CompiledGraph, adk_rust::graph::GraphError> {
        let pause_here = self.current_execution == self.pause_execution && branch.id() == "0";
        let id = branch.id().to_owned();
        let node = adk_rust::graph::FunctionNode::new("work", move |context| {
            let id = id.clone();
            async move {
                if pause_here && !context.state.contains_key("__elitea_hitl_resume_v1") {
                    return Ok(adk_rust::graph::NodeOutput::interrupt_with_data(
                        "Child paused.",
                        serde_json::json!({
                            "interrupt_id": format!("card-{id}"),
                            "tool_call_id": format!("call-{id}"),
                        }),
                    ));
                }
                Ok(adk_rust::graph::NodeOutput::new().with_update("out", serde_json::json!(id)))
            }
        });
        adk_rust::graph::StateGraph::with_channels(&["entity", "out", "__elitea_hitl_resume_v1"])
            .add_node(execution.wrap_node(node))
            .add_edge(adk_rust::graph::START, "work")
            .add_edge("work", adk_rust::graph::END)
            .compile()
            .map(|graph| {
                graph
                    .with_checkpointer_arc(execution.checkpointer())
                    .with_strict_channels()
            })
    }

    fn project_input(
        &self,
        _branch: &crate::agents::graph::ParallelBranchDefinition,
        parent: &adk_rust::graph::State,
    ) -> Result<adk_rust::graph::State, adk_rust::graph::GraphError> {
        Ok(HashMap::from([(
            "entity".to_owned(),
            parent
                .get("entity")
                .cloned()
                .unwrap_or(serde_json::Value::Null),
        )]))
    }

    fn project_result(
        &self,
        _branch: &crate::agents::graph::ParallelBranchDefinition,
        child: &adk_rust::graph::State,
    ) -> Result<crate::agents::graph::ParallelBranchTerminal, adk_rust::graph::GraphError> {
        let value = child
            .get("out")
            .cloned()
            .ok_or_else(|| adk_rust::graph::GraphError::Other("missing out".to_owned()))?;
        Ok(crate::agents::graph::ParallelBranchTerminal::Completed(
            serde_json::Map::from_iter([("out".to_owned(), value)]),
        ))
    }

    fn pause_cards(
        &self,
        _branch: &crate::agents::graph::ParallelBranchDefinition,
        pause: &crate::agents::graph::ParallelBranchPause,
    ) -> Result<Vec<crate::agents::graph::ParallelPauseCard>, adk_rust::graph::GraphError> {
        let adk_rust::graph::interrupt::Interrupt::Dynamic {
            data: Some(data), ..
        } = &pause.interrupt
        else {
            return Err(adk_rust::graph::GraphError::Other(
                "missing pause".to_owned(),
            ));
        };
        Ok(vec![serde_json::from_value(data.clone()).map_err(
            |_| adk_rust::graph::GraphError::Other("malformed pause".to_owned()),
        )?])
    }

    async fn resume_input(
        &self,
        _branch: &crate::agents::graph::ParallelBranchDefinition,
        _pause: &crate::agents::graph::ParallelBranchPause,
        decisions: &[crate::agents::graph::ParallelDecision],
    ) -> Result<adk_rust::graph::State, adk_rust::graph::GraphError> {
        Ok(HashMap::from([(
            "__elitea_hitl_resume_v1".to_owned(),
            serde_json::json!({"action": decisions.first().map(|d| d.action.clone())}),
        )]))
    }
}

fn ten_item_map_source() -> crate::agents::graph::FanoutSource {
    use crate::agents::graph::map_reduce::{MapDefinition, MapReduction};
    use crate::agents::graph::{FanoutSource, MapSource};
    let map = MapDefinition {
        id: "map_ten".to_owned(),
        worker: "work".to_owned(),
        source: "entities".to_owned(),
        item: "entity".to_owned(),
        index: "item_index".to_owned(),
        broadcast: Vec::new(),
        outputs: vec!["out".to_owned()],
        destination: "mapped".to_owned(),
        max_items: 10,
        max_concurrency: 5,
        reduction: Some(MapReduction::OrderedCollection),
        policy: None,
    };
    FanoutSource::Map(MapSource::new(map, [0x22; 32]).expect("MapSource"))
}

fn chat_map_graph(
    family: &Arc<crate::state::postgres_checkpointer::ApplicationCheckpointers>,
    current_execution: &str,
    attempt: u64,
    resume: bool,
    pause_execution: &str,
    decisions: Option<Arc<crate::agents::graph::fanout_test_ledger::LedgerClient>>,
) -> (
    adk_rust::graph::CompiledGraph,
    Arc<crate::agents::graph::AdkParallelBranchRuntime>,
) {
    use crate::agents::graph::fanout_turn::FanoutTurnAuthority;
    use crate::agents::graph::{
        AdkParallelBranchRuntime, DurableParallelNode, ParallelCheckpointAuthority as _,
        ParallelOccurrenceCheckpointer,
    };
    let turn = Arc::new(
        FanoutTurnAuthority::new(
            family.clone(),
            "thread-1",
            current_execution,
            attempt,
            resume,
        )
        .expect("turn authority"),
    );
    let occurrence = Arc::new(ParallelOccurrenceCheckpointer::new(turn.clone()));
    let runtime = Arc::new(AdkParallelBranchRuntime::new(
        turn,
        Arc::new(ChatMapBranches {
            pause_execution: pause_execution.to_owned(),
            current_execution: current_execution.to_owned(),
        }),
        Arc::clone(&occurrence),
    ));
    let mut node = DurableParallelNode::from_source(ten_item_map_source(), runtime.clone());
    if let Some(budget) = family.run_fanout_budget() {
        node = node.with_run_budget(budget, 1, 0);
    }
    if let Some(decisions) = decisions {
        node = node.with_decisions(decisions);
    }
    let graph = adk_rust::graph::StateGraph::with_channels(&["entities", "mapped"])
        .add_node(node)
        .add_edge(adk_rust::graph::START, "map_ten")
        .add_edge("map_ten", adk_rust::graph::END)
        .compile()
        .expect("compile map graph")
        .with_checkpointer_arc(occurrence)
        .with_strict_channels();
    (graph, runtime)
}

async fn simulate_crashed_message(
    family: &Arc<crate::state::postgres_checkpointer::ApplicationCheckpointers>,
    execution: &str,
    attempt: u64,
    input: adk_rust::graph::State,
) {
    use adk_rust::graph::{ExecutionConfig, GraphError};
    let (graph, _runtime) = chat_map_graph(family, execution, attempt, false, execution, None);
    let GraphError::Interrupted(_) = graph
        .invoke(input, ExecutionConfig::new("thread-1"))
        .await
        .expect_err("message 12 pauses without joining to leave unsettled m1 rows")
    else {
        panic!("expected unsettled pause on message 12");
    };
}

async fn run_paused_and_resumed_message(
    pool: &PgPool,
    family: &Arc<crate::state::postgres_checkpointer::ApplicationCheckpointers>,
    execution: &str,
    attempt: &mut u64,
    input: adk_rust::graph::State,
) {
    use crate::agents::graph::fanout_test_ledger::TestLedger;
    use crate::agents::graph::{FANOUT_PARKED_SCHEMA, ParallelCheckpointAuthority as _};
    use adk_rust::graph::{ExecutionConfig, GraphError, interrupt::Interrupt};

    let (graph, _runtime) = chat_map_graph(family, execution, *attempt, false, "msg-5", None);
    let GraphError::Interrupted(interrupted) = graph
        .invoke(input, ExecutionConfig::new("thread-1"))
        .await
        .expect_err("message 5 pauses on item 0")
    else {
        panic!("expected pause on message 5");
    };
    let unsettled_paused: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM elitea_runtime.agent_graph_checkpoint_writers WHERE budget_origin_execution_id = 'msg-5' AND budget_settled_at IS NULL",
    )
    .fetch_one(pool)
    .await
    .expect("count unsettled msg-5");
    assert_eq!(unsettled_paused, 10, "paused children remain live");

    let Interrupt::Dynamic {
        data: Some(pause), ..
    } = interrupted.interrupt
    else {
        panic!("expected parked pause data");
    };
    assert_eq!(pause["schema"], FANOUT_PARKED_SCHEMA);
    let ledger = TestLedger::new();
    for card in pause["pending"].as_array().expect("cards") {
        ledger.decide(
            card["interrupt_key"].as_str().expect("key"),
            "approve",
            None,
        );
    }

    *attempt += 1;
    let resumed_family = Arc::new(
        PostgresCheckpointer::activate(
            pool.clone(),
            writer(
                "msg-5-resume",
                &format!("claim-{attempt}"),
                *attempt,
                *attempt,
                [0x41; 32],
                [0x61; 32],
            ),
            CheckpointLimits::default(),
            Arc::new(TestStateWriterLease::current()),
        )
        .await
        .expect("activate msg-5 resume")
        .with_application_paths(&[])
        .await
        .expect("resume family"),
    );
    let (resumed_graph, _runtime) = chat_map_graph(
        &resumed_family,
        "msg-5-resume",
        *attempt,
        true,
        "msg-5",
        Some(ledger.client(*attempt)),
    );
    let result = resumed_graph
        .invoke(
            HashMap::new(),
            ExecutionConfig::new("thread-1").with_resume_from(&interrupted.checkpoint_id),
        )
        .await
        .expect("message 5 resume joins");
    assert_eq!(result["mapped"].as_array().map(Vec::len), Some(10));
    let settled_msg5: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM elitea_runtime.agent_graph_checkpoint_writers WHERE budget_origin_execution_id = 'msg-5' AND budget_settled_at IS NOT NULL",
    )
    .fetch_one(pool)
    .await
    .expect("count settled msg-5");
    assert_eq!(
        settled_msg5, 10,
        "resumed msg-5 keeps origin and settles all 10"
    );
    assert_eq!(
        resumed_family
            .run_fanout_budget()
            .expect("budget")
            .thread_count(),
        1
    );
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
#[ignore = "requires isolated PostgreSQL database creation through ELITEA_TEST_DATABASE_URL"]
async fn twenty_messages_in_one_chat_with_a_map_of_ten_succeed_and_resume_keeps_origin() {
    use crate::agents::graph::ParallelCheckpointAuthority as _;
    use adk_rust::graph::ExecutionConfig;

    let database = database().await;
    let pool = &database.pool;
    let mut attempt = 0_u64;
    let entities: Vec<serde_json::Value> = (0..10)
        .map(|i| serde_json::json!(format!("m{i}")))
        .collect();

    for msg in 1..=20_u64 {
        attempt += 1;
        let execution = format!("msg-{msg}");
        let family = Arc::new(
            PostgresCheckpointer::activate(
                pool.clone(),
                writer(
                    &execution,
                    &format!("claim-{attempt}"),
                    attempt,
                    attempt,
                    [0x41; 32],
                    [0x61; 32],
                ),
                CheckpointLimits::default(),
                Arc::new(TestStateWriterLease::current()),
            )
            .await
            .expect("activate message root")
            .with_application_paths(&[])
            .await
            .expect("root family"),
        );

        let budget = family.run_fanout_budget().expect("run budget");
        let input = HashMap::from([(
            "entities".to_owned(),
            serde_json::Value::Array(entities.clone()),
        )]);

        if msg == 12 {
            // Simulate a crash after preparing children without joining/settling.
            simulate_crashed_message(&family, &execution, attempt, input).await;
            continue;
        }
        if msg == 5 {
            // Message 5 pauses, then resumes under a new execution id while
            // preserving `budget_origin_execution_id = 'msg-5'`.
            run_paused_and_resumed_message(pool, &family, &execution, &mut attempt, input).await;
            continue;
        }

        let (graph, _runtime) = chat_map_graph(&family, &execution, attempt, false, "msg-5", None);
        let result = graph
            .invoke(input, ExecutionConfig::new("thread-1"))
            .await
            .unwrap_or_else(|error| panic!("message {msg} failed: {error}"));
        assert_eq!(result["mapped"].as_array().map(Vec::len), Some(10));
        assert_eq!(
            budget.thread_count(),
            1,
            "only root stays live after msg {msg}"
        );
    }

    let total_children = writers(pool, "m1:%").await;
    assert_eq!(
        total_children, 200,
        "all 200 child fence rows remain preserved"
    );
    let settled_children: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM elitea_runtime.agent_graph_checkpoint_writers WHERE thread_id LIKE 'm1:%' AND budget_settled_at IS NOT NULL",
    )
    .fetch_one(pool)
    .await
    .expect("count settled");
    let unsettled_children: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM elitea_runtime.agent_graph_checkpoint_writers WHERE thread_id LIKE 'm1:%' AND budget_settled_at IS NULL",
    )
    .fetch_one(pool)
    .await
    .expect("count unsettled");
    assert_eq!(settled_children, 190, "19 joined messages settled");
    assert_eq!(
        unsettled_children, 10,
        "only crashed msg-12 stays unsettled"
    );
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
#[ignore = "requires isolated PostgreSQL database creation through ELITEA_TEST_DATABASE_URL"]
async fn three_sequential_maps_of_64_in_one_run_succeed_on_postgres_and_budget() {
    use crate::agents::graph::ParallelCheckpointAuthority as _;
    use crate::agents::graph::compiler::{
        ParallelCompilerBinding, PipelineDefinition, PipelineNodeRuntimes,
    };
    use adk_rust::graph::ExecutionConfig;

    const THREE_MAPS_64: &str = r"
entry_point: map_1
state:
  entities: {type: list, value: []}
  item_result: {type: str, value: ''}
  mapped_1: {type: list, value: []}
  mapped_2: {type: list, value: []}
  mapped_3: {type: list, value: []}
nodes:
  - {id: map_1, type: map, worker: render_1, source: entities, item: entity, index: item_index, outputs: [item_result], destination: mapped_1, max_items: 64, max_concurrency: 8, reduction: ordered_collection, transition: map_2}
  - {id: map_2, type: map, worker: render_2, source: entities, item: entity, index: item_index, outputs: [item_result], destination: mapped_2, max_items: 64, max_concurrency: 8, reduction: ordered_collection, transition: map_3}
  - {id: map_3, type: map, worker: render_3, source: entities, item: entity, index: item_index, outputs: [item_result], destination: mapped_3, max_items: 64, max_concurrency: 8, reduction: ordered_collection, transition: END}
  - {id: render_1, type: state_modifier, input: [entity, item_index], output: [item_result], template: '{{ entity }}-{{ item_index }}'}
  - {id: render_2, type: state_modifier, input: [entity, item_index], output: [item_result], template: '{{ entity }}-{{ item_index }}'}
  - {id: render_3, type: state_modifier, input: [entity, item_index], output: [item_result], template: '{{ entity }}-{{ item_index }}'}
";
    let database = database().await;
    let pool = &database.pool;
    let family = Arc::new(
        PostgresCheckpointer::activate(
            pool.clone(),
            writer(
                "execution-seq-3x64",
                "claim-1",
                1,
                1,
                [0x41; 32],
                [0x61; 32],
            ),
            CheckpointLimits::default(),
            Arc::new(TestStateWriterLease::current()),
        )
        .await
        .expect("activate root")
        .with_application_paths(&[])
        .await
        .expect("root family"),
    );
    let budget = family.run_fanout_budget().expect("shared run budget");
    let checkpointer: Arc<dyn adk_rust::graph::Checkpointer> = family.clone();
    let runtimes =
        PipelineNodeRuntimes::default().with_parallel(ParallelCompilerBinding::for_tests(
            family.clone(),
            tokio::time::Instant::now() + Duration::from_secs(60),
            None,
        ));
    let definition = PipelineDefinition::from_yaml(THREE_MAPS_64).expect("3x64 Map YAML");
    let graph = definition
        .compile_subgraph_with_runtime(checkpointer, &runtimes)
        .expect("compile 3x64 pipeline");
    let entities: Vec<serde_json::Value> = (0..64)
        .map(|i| serde_json::json!(format!("e{i}")))
        .collect();
    let state = graph
        .invoke(
            HashMap::from([("entities".to_owned(), serde_json::Value::Array(entities))]),
            ExecutionConfig::new("thread-1"),
        )
        .await
        .expect("three sequential Maps of 64 succeed on Postgres");
    for key in ["mapped_1", "mapped_2", "mapped_3"] {
        assert_eq!(state[key].as_array().map(Vec::len), Some(64), "{key}");
    }
    assert_eq!(
        writers(pool, "m1:%").await,
        192,
        "all 192 child fence rows remain preserved"
    );
    let settled: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM elitea_runtime.agent_graph_checkpoint_writers WHERE thread_id LIKE 'm1:%' AND budget_origin_execution_id = 'execution-seq-3x64' AND budget_settled_at IS NOT NULL",
    )
    .fetch_one(pool)
    .await
    .expect("count settled 3x64 rows");
    assert_eq!(settled, 192);
    assert_eq!(budget.thread_count(), 1, "only root lease remains live");
}

/// SEC-02 (PG18): a stale claim that lost `run_root_thread_id` cannot settle a
/// nested branch's stopped occurrence rows even if the nested branch row itself
/// was never touched by the new claim.
#[tokio::test]
#[ignore = "requires isolated PostgreSQL database creation through ELITEA_TEST_DATABASE_URL"]
async fn stale_claim_cannot_settle_nested_stopped_occurrence() {
    use crate::agents::graph::{ParallelCheckpointAppender as _, ParallelChildOrigin};

    let database = database().await;
    let pool = &database.pool;
    let root_1 = root(pool.clone(), 1).await;
    let nested_1 = root_1
        .activate_children_with_origin_for_test(
            vec![
                root_1
                    .child_authority_for_test("p1:outer".to_owned())
                    .unwrap(),
            ],
            Some("execution-1"),
        )
        .await
        .expect("activate outer branch")
        .into_iter()
        .next()
        .expect("outer writer");
    nested_1
        .activate_children_with_origin_for_test(
            vec![
                nested_1
                    .child_authority_for_test("m1:inner-0".to_owned())
                    .unwrap(),
            ],
            Some("execution-1"),
        )
        .await
        .expect("activate inner child");

    // Claim 2 supersedes the root writer without touching `p1:outer`.
    let _root_2 = root(pool.clone(), 2).await;

    let origin = ParallelChildOrigin {
        execution_id: "execution-1".to_owned(),
        generation: 1,
    };
    let err = nested_1
        .settle_stopped_occurrence("p1:outer", &origin, &["m1:inner-0".to_owned()])
        .await
        .expect_err("stale claim must fail root fence check");
    assert!(
        err.to_string().contains("writer_not_current"),
        "expected WriterNotCurrent, got {err}"
    );
    let settled_at: Option<chrono::DateTime<chrono::Utc>> = sqlx::query_scalar(
        "SELECT budget_settled_at FROM elitea_runtime.agent_graph_checkpoint_writers WHERE thread_id = 'm1:inner-0'",
    )
    .fetch_one(pool)
    .await
    .expect("query inner row");
    assert!(settled_at.is_none());
}

/// SEC-02 (PG18): `settle_stopped_occurrence` stamps `budget_settled_at` on the
/// stopped inner fan-out's writer rows and descendants while keeping every
/// writer row and `writer_claim_id` intact as the stale-writer fence.
#[tokio::test]
#[ignore = "requires isolated PostgreSQL database creation through ELITEA_TEST_DATABASE_URL"]
async fn stopped_occurrence_settles_nested_writer_rows_keeping_fence() {
    use crate::agents::graph::{ParallelCheckpointAppender as _, ParallelChildOrigin};

    let database = database().await;
    let pool = &database.pool;
    let root_1 = root(pool.clone(), 1).await;
    let nested = root_1
        .activate_children_with_origin_for_test(
            vec![
                root_1
                    .child_authority_for_test("p1:outer".to_owned())
                    .unwrap(),
            ],
            Some("execution-1"),
        )
        .await
        .expect("activate outer branch")
        .into_iter()
        .next()
        .expect("outer writer");
    nested
        .activate_children_with_origin_for_test(
            vec![
                nested
                    .child_authority_for_test("m1:stopped-0".to_owned())
                    .unwrap(),
                nested
                    .child_authority_for_test("m1:stopped-0/agent/pt1:call".to_owned())
                    .unwrap(),
                nested
                    .child_authority_for_test("m1:stopped-00".to_owned())
                    .unwrap(),
            ],
            Some("execution-1"),
        )
        .await
        .expect("activate inner rows");

    let origin = ParallelChildOrigin {
        execution_id: "execution-1".to_owned(),
        generation: 1,
    };
    nested
        .settle_stopped_occurrence("p1:outer", &origin, &["m1:stopped-0".to_owned()])
        .await
        .expect("current claim settles stopped occurrence");

    for (thread, expect_settled) in [
        ("m1:stopped-0", true),
        ("m1:stopped-0/agent/pt1:call", true),
        ("m1:stopped-00", false),
    ] {
        let (claim_id, settled_at): (String, Option<chrono::DateTime<chrono::Utc>>) =
            sqlx::query_as(
                "SELECT writer_claim_id, budget_settled_at FROM elitea_runtime.agent_graph_checkpoint_writers WHERE thread_id = $1",
            )
            .bind(thread)
            .fetch_one(pool)
            .await
            .expect("query writer row");
        assert_eq!(claim_id, "claim-1", "fence row preserved for {thread}");
        assert_eq!(settled_at.is_some(), expect_settled, "{thread}");
    }
}

/// A stale claim that lost `run_root_thread_id` cannot save a nested join
/// checkpoint on `p1:outer` or stamp `budget_settled_at` on `m1:inner-0` even
/// when Claim 2 never touched `p1:outer`.
#[tokio::test]
#[ignore = "requires isolated PostgreSQL database creation through ELITEA_TEST_DATABASE_URL"]
async fn stale_claim_cannot_save_nested_join_checkpoint_or_settle_children() {
    use crate::agents::graph::{ParallelCheckpointAppender as _, ParallelChildOrigin};

    let database = database().await;
    let pool = &database.pool;
    let root_1 = root(pool.clone(), 1).await;
    let nested_1 = root_1
        .activate_children_with_origin_for_test(
            vec![
                root_1
                    .child_authority_for_test("p1:outer".to_owned())
                    .unwrap(),
            ],
            Some("execution-1"),
        )
        .await
        .expect("activate outer branch")
        .into_iter()
        .next()
        .expect("outer writer");
    nested_1
        .activate_children_with_origin_for_test(
            vec![
                nested_1
                    .child_authority_for_test("m1:inner-0".to_owned())
                    .unwrap(),
            ],
            Some("execution-1"),
        )
        .await
        .expect("activate inner child");

    // Persist an initial occurrence checkpoint on `p1:outer` under Claim 1.
    let mut occurrence_row = Checkpoint::new(
        "p1:outer",
        HashMap::new(),
        1,
        vec!["inner_parallel".to_owned()],
    );
    occurrence_row.metadata.insert(
        crate::agents::graph::OCCURRENCE_KEY.to_owned(),
        serde_json::json!({
            "origin": ParallelChildOrigin {
                execution_id: "execution-1".to_owned(),
                generation: 1,
            },
            "children": ["m1:inner-0"],
        }),
    );
    let head_id = nested_1
        .append_after_head(None, &occurrence_row)
        .await
        .expect("save initial occurrence checkpoint under Claim 1");

    // Claim 2 supersedes the root writer without touching `p1:outer`.
    let _root_2 = root(pool.clone(), 2).await;

    let join_row = Checkpoint::new("p1:outer", HashMap::new(), 2, Vec::new());
    occurrence_row.checkpoint_id = head_id;
    let expected_head = crate::agents::graph::ParentHead::of(occurrence_row);
    let append_err = nested_1
        .append_after_head(Some(&expected_head), &join_row)
        .await
        .expect_err("stale claim must fail root fence check on append_after_head");
    assert!(
        append_err.to_string().contains("writer_not_current"),
        "expected WriterNotCurrent, got {append_err}"
    );
    let save_err = nested_1
        .save(&join_row)
        .await
        .expect_err("stale claim must fail root fence check on save");
    assert!(
        save_err.to_string().contains("writer_not_current"),
        "expected WriterNotCurrent, got {save_err}"
    );
    let settled_at: Option<chrono::DateTime<chrono::Utc>> = sqlx::query_scalar(
        "SELECT budget_settled_at FROM elitea_runtime.agent_graph_checkpoint_writers WHERE thread_id = 'm1:inner-0'",
    )
    .fetch_one(pool)
    .await
    .expect("query inner row");
    assert!(settled_at.is_none());
}
