//! A call that `elitea-vector` refused because too many upserts were running
//! is sent again, a bounded number of times, and nothing else is.

use std::time::Duration;

use elitea_object_ids::ProjectId;
use elitea_vector_index::client::{UpsertRetry, toolkit_namespace};
use elitea_vector_index::error::busy_status;
use elitea_vector_index::testing::FakeVector;
use elitea_vector_index::{ClientConfig, Error, VectorClient, pb};
use tonic::{Code, Status};

const NS: &str = "0b0f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5b";
const TOKEN: &str = "elvc_token-for-project-a";

fn space() -> pb::EmbeddingSpace {
    pb::EmbeddingSpace {
        model_slug: "test-model".to_owned(),
        dimension: 3,
    }
}

fn point(chunk: usize) -> pb::Point {
    pb::Point {
        document_key: "d".to_owned(),
        document_version: "v1".to_owned(),
        chunk_id: chunk.to_string(),
        chunk_type: "document".to_owned(),
        text: "hello".to_owned(),
        metadata_json: "{}".to_owned(),
        vector: vec![1.0, 0.0, 0.0],
        ..pb::Point::default()
    }
}

fn quick(retries: u32) -> UpsertRetry {
    UpsertRetry {
        retries,
        first_pause: Duration::from_millis(1),
        longest_pause: Duration::from_millis(5),
        budget: Duration::from_secs(60),
    }
}

async fn client_of(fake: FakeVector, retry: UpsertRetry) -> VectorClient {
    let (address, server) = fake.serve().await.expect("serve");
    // The server task ends with the test's runtime.
    drop(server);
    let mut config = ClientConfig::new(format!("http://{address}"));
    config.allow_insecure = true;
    VectorClient::connect_lazy(&config)
        .expect("client")
        .with_upsert_retry(retry)
}

fn fake() -> FakeVector {
    FakeVector::new(&[(TOKEN, ProjectId::from_test_number(1))])
}

fn upserts(fake: &FakeVector) -> usize {
    fake.calls()
        .iter()
        .filter(|method| **method == "upsert")
        .count()
}

#[tokio::test]
async fn a_busy_refusal_is_repeated_until_the_call_succeeds_and_writes_each_point_once() {
    let fake = fake();
    fake.fail_call("upsert", 1, busy_status("busy"));
    fake.fail_call("upsert", 2, busy_status("busy"));
    let client = client_of(fake.clone(), quick(4)).await;
    let token = TOKEN.to_owned();

    let summary = client
        .upsert(
            &token,
            space(),
            toolkit_namespace(NS),
            (0..3).map(point).collect(),
        )
        .await
        .expect("the third attempt is served");

    assert_eq!(summary.upserted, 3);
    assert_eq!(
        upserts(&fake),
        3,
        "two refusals and the call that was served"
    );
    assert_eq!(
        fake.point_count(),
        3,
        "a repeated call changes nothing twice"
    );
}

#[tokio::test]
async fn calls_that_are_refused_in_the_middle_of_a_stream_and_sent_again_leave_one_copy_of_each_point()
 {
    // One turn, so most of six callers are refused at some batch of their
    // three: a batch that was written by a refused attempt is written again by
    // the repeat. All six send the same 1,100 points.
    let fake = fake().with_upsert_gate(1, Duration::from_millis(20), Duration::from_millis(1));
    let patient = UpsertRetry {
        retries: 1000,
        first_pause: Duration::from_millis(5),
        longest_pause: Duration::from_millis(30),
        budget: Duration::from_secs(120),
    };
    let client = client_of(fake.clone(), patient).await;
    let mut tasks = Vec::new();
    for _ in 0..6 {
        let client = client.clone();
        tasks.push(tokio::spawn(async move {
            let token = TOKEN.to_owned();
            client
                .upsert(
                    &token,
                    space(),
                    toolkit_namespace(NS),
                    (0..1100).map(point).collect(),
                )
                .await
        }));
    }
    for task in tasks {
        let summary = task.await.expect("task").expect("served in the end");
        assert_eq!(summary.upserted, 1100);
    }

    assert!(upserts(&fake) > 6, "some call was refused and sent again");
    assert_eq!(fake.point_count(), 1100, "one copy of each point");
}

#[tokio::test]
async fn a_refusal_that_is_not_the_busy_one_is_not_repeated() {
    for status in [
        Status::resource_exhausted("the vector service holds at most 64 collections"),
        Status::out_of_range("message too large"),
        Status::invalid_argument("no"),
        Status::unavailable("down"),
    ] {
        let code = status.code();
        let fake = fake();
        fake.fail_call("upsert", 1, status);
        let client = client_of(fake.clone(), quick(4)).await;
        let token = TOKEN.to_owned();

        let error = client
            .upsert(&token, space(), toolkit_namespace(NS), vec![point(0)])
            .await
            .expect_err("a final refusal");

        assert!(
            matches!(error, Error::Rpc { code: got, .. } if got == code),
            "{error}"
        );
        assert_eq!(upserts(&fake), 1, "{code:?} is final");
    }
}

#[tokio::test]
async fn the_repeats_stop_after_the_configured_number_and_the_last_refusal_is_returned() {
    let fake = fake();
    for attempt in 1..=10 {
        fake.fail_call("upsert", attempt, busy_status("busy"));
    }
    let client = client_of(fake.clone(), quick(3)).await;
    let token = TOKEN.to_owned();

    let error = client
        .upsert(&token, space(), toolkit_namespace(NS), vec![point(0)])
        .await
        .expect_err("refused every time");

    assert!(matches!(
        error,
        Error::Rpc {
            code: Code::ResourceExhausted,
            ..
        }
    ));
    assert_eq!(upserts(&fake), 4, "the first call and three repeats");
}

#[tokio::test]
async fn the_time_budget_ends_the_repeats_before_their_number_does() {
    let fake = fake();
    for attempt in 1..=10 {
        fake.fail_call("upsert", attempt, busy_status("busy"));
    }
    let retry = UpsertRetry {
        retries: 9,
        first_pause: Duration::from_secs(30),
        longest_pause: Duration::from_secs(30),
        budget: Duration::from_secs(1),
    };
    let client = client_of(fake.clone(), retry).await;
    let token = TOKEN.to_owned();

    let started = std::time::Instant::now();
    let error = client
        .upsert(&token, space(), toolkit_namespace(NS), vec![point(0)])
        .await
        .expect_err("the pause does not fit the budget");

    assert!(matches!(
        error,
        Error::Rpc {
            code: Code::ResourceExhausted,
            ..
        }
    ));
    assert_eq!(upserts(&fake), 1);
    assert!(
        started.elapsed() < Duration::from_secs(20),
        "no 30 s pause was slept"
    );
}

#[tokio::test]
async fn cancelling_the_call_ends_the_wait_between_attempts() {
    let fake = fake();
    fake.fail_call("upsert", 1, busy_status("busy"));
    let retry = UpsertRetry {
        retries: 4,
        first_pause: Duration::from_secs(3600),
        longest_pause: Duration::from_secs(3600),
        budget: Duration::from_secs(7200),
    };
    let client = client_of(fake.clone(), retry).await;
    let handle = tokio::spawn(async move {
        let token = TOKEN.to_owned();
        client
            .upsert(&token, space(), toolkit_namespace(NS), vec![point(0)])
            .await
    });
    // Wait until the refused attempt happened: the call is now in its pause.
    for _ in 0..200 {
        if upserts(&fake) == 1 {
            break;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    assert_eq!(upserts(&fake), 1);
    tokio::time::sleep(Duration::from_millis(100)).await;

    handle.abort();
    let outcome = tokio::time::timeout(Duration::from_secs(10), handle)
        .await
        .expect("the cancelled call ended within the test's bound");
    assert!(outcome.expect_err("cancelled").is_cancelled());
    assert_eq!(upserts(&fake), 1, "nothing was sent after the cancel");
}

#[tokio::test]
async fn more_callers_than_turns_all_finish_with_slow_storage_and_fail_without_the_repeat() {
    let callers = 24;
    let run = move |retry: UpsertRetry| async move {
        // Four turns, 40 ms of storage for each batch, a wait of 30 ms for a
        // turn: of 24 callers at once most are refused at first.
        let fake = fake().with_upsert_gate(4, Duration::from_millis(40), Duration::from_millis(30));
        let client = client_of(fake.clone(), retry).await;
        let mut tasks = Vec::new();
        for caller in 0..callers {
            let client = client.clone();
            tasks.push(tokio::spawn(async move {
                let token = TOKEN.to_owned();
                client
                    .upsert(&token, space(), toolkit_namespace(NS), vec![point(caller)])
                    .await
            }));
        }
        let mut failed = 0;
        for task in tasks {
            if task.await.expect("task").is_err() {
                failed += 1;
            }
        }
        (failed, fake.point_count())
    };

    let (failed_without, _) = run(UpsertRetry::none()).await;
    assert!(
        failed_without > 0,
        "the gate refuses some of {callers} callers"
    );

    let patient = UpsertRetry {
        retries: 200,
        first_pause: Duration::from_millis(5),
        longest_pause: Duration::from_millis(60),
        budget: Duration::from_secs(120),
    };
    let (failed, stored) = run(patient).await;
    assert_eq!(failed, 0, "every caller is served in the end");
    assert_eq!(stored, callers, "one point each");
}
