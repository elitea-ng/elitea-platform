//! The worker's security signal publisher on the output plane (ADR-0058
//! section 4, "The worker path"; story E3.14, #2659).
//!
//! One [`SignalPublisher`] per execution claim. Its sink
//! ([`SignalPublisher::sink`]) is what the run's tool policy and egress
//! ledger hold (`elitea_agent_runtime::security_signals`):
//!
//! - [`SecuritySignalSink::emit`] is a `try_send` into a bounded queue and
//!   returns. It never waits, never fails and never panics, so a signal can
//!   never slow or fail a run.
//! - One task per publisher takes the drafts in order, builds each into a
//!   `SecuritySignalV1` frame bound to the claim's identity and fence, on the
//!   execution's own signal stream `{execution_id}:{generation}:signals`
//!   with its own sequence (`build_signal_frame`), and sends it to Main
//!   on the output listener (gRPC over mutual TLS, [`GrpcSignalSender`]).
//! - A draft the queue cannot take, or whose send fails or is refused, is
//!   dropped and counted per type. The next frame that goes out carries the
//!   count in `dropped_before`, and Main raises `platform.signal_dropped`
//!   with it: the loss is never silent.
//! - At the run's end [`SignalPublisher::finish`] drains the queue within a
//!   short deadline (a late refusal during cleanup still goes out) and gives
//!   up after it, counting what was left as dropped and logging the counts.
//!
//! Signals are not run state: they are never spooled or replayed, and a
//! worker crash loses the queue.

use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, OnceLock};
use std::time::Duration;

use async_trait::async_trait;
use elitea_agent_runtime::security_signals::{SecuritySignalSink, SignalDraft, SignalType};
use elitea_trace_grpc::TraceClient;
use prost::Message as _;
use ring::digest;
use tokio::sync::{Notify, mpsc};
use tokio::task::JoinHandle;
use tokio_stream::wrappers::ReceiverStream;
use tonic::metadata::MetadataValue;
use tonic::transport::Channel;

use crate::protocol::ProtocolError;
use crate::protocol::elitea::runtime::v1::{
    DigestAlgorithmV1, DigestV1, ExecutionFenceV1, ExecutionIdentityV1, ExecutionOutputEventTypeV1,
    ExecutionOutputFrameV1, SecuritySignalV1, execution_output_frame_v1,
    execution_output_service_client::ExecutionOutputServiceClient,
};
use crate::protocol::output::{MAX_OUTPUT_FRAME_BYTES, OUTPUT_SCHEMA_REVISION};

/// The suffix of an execution's signal stream id (Main's
/// `SecuritySignalStreamID`).
pub const SIGNAL_STREAM_SUFFIX: &str = ":signals";

/// The default queue: drafts waiting for the publisher task.
pub const DEFAULT_QUEUE_CAPACITY: usize = 256;

/// The default time the terminal drain may take.
pub const DEFAULT_DRAIN_DEADLINE: Duration = Duration::from_secs(2);

const MAX_ACK_BYTES: usize = 80 * 1024;
const MAX_FENCE_STRING_BYTES: usize = 256;
const TYPE_COUNT: usize = SignalType::ALL.len();

/// The publisher's bounds.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct SignalPublisherConfig {
    /// Drafts the queue holds; one more is dropped and counted.
    pub queue_capacity: usize,
    /// How long [`SignalPublisher::finish`] waits for the queue to drain.
    pub drain_deadline: Duration,
}

impl Default for SignalPublisherConfig {
    fn default() -> Self {
        Self {
            queue_capacity: DEFAULT_QUEUE_CAPACITY,
            drain_deadline: DEFAULT_DRAIN_DEADLINE,
        }
    }
}

/// The claim a publisher's frames name: the execution identity and the
/// fence of the lease under which the worker saw the events.
#[derive(Clone, Debug)]
pub struct SignalFrameBinding {
    identity: ExecutionIdentityV1,
    fence: ExecutionFenceV1,
}

impl SignalFrameBinding {
    /// The binding of one accepted claim.
    ///
    /// # Errors
    ///
    /// [`ProtocolError::InvalidInput`] when the identity or the fence is not
    /// one Main accepts on a signal frame.
    pub fn new(
        identity: ExecutionIdentityV1,
        fence: ExecutionFenceV1,
    ) -> Result<Self, ProtocolError> {
        if identity.tenant_id.is_empty()
            || identity.resource_project_id.is_empty()
            || identity.projection_project_id.is_empty()
            || identity.command_id.is_empty()
            || identity.execution_id.is_empty()
            || identity.generation == 0
            || fence.workload_session_id.is_empty()
            || fence.producer_id.is_empty()
            || fence.workload_session_id.len() > MAX_FENCE_STRING_BYTES
            || fence.producer_id.len() > MAX_FENCE_STRING_BYTES
            || fence.claim_attempt == 0
            || fence.lease_epoch == 0
            || fence.fence_token.len() != 32
        {
            return Err(ProtocolError::InvalidInput(
                "the security signal claim binding is malformed",
            ));
        }
        Ok(Self { identity, fence })
    }

    /// The execution's signal stream id.
    #[must_use]
    pub fn stream_id(&self) -> String {
        format!(
            "{}:{}{SIGNAL_STREAM_SUFFIX}",
            self.identity.execution_id, self.identity.generation
        )
    }
}

/// Build one `SecuritySignalV1` frame from `draft`: the claim's identity and
/// fence, the execution's signal stream, `sequence`, and nothing outside the
/// draft but `event_id` and `dropped_before`.
///
/// # Errors
///
/// [`ProtocolError::InvalidInput`] for a zero sequence or an event id that is
/// not a UUID, and [`ProtocolError::ResourceExhausted`] for a frame over the
/// output frame limit.
pub fn build_signal_frame(
    binding: &SignalFrameBinding,
    draft: &SignalDraft,
    sequence: u64,
    dropped_before: u64,
    event_id: &uuid::Uuid,
) -> Result<ExecutionOutputFrameV1, ProtocolError> {
    if sequence == 0 {
        return Err(ProtocolError::InvalidInput(
            "the security signal sequence is zero",
        ));
    }
    let event_id = event_id.hyphenated().to_string();
    let occurred_at_unix_millis = draft.occurred_at_unix_millis();
    let payload = SecuritySignalV1 {
        event_id: event_id.clone(),
        signal_type: draft.signal_type().as_str().to_owned(),
        disposition: draft.disposition().as_str().to_owned(),
        confidence: draft.confidence().as_str().to_owned(),
        labels: draft
            .labels()
            .iter()
            .map(|label| (*label).to_owned())
            .collect(),
        host: draft.host().unwrap_or_default().to_owned(),
        port: draft.port().map_or(0, u32::from),
        tool_name: draft.tool_name().unwrap_or_default().to_owned(),
        toolkit_type: draft.toolkit_type().unwrap_or_default().to_owned(),
        count: draft.count(),
        occurred_at_unix_millis,
        dropped_before,
    };
    let payload_digest = digest::digest(&digest::SHA256, &payload.encode_to_vec());
    let frame = ExecutionOutputFrameV1 {
        output_schema_revision: OUTPUT_SCHEMA_REVISION.to_owned(),
        stream_id: binding.stream_id(),
        identity: Some(binding.identity.clone()),
        fence: Some(binding.fence.clone()),
        logical_output_id: format!("security-signal:{event_id}"),
        event_id,
        sequence,
        claim_handoff_watermark: 0,
        event_type: ExecutionOutputEventTypeV1::SecuritySignal as i32,
        occurred_at_unix_millis,
        payload_digest: Some(DigestV1 {
            algorithm: DigestAlgorithmV1::Sha256 as i32,
            value: payload_digest.as_ref().to_vec(),
        }),
        terminal: false,
        settlement_proposal: None,
        payload: Some(execution_output_frame_v1::Payload::SecuritySignal(payload)),
    };
    if frame.encoded_len() > MAX_OUTPUT_FRAME_BYTES {
        return Err(ProtocolError::ResourceExhausted(
            "the security signal frame exceeds the output frame limit",
        ));
    }
    Ok(frame)
}

/// Why a signal frame did not reach Main's ledger. Data-free.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum SignalSendError {
    /// The output listener could not be reached or the stream broke.
    Unavailable,
    /// Main acknowledged the frame with a rejection.
    Refused,
    /// No acknowledgement within the send deadline.
    TimedOut,
}

/// Sends one signal frame and waits for Main's acknowledgement.
#[async_trait]
pub trait SignalFrameSender: Send + Sync + 'static {
    /// Send `frame` and wait for the acknowledgement bound to it.
    ///
    /// # Errors
    ///
    /// [`SignalSendError`] when the frame was not acknowledged as stored.
    async fn send_signal(&self, frame: ExecutionOutputFrameV1) -> Result<(), SignalSendError>;
}

/// The production sender: one short output stream per frame on the worker's
/// output channel (the dedicated output listener, gRPC over mutual TLS).
/// Main sends a credit acknowledgement first, then the frame's own.
#[derive(Clone)]
pub struct GrpcSignalSender {
    channel: Channel,
    timeout: Duration,
}

impl GrpcSignalSender {
    /// A sender on `channel` whose every frame is bounded by `timeout`.
    #[must_use]
    pub const fn new(channel: Channel, timeout: Duration) -> Self {
        Self { channel, timeout }
    }

    async fn send_once(&self, frame: ExecutionOutputFrameV1) -> Result<(), SignalSendError> {
        let fence = frame.fence.clone().unwrap_or_default();
        let workload = MetadataValue::try_from(fence.workload_session_id.as_str())
            .map_err(|_| SignalSendError::Refused)?;
        let producer = MetadataValue::try_from(fence.producer_id.as_str())
            .map_err(|_| SignalSendError::Refused)?;
        let (outbound, receiver) = mpsc::channel(1);
        let mut request = tonic::Request::new(ReceiverStream::new(receiver));
        request.set_timeout(self.timeout);
        request
            .metadata_mut()
            .insert("x-elitea-workload-session", workload);
        request
            .metadata_mut()
            .insert("x-elitea-producer-id", producer);
        let mut client = ExecutionOutputServiceClient::new(TraceClient::new(self.channel.clone()))
            .max_encoding_message_size(MAX_OUTPUT_FRAME_BYTES)
            .max_decoding_message_size(MAX_ACK_BYTES);
        let mut inbound = client
            .publish(request)
            .await
            .map_err(|_| SignalSendError::Unavailable)?
            .into_inner();
        // The credit acknowledgement Main sends before any frame.
        inbound
            .message()
            .await
            .map_err(|_| SignalSendError::Unavailable)?
            .ok_or(SignalSendError::Unavailable)?;
        let (stream_id, sequence) = (frame.stream_id.clone(), frame.sequence);
        outbound
            .send(frame)
            .await
            .map_err(|_| SignalSendError::Unavailable)?;
        let ack = inbound
            .message()
            .await
            .map_err(|_| SignalSendError::Unavailable)?
            .ok_or(SignalSendError::Unavailable)?;
        drop(outbound);
        if ack.rejection.is_some() {
            return Err(SignalSendError::Refused);
        }
        if ack.stream_id != stream_id || ack.committed_contiguous_sequence != sequence {
            return Err(SignalSendError::Unavailable);
        }
        Ok(())
    }
}

#[async_trait]
impl SignalFrameSender for GrpcSignalSender {
    async fn send_signal(&self, frame: ExecutionOutputFrameV1) -> Result<(), SignalSendError> {
        tokio::time::timeout(self.timeout, self.send_once(frame))
            .await
            .unwrap_or(Err(SignalSendError::TimedOut))
    }
}

/// The process's signal sender, set once by the production composition. A
/// process without one (tests, a build that has no output channel) runs
/// every execution with the no-op sink.
static SENDER: OnceLock<Arc<dyn SignalFrameSender>> = OnceLock::new();

/// Install the process's signal sender. The first install wins; a later
/// install is refused and logged, so a second wiring is never silent.
pub fn install_sender(sender: Arc<dyn SignalFrameSender>) {
    if SENDER.set(sender).is_err() {
        tracing::warn!(
            event = "security_signal_sender_already_installed",
            "a security signal sender was already installed; the later one is ignored"
        );
    }
}

/// The process's signal sender, if one was installed.
#[must_use]
pub fn installed_sender() -> Option<Arc<dyn SignalFrameSender>> {
    SENDER.get().cloned()
}

/// Per-type counters shared by the sink and the task.
#[derive(Default)]
struct Counters {
    /// Drafts dropped since the last frame that went out.
    pending_dropped: AtomicU64,
    /// Every draft dropped by this publisher, per type.
    dropped: [AtomicU64; TYPE_COUNT],
    /// Drafts taken by the queue and not yet settled (sent or dropped), per
    /// type; what a terminal drain that gives up counts as dropped.
    queued: [AtomicU64; TYPE_COUNT],
}

impl Counters {
    fn drop_one(&self, kind: SignalType) {
        self.dropped[kind.index()].fetch_add(1, Ordering::Relaxed);
        self.pending_dropped.fetch_add(1, Ordering::Relaxed);
    }

    fn take_pending(&self) -> u64 {
        self.pending_dropped.swap(0, Ordering::Relaxed)
    }

    fn restore_pending(&self, count: u64) {
        self.pending_dropped.fetch_add(count, Ordering::Relaxed);
    }

    fn settle(&self, kind: SignalType) {
        let _previous =
            self.queued[kind.index()].try_update(Ordering::Relaxed, Ordering::Relaxed, |queued| {
                queued.checked_sub(1)
            });
    }

    /// Move every unsettled draft into the dropped counters.
    fn abandon_queued(&self) {
        for kind in SignalType::ALL {
            let left = self.queued[kind.index()].swap(0, Ordering::Relaxed);
            self.dropped[kind.index()].fetch_add(left, Ordering::Relaxed);
            self.pending_dropped.fetch_add(left, Ordering::Relaxed);
        }
    }
}

/// The sink the run holds: a bounded queue in front of the publisher task.
struct QueueSink {
    queue: mpsc::Sender<SignalDraft>,
    counters: Arc<Counters>,
}

impl SecuritySignalSink for QueueSink {
    fn emit(&self, draft: SignalDraft) {
        let kind = draft.signal_type();
        // Counted before the send so the task, which may settle it at once,
        // never sees a settle without its queue count.
        self.counters.queued[kind.index()].fetch_add(1, Ordering::Relaxed);
        if self.queue.try_send(draft).is_err() {
            self.counters.settle(kind);
            self.counters.drop_one(kind);
        }
    }
}

/// How the terminal drain ended.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum SignalDrain {
    /// Every queued draft was sent or counted.
    Drained,
    /// The deadline passed first; what was left is counted as dropped.
    GaveUp,
}

/// One execution claim's publisher. See the module docs.
pub struct SignalPublisher {
    sink: Arc<QueueSink>,
    counters: Arc<Counters>,
    drain: Arc<Notify>,
    task: JoinHandle<()>,
    drain_deadline: Duration,
}

impl SignalPublisher {
    /// Start the publisher task for one claim. Must run inside a Tokio
    /// runtime.
    #[must_use]
    pub fn start(
        binding: SignalFrameBinding,
        sender: Arc<dyn SignalFrameSender>,
        config: SignalPublisherConfig,
    ) -> Self {
        let (queue, receiver) = mpsc::channel(config.queue_capacity.max(1));
        let counters = Arc::new(Counters::default());
        let drain = Arc::new(Notify::new());
        let task = tokio::spawn(publish_loop(
            receiver,
            binding,
            sender,
            Arc::clone(&counters),
            Arc::clone(&drain),
        ));
        Self {
            sink: Arc::new(QueueSink {
                queue,
                counters: Arc::clone(&counters),
            }),
            counters,
            drain,
            task,
            drain_deadline: config.drain_deadline,
        }
    }

    /// The sink to lend to the run's tool policy and egress ledger.
    #[must_use]
    pub fn sink(&self) -> Arc<dyn SecuritySignalSink> {
        Arc::clone(&self.sink) as Arc<dyn SecuritySignalSink>
    }

    /// Drafts of `kind` this publisher dropped so far.
    #[must_use]
    pub fn dropped(&self, kind: SignalType) -> u64 {
        self.counters.dropped[kind.index()].load(Ordering::Relaxed)
    }

    /// Drain the queue at the run's end: send what is queued (and what is
    /// emitted while it drains) within the drain deadline, then stop. After
    /// the deadline the task is stopped and what was left is counted as
    /// dropped. Drops nobody could report in a later frame are logged, by
    /// type and count only.
    pub async fn finish(mut self) -> SignalDrain {
        self.drain.notify_one();
        let outcome = if tokio::time::timeout(self.drain_deadline, &mut self.task)
            .await
            .is_ok()
        {
            SignalDrain::Drained
        } else {
            self.task.abort();
            // Wait for the abort to land so the task can no longer settle a
            // draft after the queue is counted as dropped.
            let _cancelled = (&mut self.task).await;
            self.counters.abandon_queued();
            SignalDrain::GaveUp
        };
        let unreported = self.counters.take_pending();
        if unreported > 0 {
            tracing::warn!(
                event = "security_signals_unreported",
                unreported,
                "security signals were dropped after the last frame and could not be reported"
            );
            for kind in SignalType::ALL {
                let dropped = self.dropped(kind);
                if dropped > 0 {
                    tracing::warn!(
                        event = "security_signals_dropped",
                        signal_type = kind.as_str(),
                        dropped,
                        "security signals this run dropped, cumulative for the type"
                    );
                }
            }
        }
        outcome
    }
}

impl Drop for SignalPublisher {
    /// A publisher dropped without `finish` stops its
    /// task and counts what was still queued as dropped, so no task outlives
    /// the run.
    fn drop(&mut self) {
        if !self.task.is_finished() {
            self.task.abort();
            self.counters.abandon_queued();
        }
    }
}

async fn publish_loop(
    mut receiver: mpsc::Receiver<SignalDraft>,
    binding: SignalFrameBinding,
    sender: Arc<dyn SignalFrameSender>,
    counters: Arc<Counters>,
    drain: Arc<Notify>,
) {
    let mut sequence: u64 = 0;
    let mut draining = false;
    loop {
        let next = if draining {
            receiver.try_recv().ok()
        } else {
            tokio::select! {
                biased;
                draft = receiver.recv() => draft,
                () = drain.notified() => {
                    draining = true;
                    continue;
                }
            }
        };
        let Some(draft) = next else {
            break;
        };
        sequence = sequence.saturating_add(1);
        let kind = draft.signal_type();
        let dropped_before = counters.take_pending();
        let sent = match build_signal_frame(
            &binding,
            &draft,
            sequence,
            dropped_before,
            &uuid::Uuid::new_v4(),
        ) {
            Ok(frame) => sender.send_signal(frame).await.is_ok(),
            Err(_) => false,
        };
        if !sent {
            counters.restore_pending(dropped_before);
            counters.drop_one(kind);
        }
        counters.settle(kind);
    }
}

#[cfg(test)]
#[path = "signal_publisher_tests.rs"]
mod tests;
