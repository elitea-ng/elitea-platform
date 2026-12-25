//! The worker's security signal frame against Main's signal frame contract
//! (ADR-0058 E3.1 #2369, worker side E3.14 #2659): a draft emitted to the
//! run's sink goes through the publisher to a fake output service that
//! checks each frame the way Main's handler does
//! (`services/elitea-main/internal/transport/runtimegrpc/output/security_signal.go`),
//! and the frame decodes to the same type and labels.

use std::sync::{Arc, Mutex};
use std::time::Duration;

use async_trait::async_trait;
use elitea_agent_runtime::security_signals::{Confidence, Disposition, SignalDraft, SignalType};
use elitea_worker_rust::execution::signal_publisher::{
    SIGNAL_STREAM_SUFFIX, SignalDrain, SignalFrameBinding, SignalFrameSender, SignalPublisher,
    SignalPublisherConfig, SignalSendError,
};
use elitea_worker_rust::protocol::elitea::runtime::v1::{
    ExecutionFenceV1, ExecutionIdentityV1, ExecutionOutputEventTypeV1, ExecutionOutputFrameV1,
    SecuritySignalV1, execution_output_frame_v1,
};
use elitea_worker_rust::protocol::output::OUTPUT_SCHEMA_REVISION;
use prost::Message;
use ring::digest;

/// Main's bounds on a signal frame's strings (`security_signal.go`).
const MAX_SIGNAL_LABELS: usize = 16;
const MAX_SIGNAL_LABEL_BYTES: usize = 128;

/// The checks of Main's `securitySignalFrame` and `validWorkerSignal`.
fn main_accepts(frame: &ExecutionOutputFrameV1) -> Result<SecuritySignalV1, &'static str> {
    if frame.output_schema_revision != OUTPUT_SCHEMA_REVISION {
        return Err("schema revision");
    }
    if frame.event_type != ExecutionOutputEventTypeV1::SecuritySignal as i32
        || frame.terminal
        || frame.settlement_proposal.is_some()
        || frame.sequence == 0
    {
        return Err("frame shape");
    }
    let identity = frame.identity.as_ref().ok_or("identity")?;
    if identity.tenant_id.is_empty()
        || identity.resource_project_id.is_empty()
        || identity.projection_project_id.is_empty()
        || identity.command_id.is_empty()
        || identity.generation == 0
        || frame.stream_id
            != format!(
                "{}:{}{SIGNAL_STREAM_SUFFIX}",
                identity.execution_id, identity.generation
            )
    {
        return Err("stream identity");
    }
    let fence = frame.fence.as_ref().ok_or("fence")?;
    if fence.claim_attempt == 0
        || fence.lease_epoch == 0
        || fence.workload_session_id.is_empty()
        || fence.producer_id.is_empty()
        || fence.fence_token.len() != 32
    {
        return Err("fence");
    }
    let Some(execution_output_frame_v1::Payload::SecuritySignal(payload)) = &frame.payload else {
        return Err("payload");
    };
    let expected = digest::digest(&digest::SHA256, &payload.encode_to_vec());
    let digest_matches = frame
        .payload_digest
        .as_ref()
        .is_some_and(|digest| digest.value == expected.as_ref());
    if !digest_matches {
        return Err("digest");
    }
    if uuid::Uuid::parse_str(&payload.event_id).is_err() || payload.event_id.len() != 36 {
        return Err("event id");
    }
    if !payload.signal_type.contains('.') || payload.disposition.is_empty() {
        return Err("type or disposition");
    }
    if payload.labels.len() > MAX_SIGNAL_LABELS
        || payload.labels.iter().any(|label| {
            label.is_empty()
                || label.len() > MAX_SIGNAL_LABEL_BYTES
                || !label
                    .bytes()
                    .all(|byte| byte.is_ascii_alphanumeric() || b"_-.:/()#+".contains(&byte))
        })
    {
        return Err("labels");
    }
    if payload.port > 65_535 || (payload.port != 0 && payload.host.is_empty()) {
        return Err("port");
    }
    if payload.occurred_at_unix_millis <= 0 && frame.occurred_at_unix_millis <= 0 {
        return Err("time");
    }
    Ok(payload.clone())
}

/// The fake output service: stores what Main would store and acknowledges
/// it; refuses what Main would refuse.
#[derive(Default)]
struct FakeOutputService {
    stored: Mutex<Vec<(ExecutionOutputFrameV1, SecuritySignalV1)>>,
}

#[async_trait]
impl SignalFrameSender for FakeOutputService {
    async fn send_signal(&self, frame: ExecutionOutputFrameV1) -> Result<(), SignalSendError> {
        // Over the wire: the bytes Main receives.
        let received = ExecutionOutputFrameV1::decode(frame.encode_to_vec().as_slice())
            .map_err(|_| SignalSendError::Refused)?;
        let payload = main_accepts(&received).map_err(|_| SignalSendError::Refused)?;
        self.stored
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .push((received, payload));
        Ok(())
    }
}

fn identity() -> ExecutionIdentityV1 {
    ExecutionIdentityV1 {
        tenant_id: "tenant-1".to_owned(),
        resource_project_id: "00000000-0000-0000-0000-000000000011".to_owned(),
        projection_project_id: "00000000-0000-0000-0000-000000000011".to_owned(),
        command_id: "command-7".to_owned(),
        execution_id: "5b1d1f0e-2a7c-4c8b-8f43-7e2b9d6a1c55".to_owned(),
        generation: 2,
    }
}

fn fence() -> ExecutionFenceV1 {
    ExecutionFenceV1 {
        workload_session_id: "workload-session".to_owned(),
        claim_attempt: 1,
        lease_epoch: 4,
        producer_id: "worker-producer".to_owned(),
        fence_token: vec![9; 32],
    }
}

#[tokio::test]
async fn a_draft_reaches_the_output_service_as_the_same_type_and_labels() {
    let service = Arc::new(FakeOutputService::default());
    let binding = SignalFrameBinding::new(identity(), fence()).expect("binding");
    let publisher = SignalPublisher::start(
        binding,
        Arc::clone(&service) as Arc<dyn SignalFrameSender>,
        SignalPublisherConfig {
            queue_capacity: 8,
            drain_deadline: Duration::from_secs(10),
        },
    );
    let sink = publisher.sink();
    sink.emit(
        SignalDraft::new(
            SignalType::EgressHostRefused,
            Disposition::Blocked,
            Confidence::High,
        )
        .with_label("reason:host-not-allowed")
        .with_destination("api.example.com", 443),
    );
    sink.emit(
        SignalDraft::new(
            SignalType::ToolDenied,
            Disposition::Rejected,
            Confidence::High,
        )
        .with_label("reason:blocked-tool")
        .with_tool("github", "delete_repository"),
    );
    assert_eq!(publisher.finish().await, SignalDrain::Drained);

    let stored = service
        .stored
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner)
        .clone();
    assert_eq!(stored.len(), 2, "Main stores both signals");
    let (first_frame, first) = &stored[0];
    assert_eq!(first_frame.identity, Some(identity()));
    assert_eq!(first_frame.fence, Some(fence()));
    assert_eq!(first.signal_type, "egress.host_refused");
    assert_eq!(first.disposition, "blocked");
    assert_eq!(first.labels, ["reason:host-not-allowed"]);
    assert_eq!((first.host.as_str(), first.port), ("api.example.com", 443));
    assert_eq!(first.dropped_before, 0);

    let (second_frame, second) = &stored[1];
    assert_eq!(second.signal_type, "tool.denied");
    assert_eq!(second.disposition, "rejected");
    assert_eq!(second.labels, ["reason:blocked-tool"]);
    assert_eq!(
        (second.toolkit_type.as_str(), second.tool_name.as_str()),
        ("github", "delete_repository")
    );
    assert_ne!(first.event_id, second.event_id);
    assert_eq!(
        (first_frame.sequence, second_frame.sequence),
        (1, 2),
        "the signal stream has its own sequence"
    );
}
