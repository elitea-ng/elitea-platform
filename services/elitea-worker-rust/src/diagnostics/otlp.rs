//! The trace exporter's transport (ADR-0058 section 11, E8.6b3).
//!
//! Telemetry from the worker to the collector is an internal hop, so it is
//! OTLP over gRPC with mutual TLS when the deployment configures it (the
//! chart's `otelCollector.mtls.enabled`, the default there). OTLP/HTTP stays
//! the default of the process, so the compose stacks change nothing. The
//! variables are the standard ones, read as the Go services read them
//! (`libs/go/observability/exporter.go`):
//!
//! - `OTEL_EXPORTER_OTLP_TRACES_PROTOCOL`, else `OTEL_EXPORTER_OTLP_PROTOCOL`:
//!   `http/protobuf` (the default) or `grpc`; anything else fails the start.
//! - With `grpc`, the endpoint (`OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`, else
//!   `OTEL_EXPORTER_OTLP_ENDPOINT`) must name its scheme: `https` is TLS,
//!   `http` plaintext; any other is refused rather than guessed.
//! - `OTEL_EXPORTER_OTLP_CERTIFICATE` (the CA the collector's certificate
//!   chains to; unset, the system roots), `OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE`
//!   and `OTEL_EXPORTER_OTLP_CLIENT_KEY` (the client pair, PEM). The pair
//!   comes together or not at all; any of the three beside a plaintext
//!   endpoint fails the start (the operator expects TLS); an unreadable file
//!   fails the start.
//!
//! The exporter takes the TLS configuration as it is: a handshake that fails
//! is an export error, never a plaintext retry. The client pair is read at
//! start: a renewed certificate is presented after the next restart.

use opentelemetry_otlp::{SpanExporter, WithExportConfig as _, WithTonicConfig as _};
use tonic::transport::{Certificate, ClientTlsConfig, Identity};

use super::DiagnosticInitError;

pub(crate) const PROTOCOL: &str = "OTEL_EXPORTER_OTLP_PROTOCOL";
pub(crate) const TRACES_PROTOCOL: &str = "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL";
pub(crate) const ENDPOINT: &str = "OTEL_EXPORTER_OTLP_ENDPOINT";
pub(crate) const TRACES_ENDPOINT: &str = "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT";
pub(crate) const CERTIFICATE: &str = "OTEL_EXPORTER_OTLP_CERTIFICATE";
pub(crate) const CLIENT_CERTIFICATE: &str = "OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE";
pub(crate) const CLIENT_KEY: &str = "OTEL_EXPORTER_OTLP_CLIENT_KEY";

/// The exporter variables, read once (tests pass their own).
#[derive(Clone, Debug, Default, Eq, PartialEq)]
pub(crate) struct OtlpSettings {
    pub(crate) protocol: Option<String>,
    pub(crate) traces_protocol: Option<String>,
    pub(crate) endpoint: Option<String>,
    pub(crate) traces_endpoint: Option<String>,
    pub(crate) certificate: Option<String>,
    pub(crate) client_certificate: Option<String>,
    pub(crate) client_key: Option<String>,
}

impl OtlpSettings {
    /// The process's variables.
    pub(crate) fn from_process() -> Self {
        Self::from_lookup(|name| std::env::var(name).ok())
    }

    pub(crate) fn from_lookup(read: impl Fn(&str) -> Option<String>) -> Self {
        Self {
            protocol: read(PROTOCOL),
            traces_protocol: read(TRACES_PROTOCOL),
            endpoint: read(ENDPOINT),
            traces_endpoint: read(TRACES_ENDPOINT),
            certificate: read(CERTIFICATE),
            client_certificate: read(CLIENT_CERTIFICATE),
            client_key: read(CLIENT_KEY),
        }
    }

    fn files(&self) -> (Option<&str>, Option<&str>, Option<&str>) {
        (
            set_value(self.certificate.as_deref()),
            set_value(self.client_certificate.as_deref()),
            set_value(self.client_key.as_deref()),
        )
    }
}

/// A variable's value trimmed, `None` when unset or blank.
fn set_value(value: Option<&str>) -> Option<&str> {
    value.map(str::trim).filter(|value| !value.is_empty())
}

/// The OTLP protocol the exporter speaks.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum OtlpProtocol {
    HttpProtobuf,
    Grpc,
}

/// The validated protocol: the traces variable wins, `http/protobuf` when
/// neither is set.
pub(crate) fn protocol(settings: &OtlpSettings) -> Result<OtlpProtocol, DiagnosticInitError> {
    let chosen = [&settings.traces_protocol, &settings.protocol]
        .into_iter()
        .flatten()
        .map(String::as_str)
        .map(str::trim)
        .find(|value| !value.is_empty())
        .unwrap_or_default()
        .to_ascii_lowercase();
    match chosen.as_str() {
        "" | "http/protobuf" => Ok(OtlpProtocol::HttpProtobuf),
        "grpc" => Ok(OtlpProtocol::Grpc),
        _ => Err(DiagnosticInitError::OtlpProtocolInvalid),
    }
}

/// The collector a gRPC exporter dials: its URI (`scheme://authority`) and
/// whether the hop is TLS.
#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) struct GrpcTarget {
    pub(crate) uri: String,
    pub(crate) secure: bool,
}

/// The gRPC target from the endpoint variables (the traces one wins). The
/// scheme is required; a path is ignored (gRPC names the server only).
pub(crate) fn grpc_target(settings: &OtlpSettings) -> Result<GrpcTarget, DiagnosticInitError> {
    let raw = [&settings.traces_endpoint, &settings.endpoint]
        .into_iter()
        .flatten()
        .map(String::as_str)
        .map(str::trim)
        .find(|value| !value.is_empty())
        .ok_or(DiagnosticInitError::OtlpEndpointInvalid)?;
    let (secure, rest) = if let Some(rest) = raw.strip_prefix("https://") {
        (true, rest)
    } else if let Some(rest) = raw.strip_prefix("http://") {
        (false, rest)
    } else {
        return Err(DiagnosticInitError::OtlpEndpointInvalid);
    };
    let authority = rest.split(['/', '?', '#']).next().unwrap_or_default();
    if authority.is_empty() || authority.contains('@') || authority.contains(char::is_whitespace) {
        return Err(DiagnosticInitError::OtlpEndpointInvalid);
    }
    let scheme = if secure { "https" } else { "http" };
    Ok(GrpcTarget {
        uri: format!("{scheme}://{authority}"),
        secure,
    })
}

/// The TLS configuration of the gRPC exporter: the only place the three
/// certificate variables are interpreted.
pub(crate) fn client_tls(settings: &OtlpSettings) -> Result<ClientTlsConfig, DiagnosticInitError> {
    let (ca, certificate, key) = settings.files();
    if certificate.is_some() != key.is_some() {
        return Err(DiagnosticInitError::OtlpClientPairIncomplete);
    }
    let mut tls = ClientTlsConfig::new();
    tls = match ca {
        Some(path) => {
            let pem =
                std::fs::read(path).map_err(|_| DiagnosticInitError::OtlpCertificateUnreadable)?;
            tls.ca_certificate(Certificate::from_pem(pem))
        }
        None => tls.with_enabled_roots(),
    };
    if let (Some(certificate), Some(key)) = (certificate, key) {
        let certificate = std::fs::read(certificate)
            .map_err(|_| DiagnosticInitError::OtlpCertificateUnreadable)?;
        let key = std::fs::read(key).map_err(|_| DiagnosticInitError::OtlpCertificateUnreadable)?;
        tls = tls.identity(Identity::from_pem(certificate, key));
    }
    Ok(tls)
}

/// The gRPC span exporter for `settings`, or the start error that names
/// the variables to fix. Must run inside a Tokio runtime. It installs the
/// process's rustls provider itself, as `main` does first: a build that links
/// both ring and aws-lc-rs has no implicit default, and the TLS handshake
/// would panic without one.
pub(crate) fn grpc_exporter(settings: &OtlpSettings) -> Result<SpanExporter, DiagnosticInitError> {
    super::install_tls_crypto_provider()?;
    let target = grpc_target(settings)?;
    let builder = SpanExporter::builder()
        .with_tonic()
        .with_endpoint(target.uri.clone());
    let builder = if target.secure {
        builder.with_tls_config(client_tls(settings)?)
    } else {
        // Certificates beside a plaintext endpoint mean the operator expects
        // TLS: refuse rather than send the spans in the clear.
        let (ca, certificate, key) = settings.files();
        if ca.is_some() || certificate.is_some() || key.is_some() {
            return Err(DiagnosticInitError::OtlpCertificatesWithPlaintext);
        }
        builder
    };
    builder
        .build()
        .map_err(|_| DiagnosticInitError::ExporterUnavailable)
}

#[cfg(test)]
#[path = "otlp_tests.rs"]
mod tests;
