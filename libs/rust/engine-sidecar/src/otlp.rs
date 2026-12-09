//! The span exporter's transport (ADR-0058 section 11, E8.6b3): OTLP/HTTP
//! (the default) or OTLP/gRPC with mutual TLS, read from the standard
//! variables the way the agent worker reads them
//! (`services/elitea-worker-rust/src/diagnostics/otlp.rs`) and the Go
//! services do (`libs/go/observability/exporter.go`):
//!
//! - `OTEL_EXPORTER_OTLP_TRACES_PROTOCOL`, else `OTEL_EXPORTER_OTLP_PROTOCOL`:
//!   `http/protobuf` (the default) or `grpc`.
//! - With `grpc`, the endpoint must be `https://host:port` (TLS) or
//!   `http://host:port` (plaintext); any other scheme is refused.
//! - `OTEL_EXPORTER_OTLP_CERTIFICATE` (the collector's CA; unset, the system
//!   roots), `OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE` and
//!   `OTEL_EXPORTER_OTLP_CLIENT_KEY` (the client pair, together or not at
//!   all). Any of them beside a plaintext endpoint is refused.
//!
//! An engine's telemetry never fails its start ([`crate::telemetry`]): a
//! refused configuration is reported on stderr and the engine runs without
//! export. It is never retried in plaintext. gRPC needs the `telemetry-grpc`
//! feature (tonic with TLS); a build without it (the document extractor)
//! reports `grpc` as unavailable.

use std::fmt;

use opentelemetry_otlp::SpanExporter;

pub const PROTOCOL: &str = "OTEL_EXPORTER_OTLP_PROTOCOL";
pub const TRACES_PROTOCOL: &str = "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL";
pub const ENDPOINT: &str = "OTEL_EXPORTER_OTLP_ENDPOINT";
pub const TRACES_ENDPOINT: &str = "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT";
pub const CERTIFICATE: &str = "OTEL_EXPORTER_OTLP_CERTIFICATE";
pub const CLIENT_CERTIFICATE: &str = "OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE";
pub const CLIENT_KEY: &str = "OTEL_EXPORTER_OTLP_CLIENT_KEY";

/// The exporter variables (a test passes its own).
#[derive(Clone, Debug, Default, Eq, PartialEq)]
pub struct OtlpSettings {
    pub protocol: Option<String>,
    pub traces_protocol: Option<String>,
    pub endpoint: Option<String>,
    pub traces_endpoint: Option<String>,
    pub certificate: Option<String>,
    pub client_certificate: Option<String>,
    pub client_key: Option<String>,
}

impl OtlpSettings {
    /// The process's variables.
    #[must_use]
    pub fn from_process() -> Self {
        Self::from_lookup(|name| std::env::var(name).ok())
    }

    /// The variables `read` returns.
    #[must_use]
    pub fn from_lookup(read: impl Fn(&str) -> Option<String>) -> Self {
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

    /// The first set, non-blank value.
    fn first(values: [&Option<String>; 2]) -> Option<&str> {
        values
            .into_iter()
            .flatten()
            .map(String::as_str)
            .map(str::trim)
            .find(|value| !value.is_empty())
    }

    /// The set certificate variables: the CA, the client certificate and
    /// the client key, each `None` when unset or blank.
    #[must_use]
    pub fn certificate_files(&self) -> (Option<&str>, Option<&str>, Option<&str>) {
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
pub enum OtlpProtocol {
    HttpProtobuf,
    Grpc,
}

/// Why the exporter was not built. Every message names the variables to fix
/// and none carries a variable's value.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum OtlpConfigError {
    ProtocolInvalid,
    EndpointInvalid,
    ClientPairIncomplete,
    CertificatesWithPlaintext,
    CertificateUnreadable,
    GrpcUnavailable,
    ExporterUnavailable,
}

impl fmt::Display for OtlpConfigError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str(match self {
            Self::ProtocolInvalid => {
                "OTEL_EXPORTER_OTLP_PROTOCOL (or OTEL_EXPORTER_OTLP_TRACES_PROTOCOL) must be http/protobuf (the default) or grpc"
            }
            Self::EndpointInvalid => {
                "the OTLP/gRPC endpoint (OTEL_EXPORTER_OTLP_TRACES_ENDPOINT or OTEL_EXPORTER_OTLP_ENDPOINT) must be https://host:port (TLS) or http://host:port (plaintext)"
            }
            Self::ClientPairIncomplete => {
                "OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE and OTEL_EXPORTER_OTLP_CLIENT_KEY must be set together; set both, or neither for a server-authenticated connection"
            }
            Self::CertificatesWithPlaintext => {
                "the OTLP/gRPC endpoint is plaintext http, but OTEL_EXPORTER_OTLP_CERTIFICATE, OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE or OTEL_EXPORTER_OTLP_CLIENT_KEY is set: use an https endpoint for TLS, or unset them"
            }
            Self::CertificateUnreadable => {
                "a file named by OTEL_EXPORTER_OTLP_CERTIFICATE, OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE or OTEL_EXPORTER_OTLP_CLIENT_KEY cannot be read"
            }
            Self::GrpcUnavailable => {
                "OTEL_EXPORTER_OTLP_PROTOCOL=grpc, but this build has no OTLP/gRPC exporter (the telemetry-grpc feature)"
            }
            Self::ExporterUnavailable => "the OTLP span exporter cannot start",
        })
    }
}

impl std::error::Error for OtlpConfigError {}

/// The validated protocol: the traces variable wins, `http/protobuf` when
/// neither is set.
///
/// # Errors
///
/// [`OtlpConfigError::ProtocolInvalid`] for any other value.
pub fn protocol(settings: &OtlpSettings) -> Result<OtlpProtocol, OtlpConfigError> {
    match OtlpSettings::first([&settings.traces_protocol, &settings.protocol])
        .unwrap_or_default()
        .to_ascii_lowercase()
        .as_str()
    {
        "" | "http/protobuf" => Ok(OtlpProtocol::HttpProtobuf),
        "grpc" => Ok(OtlpProtocol::Grpc),
        _ => Err(OtlpConfigError::ProtocolInvalid),
    }
}

/// The collector a gRPC exporter dials (`scheme://authority`) and whether
/// the hop is TLS.
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct GrpcTarget {
    pub uri: String,
    pub secure: bool,
}

/// The gRPC target from the endpoint variables (the traces one wins); a path
/// is dropped.
///
/// # Errors
///
/// [`OtlpConfigError::EndpointInvalid`] without an `https` or `http` scheme
/// or a host.
pub fn grpc_target(settings: &OtlpSettings) -> Result<GrpcTarget, OtlpConfigError> {
    let raw = OtlpSettings::first([&settings.traces_endpoint, &settings.endpoint])
        .ok_or(OtlpConfigError::EndpointInvalid)?;
    let (secure, rest) = if let Some(rest) = raw.strip_prefix("https://") {
        (true, rest)
    } else if let Some(rest) = raw.strip_prefix("http://") {
        (false, rest)
    } else {
        return Err(OtlpConfigError::EndpointInvalid);
    };
    let authority = rest.split(['/', '?', '#']).next().unwrap_or_default();
    if authority.is_empty() || authority.contains('@') || authority.contains(char::is_whitespace) {
        return Err(OtlpConfigError::EndpointInvalid);
    }
    let scheme = if secure { "https" } else { "http" };
    Ok(GrpcTarget {
        uri: format!("{scheme}://{authority}"),
        secure,
    })
}

/// The span exporter for `settings`: OTLP/HTTP with `http_client`, or
/// OTLP/gRPC (mutual TLS when the certificate variables are set). Must run
/// inside a Tokio runtime.
///
/// # Errors
///
/// The [`OtlpConfigError`] naming the variables to fix.
pub fn span_exporter(
    settings: &OtlpSettings,
    http_client: impl FnOnce() -> Option<reqwest::Client>,
) -> Result<SpanExporter, OtlpConfigError> {
    match protocol(settings)? {
        OtlpProtocol::HttpProtobuf => {
            use opentelemetry_otlp::{Protocol, WithExportConfig as _, WithHttpConfig as _};
            let client = http_client().ok_or(OtlpConfigError::ExporterUnavailable)?;
            SpanExporter::builder()
                .with_http()
                .with_http_client(client)
                .with_protocol(Protocol::HttpBinary)
                .build()
                .map_err(|_| OtlpConfigError::ExporterUnavailable)
        }
        OtlpProtocol::Grpc => grpc_exporter(settings),
    }
}

/// The OTLP/gRPC exporter (see the module docs).
///
/// # Errors
///
/// The [`OtlpConfigError`] naming the variables to fix.
#[cfg(feature = "telemetry-grpc")]
pub fn grpc_exporter(settings: &OtlpSettings) -> Result<SpanExporter, OtlpConfigError> {
    use opentelemetry_otlp::{WithExportConfig as _, WithTonicConfig as _};

    install_crypto_provider();
    let target = grpc_target(settings)?;
    let (ca, certificate, key) = settings.certificate_files();
    let builder = SpanExporter::builder()
        .with_tonic()
        .with_endpoint(target.uri.clone());
    let builder = if target.secure {
        builder.with_tls_config(client_tls(ca, certificate, key)?)
    } else {
        if ca.is_some() || certificate.is_some() || key.is_some() {
            return Err(OtlpConfigError::CertificatesWithPlaintext);
        }
        builder
    };
    builder
        .build()
        .map_err(|_| OtlpConfigError::ExporterUnavailable)
}

/// Install the process-default rustls provider, unless one is installed
/// already (the embedding process's choice is kept): ring with the
/// `telemetry-grpc` feature (the OTLP/gRPC exporter's TLS), aws-lc-rs
/// without it (the one reqwest's `rustls` feature links, and the only one a
/// `telemetry`-only build such as the document extractor has). A build that
/// links both ring and aws-lc-rs (every engine, and a workspace build with
/// every feature) has no implicit default: tonic's TLS client then has no
/// provider, reqwest falls back to aws-lc-rs, and sqlx always pins
/// aws-lc-rs. Every engine binary calls it first thing in `main`
/// ([`crate::telemetry::install_crypto_provider`]); [`grpc_exporter`] calls
/// it too.
pub fn install_crypto_provider() {
    if rustls::crypto::CryptoProvider::get_default().is_none() {
        #[cfg(feature = "telemetry-grpc")]
        let provider = rustls::crypto::ring::default_provider();
        #[cfg(not(feature = "telemetry-grpc"))]
        let provider = rustls::crypto::aws_lc_rs::default_provider();
        let _first = provider.install_default();
    }
}

/// Without the `telemetry-grpc` feature: the endpoint is still checked, then
/// gRPC is reported as unavailable.
///
/// # Errors
///
/// [`OtlpConfigError::GrpcUnavailable`], or the endpoint's error.
#[cfg(not(feature = "telemetry-grpc"))]
pub fn grpc_exporter(settings: &OtlpSettings) -> Result<SpanExporter, OtlpConfigError> {
    grpc_target(settings)?;
    Err(OtlpConfigError::GrpcUnavailable)
}

#[cfg(feature = "telemetry-grpc")]
fn client_tls(
    ca: Option<&str>,
    certificate: Option<&str>,
    key: Option<&str>,
) -> Result<tonic::transport::ClientTlsConfig, OtlpConfigError> {
    use tonic::transport::{Certificate, ClientTlsConfig, Identity};

    if certificate.is_some() != key.is_some() {
        return Err(OtlpConfigError::ClientPairIncomplete);
    }
    let read = |path: &str| std::fs::read(path).map_err(|_| OtlpConfigError::CertificateUnreadable);
    let mut tls = match ca {
        Some(path) => ClientTlsConfig::new().ca_certificate(Certificate::from_pem(read(path)?)),
        None => ClientTlsConfig::new().with_enabled_roots(),
    };
    if let (Some(certificate), Some(key)) = (certificate, key) {
        tls = tls.identity(Identity::from_pem(read(certificate)?, read(key)?));
    }
    Ok(tls)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn settings(pairs: &[(&str, &str)]) -> OtlpSettings {
        let owned: Vec<(String, String)> = pairs
            .iter()
            .map(|(name, value)| ((*name).to_owned(), (*value).to_owned()))
            .collect();
        OtlpSettings::from_lookup(|name| {
            owned
                .iter()
                .find(|(key, _)| key == name)
                .map(|(_, value)| value.clone())
        })
    }

    #[test]
    fn the_protocol_defaults_to_http_and_refuses_anything_else() {
        assert_eq!(protocol(&settings(&[])), Ok(OtlpProtocol::HttpProtobuf));
        assert_eq!(
            protocol(&settings(&[(PROTOCOL, "grpc")])),
            Ok(OtlpProtocol::Grpc)
        );
        assert_eq!(
            protocol(&settings(&[
                (PROTOCOL, "grpc"),
                (TRACES_PROTOCOL, "http/protobuf")
            ])),
            Ok(OtlpProtocol::HttpProtobuf)
        );
        assert_eq!(
            protocol(&settings(&[(PROTOCOL, "http/json")])),
            Err(OtlpConfigError::ProtocolInvalid)
        );
    }

    #[test]
    fn the_grpc_endpoint_needs_a_scheme_and_a_host() {
        assert_eq!(
            grpc_target(&settings(&[(ENDPOINT, "https://collector:4317/ignored")])),
            Ok(GrpcTarget {
                uri: "https://collector:4317".to_owned(),
                secure: true
            })
        );
        for endpoint in ["collector:4317", "grpc://collector:4317", "https://", ""] {
            assert_eq!(
                grpc_target(&settings(&[(ENDPOINT, endpoint)])),
                Err(OtlpConfigError::EndpointInvalid),
                "{endpoint}"
            );
        }
    }

    /// Half-set client variables are refused (and the engine starts without
    /// export: `telemetry::provider` reports the error and returns none).
    #[cfg(feature = "telemetry-grpc")]
    #[tokio::test]
    async fn a_half_set_client_pair_is_refused() {
        for half in [CLIENT_CERTIFICATE, CLIENT_KEY] {
            let refused = grpc_exporter(&settings(&[
                (PROTOCOL, "grpc"),
                (ENDPOINT, "https://collector:4317"),
                (half, "/run/secrets/tls.pem"),
            ]));
            assert!(
                matches!(refused, Err(OtlpConfigError::ClientPairIncomplete)),
                "{half}"
            );
        }
    }

    #[cfg(feature = "telemetry-grpc")]
    #[tokio::test]
    async fn certificates_beside_a_plaintext_endpoint_are_refused() {
        let refused = grpc_exporter(&settings(&[
            (ENDPOINT, "http://collector:4317"),
            (CERTIFICATE, "/run/secrets/ca.crt"),
        ]));
        assert!(matches!(
            refused,
            Err(OtlpConfigError::CertificatesWithPlaintext)
        ));
    }

    #[cfg(not(feature = "telemetry-grpc"))]
    #[test]
    fn a_build_without_grpc_reports_it_unavailable() {
        assert!(matches!(
            grpc_exporter(&settings(&[(ENDPOINT, "https://collector:4317")])),
            Err(OtlpConfigError::GrpcUnavailable)
        ));
    }

    #[test]
    fn every_error_names_its_variables_and_no_value() {
        let cases = [
            (OtlpConfigError::ProtocolInvalid, PROTOCOL),
            (OtlpConfigError::EndpointInvalid, ENDPOINT),
            (OtlpConfigError::ClientPairIncomplete, CLIENT_KEY),
            (OtlpConfigError::CertificatesWithPlaintext, CERTIFICATE),
            (OtlpConfigError::CertificateUnreadable, CLIENT_CERTIFICATE),
            (OtlpConfigError::GrpcUnavailable, PROTOCOL),
        ];
        for (error, variable) in cases {
            assert!(error.to_string().contains(variable), "{error}");
            assert!(!error.to_string().contains("/run/secrets"), "{error}");
        }
    }
}
