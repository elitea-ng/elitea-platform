use std::future::Future;
use std::pin::pin;
use std::sync::Mutex;
use std::task::{Context, Waker};

use elitea_agent_runtime::security_signals::{Confidence, Disposition, NoopSink};

use super::*;

fn identity() -> ExecutionIdentityV1 {
    ExecutionIdentityV1 {
        tenant_id: "tenant-1".to_owned(),
        resource_project_id: "00000000-0000-0000-0000-000000000007".to_owned(),
        projection_project_id: "00000000-0000-0000-0000-000000000007".to_owned(),
        command_id: "command-1".to_owned(),
        execution_id: "0f4c3c55-6a51-4d8e-9a0e-3c2f9c8e1a77".to_owned(),
        generation: 3,
    }
}

fn fence() -> ExecutionFenceV1 {
    ExecutionFenceV1 {
        workload_session_id: "session-1".to_owned(),
        claim_attempt: 2,
        lease_epoch: 5,
        producer_id: "producer-1".to_owned(),
        fence_token: vec![7; 32],
    }
}

fn binding() -> SignalFrameBinding {
    SignalFrameBinding::new(identity(), fence()).expect("binding")
}

fn draft() -> SignalDraft {
    SignalDraft::new(
        SignalType::EgressHostRefused,
        Disposition::Blocked,
        Confidence::High,
    )
    .with_label("reason:host-not-allowed")
    .with_destination("api.example.com", 443)
}

/// A sender whose send never returns.
struct NeverReturns;

#[async_trait]
impl SignalFrameSender for NeverReturns {
    async fn send_signal(&self, _frame: ExecutionOutputFrameV1) -> Result<(), SignalSendError> {
        std::future::pending().await
    }
}

/// A sender that records every frame and acknowledges it.
#[derive(Default)]
struct Recording(Mutex<Vec<ExecutionOutputFrameV1>>);

impl Recording {
    fn frames(&self) -> Vec<ExecutionOutputFrameV1> {
        self.0
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .clone()
    }
}

#[async_trait]
impl SignalFrameSender for Recording {
    async fn send_signal(&self, frame: ExecutionOutputFrameV1) -> Result<(), SignalSendError> {
        self.0
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .push(frame);
        Ok(())
    }
}

/// A sender that fails every frame.
struct Failing;

#[async_trait]
impl SignalFrameSender for Failing {
    async fn send_signal(&self, _frame: ExecutionOutputFrameV1) -> Result<(), SignalSendError> {
        Err(SignalSendError::Unavailable)
    }
}

/// Poll `future` once with a waker that does nothing: `true` when it
/// finished without ever waiting.
fn completes_in_one_poll(future: impl Future<Output = ()>) -> bool {
    let mut future = pin!(future);
    let mut context = Context::from_waker(Waker::noop());
    future.as_mut().poll(&mut context).is_ready()
}

fn emit_many(sink: &Arc<dyn SecuritySignalSink>, count: usize) -> impl Future<Output = ()> {
    let sink = Arc::clone(sink);
    async move {
        for _ in 0..count {
            sink.emit(draft());
        }
    }
}

#[tokio::test(start_paused = true)]
async fn a_send_that_never_returns_costs_a_run_nothing() {
    const DRAFTS: usize = 10_000;
    let config = SignalPublisherConfig {
        queue_capacity: 64,
        drain_deadline: Duration::from_secs(2),
    };
    let publisher = SignalPublisher::start(binding(), Arc::new(NeverReturns), config);
    let noop: Arc<dyn SecuritySignalSink> = Arc::new(NoopSink);

    // The same run with each sink: both finish in a single poll, so the
    // publisher adds no wait at all to the run (no clock is read).
    assert!(completes_in_one_poll(emit_many(&noop, DRAFTS)));
    assert!(completes_in_one_poll(emit_many(&publisher.sink(), DRAFTS)));

    // The task never ran during the run (current-thread runtime, no await):
    // the queue holds its capacity and every other draft was counted.
    let expected_dropped = u64::try_from(DRAFTS - config.queue_capacity).expect("count");
    assert_eq!(
        publisher.dropped(SignalType::EgressHostRefused),
        expected_dropped
    );
    assert_eq!(publisher.finish().await, SignalDrain::GaveUp);
}

#[tokio::test]
async fn a_full_queue_drops_and_counts_per_type_and_the_next_frame_reports_it() {
    let recording = Arc::new(Recording::default());
    let config = SignalPublisherConfig {
        queue_capacity: 2,
        drain_deadline: Duration::from_secs(5),
    };
    let publisher = SignalPublisher::start(binding(), recording.clone(), config);
    let sink = publisher.sink();
    // No await between these: the task cannot run, the queue takes two.
    sink.emit(draft());
    sink.emit(SignalDraft::new(
        SignalType::ToolDenied,
        Disposition::Rejected,
        Confidence::High,
    ));
    for _ in 0..3 {
        sink.emit(draft());
    }
    sink.emit(SignalDraft::new(
        SignalType::SandboxViolation,
        Disposition::Blocked,
        Confidence::High,
    ));
    assert_eq!(publisher.dropped(SignalType::EgressHostRefused), 3);
    assert_eq!(publisher.dropped(SignalType::SandboxViolation), 1);
    assert_eq!(publisher.dropped(SignalType::ToolDenied), 0);

    assert_eq!(publisher.finish().await, SignalDrain::Drained);
    let frames = recording.frames();
    assert_eq!(frames.len(), 2);
    let dropped_before: Vec<u64> = frames
        .iter()
        .map(|frame| match &frame.payload {
            Some(execution_output_frame_v1::Payload::SecuritySignal(signal)) => {
                signal.dropped_before
            }
            _ => panic!("not a signal frame"),
        })
        .collect();
    assert_eq!(dropped_before, [4, 0], "the next frame carries the count");
    let sequences: Vec<u64> = frames.iter().map(|frame| frame.sequence).collect();
    assert_eq!(sequences, [1, 2]);
}

/// A sender whose first send is refused and whose later sends succeed.
struct FailFirst(Mutex<Vec<ExecutionOutputFrameV1>>);

#[async_trait]
impl SignalFrameSender for FailFirst {
    async fn send_signal(&self, frame: ExecutionOutputFrameV1) -> Result<(), SignalSendError> {
        let mut frames = self
            .0
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        frames.push(frame);
        if frames.len() == 1 {
            Err(SignalSendError::Refused)
        } else {
            Ok(())
        }
    }
}

#[tokio::test]
async fn a_failed_send_is_dropped_counted_and_reported_by_the_next_frame() {
    let failing = SignalPublisher::start(
        binding(),
        Arc::new(Failing),
        SignalPublisherConfig::default(),
    );
    let counters = Arc::clone(&failing.counters);
    failing.sink().emit(draft());
    assert_eq!(failing.finish().await, SignalDrain::Drained);
    assert_eq!(
        counters.dropped[SignalType::EgressHostRefused.index()].load(Ordering::Relaxed),
        1
    );

    let sender = Arc::new(FailFirst(Mutex::new(Vec::new())));
    let publisher =
        SignalPublisher::start(binding(), sender.clone(), SignalPublisherConfig::default());
    publisher.sink().emit(draft());
    publisher.sink().emit(draft());
    assert_eq!(publisher.finish().await, SignalDrain::Drained);
    let frames = sender
        .0
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner)
        .clone();
    assert_eq!(frames.len(), 2);
    let Some(execution_output_frame_v1::Payload::SecuritySignal(second)) = &frames[1].payload
    else {
        panic!("not a signal frame");
    };
    assert_eq!(second.dropped_before, 1);
}

#[test]
fn a_frame_carries_the_claim_and_nothing_outside_the_draft() {
    let binding = binding();
    let draft = draft().with_tool("github", "create_issue").with_count(4);
    let event_id = uuid::Uuid::new_v4();
    let frame = build_signal_frame(&binding, &draft, 9, 2, &event_id).expect("frame");
    let decoded = ExecutionOutputFrameV1::decode(frame.encode_to_vec().as_slice()).expect("decode");

    assert_eq!(decoded.output_schema_revision, OUTPUT_SCHEMA_REVISION);
    assert_eq!(decoded.identity, Some(identity()));
    assert_eq!(decoded.fence, Some(fence()));
    assert_eq!(
        decoded.stream_id,
        "0f4c3c55-6a51-4d8e-9a0e-3c2f9c8e1a77:3:signals"
    );
    assert_eq!(decoded.sequence, 9);
    assert_eq!(decoded.claim_handoff_watermark, 0);
    assert_eq!(
        decoded.event_type,
        ExecutionOutputEventTypeV1::SecuritySignal as i32
    );
    assert!(!decoded.terminal);
    assert!(decoded.settlement_proposal.is_none());
    assert_eq!(
        decoded.occurred_at_unix_millis,
        draft.occurred_at_unix_millis()
    );

    let Some(execution_output_frame_v1::Payload::SecuritySignal(payload)) = &decoded.payload else {
        panic!("not a signal frame");
    };
    // The whole payload equals one built from the draft's fields alone, so a
    // field set from anywhere else fails here.
    let expected = SecuritySignalV1 {
        event_id: event_id.hyphenated().to_string(),
        signal_type: "egress.host_refused".to_owned(),
        disposition: "blocked".to_owned(),
        confidence: "high".to_owned(),
        labels: vec!["reason:host-not-allowed".to_owned()],
        host: "api.example.com".to_owned(),
        port: 443,
        tool_name: "create_issue".to_owned(),
        toolkit_type: "github".to_owned(),
        count: 4,
        occurred_at_unix_millis: draft.occurred_at_unix_millis(),
        dropped_before: 2,
    };
    assert_eq!(payload, &expected);
    let digest = digest::digest(&digest::SHA256, &expected.encode_to_vec());
    assert_eq!(
        decoded.payload_digest,
        Some(DigestV1 {
            algorithm: DigestAlgorithmV1::Sha256 as i32,
            value: digest.as_ref().to_vec(),
        })
    );
    assert_eq!(decoded.event_id, event_id.hyphenated().to_string());
}

#[test]
fn a_binding_refuses_a_claim_main_would_refuse() {
    assert!(SignalFrameBinding::new(identity(), fence()).is_ok());
    let mut short_token = fence();
    short_token.fence_token = vec![1; 16];
    assert!(SignalFrameBinding::new(identity(), short_token).is_err());
    let mut no_generation = identity();
    no_generation.generation = 0;
    assert!(SignalFrameBinding::new(no_generation, fence()).is_err());
    assert!(build_signal_frame(&binding(), &draft(), 0, 0, &uuid::Uuid::new_v4()).is_err());
}

#[tokio::test(start_paused = true)]
async fn the_terminal_drain_sends_what_is_queued_within_its_deadline() {
    let recording = Arc::new(Recording::default());
    let publisher = SignalPublisher::start(
        binding(),
        recording.clone(),
        SignalPublisherConfig::default(),
    );
    let sink = publisher.sink();
    let counters = Arc::clone(&publisher.counters);
    for _ in 0..3 {
        sink.emit(draft());
    }
    assert_eq!(publisher.finish().await, SignalDrain::Drained);
    assert_eq!(recording.frames().len(), 3);
    // After the drain the queue is closed: a later draft is counted, never
    // queued for a task that is gone.
    sink.emit(draft());
    assert_eq!(
        counters.dropped[SignalType::EgressHostRefused.index()].load(Ordering::Relaxed),
        1
    );
}

#[tokio::test(start_paused = true)]
async fn the_terminal_drain_gives_up_after_its_deadline_and_counts_what_was_left() {
    let config = SignalPublisherConfig {
        queue_capacity: 8,
        drain_deadline: Duration::from_millis(500),
    };
    let publisher = SignalPublisher::start(binding(), Arc::new(NeverReturns), config);
    let sink = publisher.sink();
    let counters = Arc::clone(&publisher.counters);
    sink.emit(draft());
    sink.emit(draft());
    let started = tokio::time::Instant::now();
    assert_eq!(publisher.finish().await, SignalDrain::GaveUp);
    // The paused clock advanced exactly to the deadline: the drain neither
    // returned early nor waited past it.
    assert_eq!(started.elapsed(), Duration::from_millis(500));
    // Both drafts (the one in flight and the queued one) count as dropped.
    assert_eq!(
        counters.dropped[SignalType::EgressHostRefused.index()].load(Ordering::Relaxed),
        2
    );
}

#[tokio::test(start_paused = true)]
async fn a_publisher_dropped_without_finish_stops_its_task_and_counts_the_queue() {
    let config = SignalPublisherConfig {
        queue_capacity: 8,
        drain_deadline: Duration::from_millis(500),
    };
    let publisher = SignalPublisher::start(binding(), Arc::new(NeverReturns), config);
    let sink = publisher.sink();
    let counters = Arc::clone(&publisher.counters);
    sink.emit(draft());
    sink.emit(draft());
    drop(publisher);
    assert_eq!(
        counters.dropped[SignalType::EgressHostRefused.index()].load(Ordering::Relaxed),
        2
    );
}

/// A fake output listener of Main's shape (E3.1): the credit
/// acknowledgement first, then one acknowledgement per frame bound to its
/// stream and sequence, or a rejection for a frame that is not a signal on
/// the signal stream. The frames it took are kept.
#[derive(Default)]
struct FakeOutputListener {
    frames: Arc<Mutex<Vec<ExecutionOutputFrameV1>>>,
    metadata: Arc<Mutex<Vec<(String, String)>>>,
}

#[tonic::async_trait]
impl crate::protocol::elitea::runtime::v1::execution_output_service_server::ExecutionOutputService
    for FakeOutputListener
{
    type PublishStream = ReceiverStream<
        Result<crate::protocol::elitea::runtime::v1::ExecutionOutputAckV1, tonic::Status>,
    >;

    async fn publish(
        &self,
        request: tonic::Request<tonic::Streaming<ExecutionOutputFrameV1>>,
    ) -> Result<tonic::Response<Self::PublishStream>, tonic::Status> {
        use crate::protocol::elitea::runtime::v1::{ExecutionOutputAckV1, RuntimeErrorV1};
        let header = |name: &str| {
            request
                .metadata()
                .get(name)
                .and_then(|value| value.to_str().ok())
                .unwrap_or_default()
                .to_owned()
        };
        self.metadata
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .push((
                header("x-elitea-workload-session"),
                header("x-elitea-producer-id"),
            ));
        let mut inbound = request.into_inner();
        let (acks, receiver) = mpsc::channel(4);
        let frames = Arc::clone(&self.frames);
        tokio::spawn(async move {
            let _ = acks
                .send(Ok(ExecutionOutputAckV1 {
                    credit_frames: 4,
                    credit_bytes: 1 << 20,
                    ..ExecutionOutputAckV1::default()
                }))
                .await;
            while let Ok(Some(frame)) = inbound.message().await {
                let signal = frame.event_type == ExecutionOutputEventTypeV1::SecuritySignal as i32
                    && frame.stream_id.ends_with(SIGNAL_STREAM_SUFFIX)
                    && matches!(
                        frame.payload,
                        Some(execution_output_frame_v1::Payload::SecuritySignal(_))
                    );
                let ack = ExecutionOutputAckV1 {
                    stream_id: frame.stream_id.clone(),
                    identity: frame.identity.clone(),
                    fence: frame.fence.clone(),
                    committed_contiguous_sequence: if signal { frame.sequence } else { 0 },
                    rejection: (!signal).then(RuntimeErrorV1::default),
                    ..ExecutionOutputAckV1::default()
                };
                frames
                    .lock()
                    .unwrap_or_else(std::sync::PoisonError::into_inner)
                    .push(frame);
                if acks.send(Ok(ack)).await.is_err() {
                    break;
                }
            }
        });
        Ok(tonic::Response::new(ReceiverStream::new(receiver)))
    }
}

#[tokio::test]
async fn the_grpc_sender_sends_one_frame_per_stream_and_reads_its_acknowledgement() {
    use crate::protocol::elitea::runtime::v1::execution_output_service_server::ExecutionOutputServiceServer;
    let listener = FakeOutputListener::default();
    let (frames, metadata) = (Arc::clone(&listener.frames), Arc::clone(&listener.metadata));
    let socket = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("bind");
    let address = socket.local_addr().expect("address");
    let server = tokio::spawn(async move {
        let _ = tonic::transport::Server::builder()
            .add_service(ExecutionOutputServiceServer::new(listener))
            .serve_with_incoming(tokio_stream::wrappers::TcpListenerStream::new(socket))
            .await;
    });
    let channel = tonic::transport::Endpoint::from_shared(format!("http://{address}"))
        .expect("endpoint")
        .connect()
        .await
        .expect("connect");
    let sender = GrpcSignalSender::new(channel, Duration::from_secs(10));

    let frame =
        build_signal_frame(&binding(), &draft(), 1, 0, &uuid::Uuid::new_v4()).expect("frame");
    sender
        .send_signal(frame.clone())
        .await
        .expect("acknowledged");
    assert_eq!(
        frames
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .as_slice(),
        std::slice::from_ref(&frame)
    );
    assert_eq!(
        metadata
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .as_slice(),
        [("session-1".to_owned(), "producer-1".to_owned())]
    );

    // A frame the listener refuses is a refusal, never a success.
    let mut refused = frame;
    refused.stream_id = "0f4c3c55-6a51-4d8e-9a0e-3c2f9c8e1a77:3".to_owned();
    assert_eq!(
        sender.send_signal(refused).await,
        Err(SignalSendError::Refused)
    );
    server.abort();
}
