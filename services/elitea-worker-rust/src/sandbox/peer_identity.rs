//! Identity extraction for a supervisor listener configured with mandatory mTLS.
//!
//! TLS verifies the certificate chain. This module selects the leaf identity;
//! parsing a certificate alone does not authenticate a caller.
use std::net::IpAddr;

use x509_parser::{
    extensions::GeneralName,
    prelude::{FromDer, X509Certificate},
};

/// Extract the peer identity from tonic's TLS connection, never request metadata.
///
/// # Errors
/// Returns `Unauthenticated` for missing TLS certificates or ambiguous identities.
/// The listener must require client certificates from its configured trust roots.
pub fn authenticated_peer<T>(request: &tonic::Request<T>) -> Result<String, tonic::Status> {
    peer_or_report(request, super::signal_report::global())
}

/// [`authenticated_peer`] with the reporter it hands a refusal to (ADR-0058
/// E3.8, #2380): a refused peer is one `sandbox.violation`. The report is
/// queued, never awaited, so the refusal is the same status at the same time
/// with or without a reporter.
fn peer_or_report<T>(
    request: &tonic::Request<T>,
    reporter: Option<&super::signal_report::Reporter>,
) -> Result<String, tonic::Status> {
    let identity = request
        .peer_certs()
        .and_then(|certificates| certificates.first().cloned())
        .and_then(|leaf| certificate_identity(leaf.as_ref()));
    identity.ok_or_else(|| {
        if let Some(reporter) = reporter {
            reporter.peer_refused();
        }
        invalid_identity()
    })
}

fn invalid_identity() -> tonic::Status {
    tonic::Status::unauthenticated("A single supported workload certificate identity is required.")
}

fn certificate_identity(der: &[u8]) -> Option<String> {
    let (remaining, certificate) = X509Certificate::from_der(der).ok()?;
    if !remaining.is_empty() {
        return None;
    }
    let san = certificate.subject_alternative_name().ok()??;
    match san.value.general_names.as_slice() {
        [GeneralName::DNSName(name)] => dns_identity(name),
        [GeneralName::URI(uri)] => spiffe_identity(uri),
        _ => None,
    }
}

fn dns_identity(name: &str) -> Option<String> {
    let name = name.strip_suffix('.').unwrap_or(name).to_ascii_lowercase();
    if name.is_empty()
        || !name.is_ascii()
        || name
            .bytes()
            .any(|byte| byte.is_ascii_control() || byte == b'*')
        || name.parse::<IpAddr>().is_ok()
    {
        return None;
    }
    Some(format!("dns:{name}"))
}

fn spiffe_identity(identity: &str) -> Option<String> {
    // Keep signed identity bytes stable. Reject escaped or normalized URI forms
    // rather than resolve a different principal through URL normalization.
    if identity.len() > 512
        || !identity.is_ascii()
        || identity.bytes().any(|byte| byte.is_ascii_control())
        || identity.contains(['%', '?', '#', '\\'])
    {
        return None;
    }
    let uri = reqwest::Url::parse(identity).ok()?;
    if uri.scheme() != "spiffe"
        || uri.host_str().is_none()
        || identity
            .split_once("://")?
            .1
            .split('/')
            .next()?
            .contains('@')
        || !uri.username().is_empty()
        || uri.password().is_some()
        || uri.path().is_empty()
        || uri.path() == "/"
        || uri.as_str() != identity
    {
        return None;
    }
    Some(identity.to_owned())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn metadata_cannot_supply_a_peer_identity() {
        let mut request = tonic::Request::new(());
        request
            .metadata_mut()
            .insert("x-workload-identity", "dns:worker.test".parse().unwrap());
        assert_eq!(
            authenticated_peer(&request).unwrap_err().code(),
            tonic::Code::Unauthenticated
        );
    }

    /// Main's report service as a fake: it records each request and never
    /// answers when told to hang.
    struct FakeReports {
        requests: std::sync::Mutex<Vec<crate::protocol::elitea::security::v1::ReportRequestV1>>,
        hang: bool,
    }

    #[async_trait::async_trait]
    impl super::super::signal_report::ReportClient for FakeReports {
        async fn report(
            &self,
            request: crate::protocol::elitea::security::v1::ReportRequestV1,
        ) -> Result<(), tonic::Status> {
            self.requests
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner)
                .push(request);
            if self.hang {
                std::future::pending::<()>().await;
            }
            Ok(())
        }
    }

    fn fake(hang: bool) -> std::sync::Arc<FakeReports> {
        std::sync::Arc::new(FakeReports {
            requests: std::sync::Mutex::new(Vec::new()),
            hang,
        })
    }

    /// ADR-0058 E3.8: a peer without a canonical identity is refused with the
    /// same status as before and gives one `sandbox.violation`
    /// (`reason:peer_identity`) through the report client.
    #[tokio::test]
    async fn a_refused_peer_is_reported_once_and_refused_as_before() {
        let reports = fake(false);
        let reporter = super::super::signal_report::Reporter::start(reports.clone());
        let mut request = tonic::Request::new(());
        request
            .metadata_mut()
            .insert("x-workload-identity", "dns:worker.test".parse().unwrap());
        let refused = peer_or_report(&request, Some(&reporter)).unwrap_err();
        assert_eq!(refused.code(), tonic::Code::Unauthenticated);
        assert_eq!(refused.message(), invalid_identity().message());
        tokio::time::timeout(std::time::Duration::from_secs(5), async {
            while reports.requests.lock().unwrap().is_empty() {
                tokio::task::yield_now().await;
            }
        })
        .await
        .unwrap();
        let requests = reports.requests.lock().unwrap();
        assert_eq!(requests.len(), 1);
        let signals = &requests[0].signals;
        assert_eq!(signals.len(), 1);
        assert_eq!(signals[0].r#type, "sandbox.violation");
        assert_eq!(signals[0].disposition, "blocked");
        assert_eq!(signals[0].labels, ["reason:peer_identity"]);
        // Nothing of the request reaches the signal.
        assert!(!format!("{signals:?}").contains("worker.test"));
    }

    /// A report client that never returns does not delay the refusal: the
    /// refusal is answered at once, again and again.
    #[tokio::test]
    async fn a_report_that_never_returns_never_delays_the_refusal() {
        let reports = fake(true);
        let reporter = super::super::signal_report::Reporter::start(reports.clone());
        let started = std::time::Instant::now();
        for _ in 0..512 {
            let refused = peer_or_report(&tonic::Request::new(()), Some(&reporter)).unwrap_err();
            assert_eq!(refused.code(), tonic::Code::Unauthenticated);
        }
        assert!(started.elapsed() < std::time::Duration::from_secs(1));
        // Past the bounded queue, the rest is dropped and counted.
        assert!(reporter.dropped() > 0);
    }

    #[test]
    fn without_a_reporter_the_refusal_is_unchanged() {
        assert_eq!(
            peer_or_report(&tonic::Request::new(()), None)
                .unwrap_err()
                .code(),
            tonic::Code::Unauthenticated
        );
    }

    #[test]
    fn canonical_dns_and_spiffe_identities() {
        assert_eq!(
            dns_identity("Worker.TEST."),
            Some("dns:worker.test".to_owned())
        );
        assert_eq!(
            spiffe_identity("spiffe://elitea.test/worker/one"),
            Some("spiffe://elitea.test/worker/one".to_owned())
        );
        for invalid in ["", "*.test", "127.0.0.1", "::1", "wörker.test", "worker\n"] {
            assert!(dns_identity(invalid).is_none(), "{invalid:?}");
        }
        for invalid in [
            "https://elitea.test/worker",
            "spiffe://elitea.test/",
            "spiffe://elitea.test",
            "spiffe://user@elitea.test/worker",
            "spiffe://@elitea.test/worker",
            "spiffe://elitea.test/worker?x=1",
            "spiffe://elitea.test/worker#x",
            "spiffe://elitea.test/%77orker",
            "spiffe://elitea.test/a/../worker",
        ] {
            assert!(spiffe_identity(invalid).is_none(), "{invalid:?}");
        }
    }

    #[test]
    fn leaf_certificates_require_one_identity_san() {
        assert_eq!(
            certificate_identity(include_bytes!("testdata/peer-dns.der")),
            Some("dns:worker.test".to_owned())
        );
        assert_eq!(
            certificate_identity(include_bytes!("testdata/peer-spiffe.der")),
            Some("spiffe://elitea.test/worker/one".to_owned())
        );
        for der in [
            include_bytes!("testdata/peer-mixed.der").as_slice(),
            include_bytes!("testdata/peer-cn.der").as_slice(),
            include_bytes!("testdata/peer-email.der").as_slice(),
        ] {
            assert!(certificate_identity(der).is_none());
        }
        let mut trailing = include_bytes!("testdata/peer-dns.der").to_vec();
        trailing.push(0);
        assert!(certificate_identity(&trailing).is_none());
        assert!(certificate_identity(b"invalid certificate").is_none());
    }
}
