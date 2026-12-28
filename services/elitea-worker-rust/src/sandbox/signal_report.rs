//! The supervisor's security signal reports (ADR-0058 E3.8, #2380).
//!
//! A peer whose certificate gives no single supported workload identity is
//! refused by [`super::peer_identity::authenticated_peer`]. The supervisor
//! holds no run, no lease and no output stream, so the refusal goes to Main
//! as one `sandbox.violation` (`reason:peer_identity`) through
//! `elitea.security.v1.SecuritySignalService/Report` on Main's platform
//! listener, over mutual TLS with the supervisor's own client certificate.
//! Main admits the supervisor only when its identity is on
//! `ELITEA_SECURITY_SIGNAL_CLIENTS`.
//!
//! - A report never delays or changes a refusal: [`Reporter::peer_refused`]
//!   puts the signal on a bounded queue and returns; one task sends batches
//!   with a deadline per call and a bounded number of attempts. A signal the
//!   queue cannot take, or that Main does not take, is dropped and logged
//!   (`sandbox_signal_report_dropped`, with the process's running total);
//!   no metric series counts it.
//! - A signal holds a reason label only: no address, no certificate bytes,
//!   no request metadata. The client key is not sent: Main keeps it on
//!   `access.*` types only.
//! - A peer that fails the TLS handshake never reaches a handler, so it is
//!   never reported.
//! - With none of the `ELITEA_SANDBOX_SIGNAL_REPORT_*` variables set the
//!   supervisor reports nothing; with some but not all set it logs the fault
//!   once and reports nothing. Either way it serves on: a signal is never a
//!   reason to stop sandboxes.
use std::{
    path::Path,
    sync::{
        Arc, OnceLock,
        atomic::{AtomicU64, Ordering},
    },
    time::Duration,
};

use async_trait::async_trait;
use tokio::sync::mpsc;
use tonic::transport::{Certificate, Channel, ClientTlsConfig, Endpoint, Identity};

use crate::protocol::elitea::security::v1::{
    ReportRequestV1, ReportedSignalV1, security_signal_service_client::SecuritySignalServiceClient,
};

/// The host:port of Main's platform listener.
pub const TARGET_ENV: &str = "ELITEA_SANDBOX_SIGNAL_REPORT_TARGET";
/// The SAN of Main's platform server certificate.
pub const SERVER_NAME_ENV: &str = "ELITEA_SANDBOX_SIGNAL_REPORT_SERVER_NAME";
/// The CA that signed Main's platform server certificate.
pub const CA_FILE_ENV: &str = "ELITEA_SANDBOX_SIGNAL_REPORT_CA_FILE";
/// The supervisor's client certificate.
pub const CERT_FILE_ENV: &str = "ELITEA_SANDBOX_SIGNAL_REPORT_CERT_FILE";
/// The supervisor's client key (owner-only permissions).
pub const KEY_FILE_ENV: &str = "ELITEA_SANDBOX_SIGNAL_REPORT_KEY_FILE";

/// The signal type and its one disposition (Main's reportable table).
const SIGNAL_TYPE: &str = "sandbox.violation";
const DISPOSITION: &str = "blocked";
/// The label of a peer identity refusal.
pub const PEER_IDENTITY_LABEL: &str = "reason:peer_identity";

/// Signals waiting to be sent; more are dropped and logged.
const QUEUE: usize = 256;
/// The service's bound on one request.
const MAX_BATCH: usize = 100;
/// One call's deadline.
const CALL_TIMEOUT: Duration = Duration::from_secs(5);
/// Attempts per batch for an answer Main says to retry.
const ATTEMPTS: u32 = 3;

/// Where a batch goes: Main's service in production, a fake in tests.
#[async_trait]
pub trait ReportClient: Send + Sync + 'static {
    /// Send one request.
    ///
    /// # Errors
    /// Main's status, or `DeadlineExceeded` for a call past its deadline.
    async fn report(&self, request: ReportRequestV1) -> Result<(), tonic::Status>;
}

struct GrpcReportClient(SecuritySignalServiceClient<Channel>);

#[async_trait]
impl ReportClient for GrpcReportClient {
    async fn report(&self, request: ReportRequestV1) -> Result<(), tonic::Status> {
        let mut client = self.0.clone();
        let mut request = tonic::Request::new(request);
        request.set_timeout(CALL_TIMEOUT);
        client.report(request).await.map(|_| ())
    }
}

/// The supervisor's reporter: a bounded queue and the task that drains it.
pub struct Reporter {
    queue: mpsc::Sender<ReportedSignalV1>,
    dropped: Arc<AtomicU64>,
}

impl Reporter {
    /// A reporter sending through `client`; spawns its sender task on the
    /// current Tokio runtime.
    #[must_use]
    pub fn start(client: Arc<dyn ReportClient>) -> Self {
        let (queue, receiver) = mpsc::channel(QUEUE);
        let dropped = Arc::new(AtomicU64::new(0));
        drop(tokio::spawn(send_loop(
            client,
            receiver,
            Arc::clone(&dropped),
        )));
        Self { queue, dropped }
    }

    /// Queue one `sandbox.violation` for a refused peer. Never waits.
    pub fn peer_refused(&self) {
        let signal = ReportedSignalV1 {
            event_id: uuid::Uuid::new_v4().to_string(),
            r#type: SIGNAL_TYPE.to_owned(),
            disposition: DISPOSITION.to_owned(),
            occurred_at_unix_ms: now_unix_millis(),
            labels: vec![PEER_IDENTITY_LABEL.to_owned()],
            count: 1,
            ..ReportedSignalV1::default()
        };
        if self.queue.try_send(signal).is_err() {
            drop_signals(&self.dropped, 1, "queue_full");
        }
    }

    /// Signals dropped so far.
    #[must_use]
    pub fn dropped(&self) -> u64 {
        self.dropped.load(Ordering::Relaxed)
    }
}

async fn send_loop(
    client: Arc<dyn ReportClient>,
    mut receiver: mpsc::Receiver<ReportedSignalV1>,
    dropped: Arc<AtomicU64>,
) {
    let mut batch = Vec::with_capacity(MAX_BATCH);
    while receiver.recv_many(&mut batch, MAX_BATCH).await > 0 {
        let signals = std::mem::take(&mut batch);
        let count = signals.len() as u64;
        let request = ReportRequestV1 { signals };
        let mut attempt = 0;
        loop {
            attempt += 1;
            let answer = tokio::time::timeout(CALL_TIMEOUT, client.report(request.clone()))
                .await
                .unwrap_or_else(|_| Err(tonic::Status::deadline_exceeded("report timed out")));
            match answer {
                Ok(()) => break,
                Err(status)
                    if attempt < ATTEMPTS
                        && matches!(
                            status.code(),
                            tonic::Code::Unavailable
                                | tonic::Code::DeadlineExceeded
                                | tonic::Code::ResourceExhausted
                        ) =>
                {
                    tokio::time::sleep(Duration::from_millis(250 << attempt)).await;
                }
                Err(status) => {
                    let reason = match status.code() {
                        tonic::Code::InvalidArgument => "invalid",
                        tonic::Code::Unauthenticated
                        | tonic::Code::PermissionDenied
                        | tonic::Code::Unimplemented => "refused",
                        _ => "unavailable",
                    };
                    drop_signals(&dropped, count, reason);
                    break;
                }
            }
        }
    }
}

fn drop_signals(dropped: &AtomicU64, count: u64, reason: &'static str) {
    let total = dropped.fetch_add(count, Ordering::Relaxed) + count;
    tracing::warn!(
        event = "sandbox_signal_report_dropped",
        reason,
        count,
        total,
        "a sandbox security signal was not delivered to Main"
    );
}

fn now_unix_millis() -> i64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map_or(0, |elapsed| {
            i64::try_from(elapsed.as_millis()).unwrap_or(i64::MAX)
        })
}

static GLOBAL: OnceLock<Reporter> = OnceLock::new();

/// The process's reporter, when [`start_from_env`] installed one.
pub fn global() -> Option<&'static Reporter> {
    GLOBAL.get()
}

/// Why the reporter could not be configured. No variant holds a path's
/// content or a key.
#[derive(Debug, thiserror::Error)]
pub enum ConfigError {
    #[error("set all of the ELITEA_SANDBOX_SIGNAL_REPORT_* variables or none")]
    Partial,
    #[error("the signal report {0} could not be read")]
    Material(&'static str),
    #[error("the signal report target or TLS settings are invalid")]
    Transport,
}

/// Install the process's reporter from the `ELITEA_SANDBOX_SIGNAL_REPORT_*`
/// variables. Nothing set: no reporter. A fault is logged once and the
/// supervisor serves on without one.
pub fn start_from_env() {
    let get = |name| std::env::var(name).ok().filter(|value| !value.is_empty());
    let values = [
        get(TARGET_ENV),
        get(SERVER_NAME_ENV),
        get(CA_FILE_ENV),
        get(CERT_FILE_ENV),
        get(KEY_FILE_ENV),
    ];
    match configure(&values) {
        Ok(None) => {}
        Ok(Some(client)) => {
            if GLOBAL.set(Reporter::start(client)).is_ok() {
                tracing::info!(
                    event = "sandbox_signal_report_started",
                    "Reporting sandbox security signals to Main"
                );
            }
        }
        Err(error) => {
            elitea_faults::fault!(
                tracing::Level::ERROR,
                code = elitea_faults::codes::SANDBOX_SIGNAL_REPORT_UNCONFIGURED,
                event = "sandbox_signal_report_unconfigured",
                reason = %error
            );
        }
    }
}

fn configure(values: &[Option<String>; 5]) -> Result<Option<Arc<dyn ReportClient>>, ConfigError> {
    let [target, server_name, ca, cert, key] = values;
    let (Some(target), Some(server_name), Some(ca), Some(cert), Some(key)) =
        (target, server_name, ca, cert, key)
    else {
        return if values.iter().all(Option::is_none) {
            Ok(None)
        } else {
            Err(ConfigError::Partial)
        };
    };
    let read = |path: &str, limit, private, label: &'static str| {
        crate::config::read_regular_file(Path::new(path), limit, private, label)
            .map_err(|_| ConfigError::Material(label))
    };
    let ca = read(ca, 1024 * 1024, false, "CA")?;
    let cert = read(cert, 256 * 1024, false, "client certificate")?;
    let key = zeroize::Zeroizing::new(read(key, 128 * 1024, true, "client key")?);
    let endpoint = Endpoint::from_shared(format!("https://{target}"))
        .map_err(|_| ConfigError::Transport)?
        .tls_config(
            ClientTlsConfig::new()
                .domain_name(server_name.clone())
                .ca_certificate(Certificate::from_pem(ca))
                .identity(Identity::from_pem(cert, key.as_slice())),
        )
        .map_err(|_| ConfigError::Transport)?
        .connect_timeout(CALL_TIMEOUT)
        .tcp_nodelay(true);
    let endpoint = crate::transport::keepalive::with_keepalive(endpoint);
    Ok(Some(Arc::new(GrpcReportClient(
        SecuritySignalServiceClient::new(endpoint.connect_lazy()),
    ))))
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::Mutex;

    /// Records every request; answers with `answer`.
    struct FakeClient {
        requests: Mutex<Vec<ReportRequestV1>>,
        answer: tonic::Code,
    }

    impl FakeClient {
        fn answering(answer: tonic::Code) -> Arc<Self> {
            Arc::new(Self {
                requests: Mutex::new(Vec::new()),
                answer,
            })
        }
    }

    #[async_trait]
    impl ReportClient for FakeClient {
        async fn report(&self, request: ReportRequestV1) -> Result<(), tonic::Status> {
            self.requests.lock().unwrap().push(request);
            if self.answer == tonic::Code::Ok {
                Ok(())
            } else {
                Err(tonic::Status::new(self.answer, "fake"))
            }
        }
    }

    #[test]
    fn nothing_set_is_no_reporter_and_a_partial_set_is_a_fault() {
        assert!(matches!(configure(&Default::default()), Ok(None)));
        let mut partial: [Option<String>; 5] = Default::default();
        partial[0] = Some("elitea-main:9446".into());
        assert!(matches!(configure(&partial), Err(ConfigError::Partial)));
        let missing = [
            Some("elitea-main:9446".into()),
            Some("elitea-main".into()),
            Some("/nonexistent/ca.crt".into()),
            Some("/nonexistent/client.crt".into()),
            Some("/nonexistent/client.key".into()),
        ];
        assert!(matches!(
            configure(&missing),
            Err(ConfigError::Material("CA"))
        ));
    }

    #[tokio::test]
    async fn a_refusal_is_one_content_free_violation() {
        let fake = FakeClient::answering(tonic::Code::Ok);
        let reporter = Reporter::start(fake.clone());
        reporter.peer_refused();
        tokio::time::timeout(Duration::from_secs(5), async {
            while fake.requests.lock().unwrap().is_empty() {
                tokio::task::yield_now().await;
            }
        })
        .await
        .unwrap();
        let requests = fake.requests.lock().unwrap();
        let signal = &requests[0].signals[0];
        assert_eq!(signal.r#type, "sandbox.violation");
        assert_eq!(signal.disposition, "blocked");
        assert_eq!(signal.labels, [PEER_IDENTITY_LABEL]);
        assert_eq!(signal.client_key, "");
        assert_eq!(signal.project_id, "");
        assert_eq!(signal.actor_user_id, "");
        assert!(uuid::Uuid::parse_str(&signal.event_id).is_ok());
        assert_eq!(reporter.dropped(), 0);
    }

    #[tokio::test]
    async fn a_refused_report_is_dropped_and_counted_once() {
        let fake = FakeClient::answering(tonic::Code::PermissionDenied);
        let reporter = Reporter::start(fake.clone());
        reporter.peer_refused();
        tokio::time::timeout(Duration::from_secs(5), async {
            while reporter.dropped() == 0 {
                tokio::task::yield_now().await;
            }
        })
        .await
        .unwrap();
        assert_eq!(fake.requests.lock().unwrap().len(), 1, "no retry");
        assert_eq!(reporter.dropped(), 1);
    }
}
