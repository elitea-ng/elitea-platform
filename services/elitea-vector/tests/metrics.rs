//! The service's metrics endpoint (ADR-0058 E8.10): `GET /metrics` on the
//! probe listener lists the expected families, moves with an OK and a
//! failing call, and no series names a space, collection, project or user.
//!
//! The service runs over plain TCP here (the series do not depend on the
//! transport) with the metrics layer the binary installs. The failing calls
//! need no Qdrant: one without a token, one whose Qdrant does not answer.
//! The OK call needs a real Qdrant: `ELITEA_VECTOR_TEST_QDRANT_URL`, as for
//! the isolation suite; without it that part skips, unless
//! `ELITEA_VECTOR_REQUIRE_QDRANT=1` (CI), which turns the skip into a
//! failure.

use std::collections::{BTreeMap, HashMap, HashSet};
use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Duration;

use async_trait::async_trait;
use elitea_metrics::grpc::ServerMetricsLayer;
use elitea_object_ids::ProjectId;
use elitea_vector::auth::{Authenticator, IntrospectError, Introspector, TokenGrant, unix_now};
use elitea_vector::health::{Readiness, serve};
use elitea_vector::pb;
use elitea_vector::pb::vector_service_client::VectorServiceClient;
use elitea_vector::pb::vector_service_server::VectorServiceServer;
use elitea_vector::service::VectorService;
use elitea_vector::store::{CollectionSettings, Store};
use tokio::io::{AsyncReadExt as _, AsyncWriteExt as _};
use tonic::transport::{Channel, Server};
use tonic::{Code, Request};

const GOLDEN: &str = include_str!("testdata/metrics-families.txt");
const TOKEN: &str = "token-metrics";
const PROJECT: u128 = 303;
const NAMESPACE: &str = "7d3f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5f";

struct OneToken;

#[async_trait]
impl Introspector for OneToken {
    async fn introspect(&self, token: &str) -> Result<Option<TokenGrant>, IntrospectError> {
        Ok((token == TOKEN).then(|| TokenGrant {
            project_id: ProjectId::from_test_number(PROJECT),
            principal: format!("user:{PROJECT}"),
            kind: pb::TokenKind::WorkerClaim,
            expires_at_unix: unix_now() + 3600,
            sources: vec![pb::Source::ToolkitIndex],
            personal_memory_allowed: false,
            project_memory_write_refused: false,
            memory_toolkit_ids: Vec::new(),
            conversation_unbound: false,
        }))
    }
}

struct Ready;

#[async_trait]
impl Readiness for Ready {
    async fn ready(&self) -> bool {
        true
    }
}

fn qdrant_url() -> Option<String> {
    let url = std::env::var("ELITEA_VECTOR_TEST_QDRANT_URL")
        .ok()
        .filter(|url| !url.is_empty());
    assert!(
        url.is_some() || std::env::var("ELITEA_VECTOR_REQUIRE_QDRANT").as_deref() != Ok("1"),
        "ELITEA_VECTOR_REQUIRE_QDRANT=1 but ELITEA_VECTOR_TEST_QDRANT_URL is not set"
    );
    url
}

/// Serve the service over `qdrant` with the binary's metrics layer.
async fn serve_vector(qdrant: &str) -> VectorServiceClient<Channel> {
    elitea_vector::install_crypto_provider();
    let store = Arc::new(Store::new(
        qdrant_client::Qdrant::from_url(qdrant)
            .skip_compatibility_check()
            .build()
            .expect("client"),
        CollectionSettings::default(),
    ));
    let auth = Authenticator::new(Arc::new(OneToken), HashSet::new());
    let service = VectorService::new(auth, store);
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("bind");
    let address = listener.local_addr().expect("address");
    tokio::spawn(
        Server::builder()
            .layer(ServerMetricsLayer::new(
                elitea_vector::metrics::global().server(),
            ))
            .add_service(VectorServiceServer::new(service))
            .serve_with_incoming(tokio_stream::wrappers::TcpListenerStream::new(listener)),
    );
    let channel = Channel::from_shared(format!("http://{address}"))
        .expect("endpoint")
        .connect()
        .await
        .expect("connect");
    VectorServiceClient::new(channel)
}

async fn probe_listener() -> SocketAddr {
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("bind");
    let address = listener.local_addr().expect("address");
    tokio::spawn(serve(listener, Arc::new(Ready)));
    address
}

async fn get(address: SocketAddr, path: &str) -> String {
    let mut stream = tokio::net::TcpStream::connect(address)
        .await
        .expect("connect");
    stream
        .write_all(format!("GET {path} HTTP/1.1\r\nhost: x\r\n\r\n").as_bytes())
        .await
        .expect("write");
    let mut response = String::new();
    tokio::time::timeout(
        Duration::from_secs(10),
        stream.read_to_string(&mut response),
    )
    .await
    .expect("answered")
    .expect("read");
    response
}

async fn scrape(address: SocketAddr) -> String {
    let response = get(address, "/metrics").await;
    assert!(response.starts_with("HTTP/1.1 200 OK\r\n"), "{response}");
    assert!(
        response.contains("content-type: text/plain; version=0.0.4"),
        "{response}"
    );
    response.split_once("\r\n\r\n").expect("head").1.to_owned()
}

fn count(token: Option<&str>) -> Request<pb::CountRequest> {
    let mut request = Request::new(pb::CountRequest {
        scope: Some(pb::Scope {
            project_id: ProjectId::from_test_number(PROJECT).to_string(),
            source: pb::Source::ToolkitIndex.into(),
            namespace_ids: vec![NAMESPACE.to_owned()],
            ..pb::Scope::default()
        }),
        ..pb::CountRequest::default()
    });
    if let Some(token) = token {
        request.metadata_mut().insert(
            "authorization",
            format!("Bearer {token}").parse().expect("metadata"),
        );
    }
    request
}

/// name -> (type, label names), from the golden file.
fn golden() -> BTreeMap<String, (String, Vec<String>)> {
    GOLDEN
        .lines()
        .filter(|line| !line.trim().is_empty() && !line.starts_with('#'))
        .map(|line| {
            let fields = line.split_whitespace().collect::<Vec<_>>();
            assert_eq!(fields.len(), 3, "golden line {line:?}");
            let labels = if fields[2] == "-" {
                Vec::new()
            } else {
                fields[2].split(',').map(str::to_owned).collect()
            };
            (fields[0].to_owned(), (fields[1].to_owned(), labels))
        })
        .collect()
}

/// name -> (type, label names), from a text exposition body.
fn scraped(body: &str) -> BTreeMap<String, (String, Vec<String>)> {
    let mut families = BTreeMap::new();
    for line in body.lines() {
        if let Some(rest) = line.strip_prefix("# TYPE ") {
            let (name, kind) = rest.split_once(' ').expect("TYPE line");
            assert!(
                families
                    .insert(name.to_owned(), (kind.to_owned(), Vec::new()))
                    .is_none(),
                "{name} declared twice"
            );
        }
    }
    let mut seen: HashMap<String, Vec<String>> = HashMap::new();
    for line in body
        .lines()
        .filter(|line| !line.starts_with('#') && !line.is_empty())
    {
        let series = line.split_whitespace().next().expect("sample");
        let (metric, labels) = series.split_once('{').unwrap_or((series, ""));
        let family = families
            .keys()
            .find(|name| {
                metric == name.as_str()
                    || ["_bucket", "_sum", "_count"]
                        .iter()
                        .any(|suffix| metric.strip_suffix(suffix) == Some(name.as_str()))
            })
            .cloned()
            .unwrap_or_else(|| panic!("sample {metric} has no TYPE line"));
        let names = labels
            .trim_end_matches('}')
            .split(',')
            .filter(|pair| !pair.is_empty())
            .map(|pair| pair.split_once('=').expect("label pair").0.to_owned())
            .filter(|name| name != "le")
            .collect::<Vec<_>>();
        let entry = seen.entry(family.clone()).or_insert_with(|| names.clone());
        assert_eq!(
            *entry, names,
            "{family}: every series has the same label names"
        );
    }
    for (name, labels) in seen {
        if let Some(family) = families.get_mut(&name) {
            family.1 = labels;
        }
    }
    families
}

#[tokio::test]
async fn a_scrape_lists_the_golden_families_and_moves_with_the_calls() {
    let probe = probe_listener().await;
    let empty = scrape(probe).await;
    assert_eq!(scraped(&empty), golden());
    assert!(
        empty.contains(
            "rpc_server_errors_total{rpc_method=\"elitea.vector.v1.VectorService/Count\",rpc_grpc_status_code=\"UNAVAILABLE\"} 0\n"
        ),
        "{empty}"
    );

    // Failing calls: no token, then a Qdrant that does not answer.
    let mut unreachable = serve_vector("http://127.0.0.1:1").await;
    let refused = unreachable.count(count(None)).await.expect_err("no token");
    assert_eq!(refused.code(), Code::Unauthenticated);
    let failed = unreachable
        .count(count(Some(TOKEN)))
        .await
        .expect_err("Qdrant is not there");
    assert_eq!(failed.code(), Code::Unavailable);

    let mut want = vec![
        "rpc_server_requests_total{rpc_method=\"elitea.vector.v1.VectorService/Count\",rpc_grpc_status_code=\"UNAUTHENTICATED\"} 1\n",
        "rpc_server_requests_total{rpc_method=\"elitea.vector.v1.VectorService/Count\",rpc_grpc_status_code=\"UNAVAILABLE\"} 1\n",
        "rpc_server_errors_total{rpc_method=\"elitea.vector.v1.VectorService/Count\",rpc_grpc_status_code=\"UNAVAILABLE\"} 1\n",
        "elitea_vector_qdrant_request_errors_total{operation=\"list_collections\"} 1\n",
        "rpc_server_in_flight_requests 0\n",
    ];
    // The OK call, against a real Qdrant.
    if let Some(url) = qdrant_url() {
        let mut client = serve_vector(&url).await;
        client.count(count(Some(TOKEN))).await.expect("count");
        want.push(
            "rpc_server_requests_total{rpc_method=\"elitea.vector.v1.VectorService/Count\",rpc_grpc_status_code=\"OK\"} 1\n",
        );
    } else {
        eprintln!("skipped the OK call: ELITEA_VECTOR_TEST_QDRANT_URL is not set");
    }

    // A call's record ends when its response body does.
    let mut body = String::new();
    for _ in 0..200 {
        body = scrape(probe).await;
        if want.iter().all(|line| body.contains(line)) {
            break;
        }
        tokio::time::sleep(Duration::from_millis(25)).await;
    }
    for line in &want {
        assert!(body.contains(line), "{line} missing from\n{body}");
    }
    assert_eq!(scraped(&body), golden());

    // The readiness gauge follows /readyz.
    assert!(get(probe, "/readyz").await.starts_with("HTTP/1.1 200"));
    assert!(scrape(probe).await.contains("elitea_vector_ready 1\n"));
}

#[tokio::test]
async fn the_probe_routes_answer_as_before_and_an_unknown_path_is_404() {
    let probe = probe_listener().await;
    let health = get(probe, "/healthz").await;
    assert!(health.starts_with("HTTP/1.1 200 OK\r\n"), "{health}");
    assert!(health.ends_with("\r\n\r\nok\n"), "{health}");
    assert!(health.contains("content-type: text/plain\r\n"), "{health}");
    let ready = get(probe, "/readyz").await;
    assert!(ready.ends_with("\r\n\r\nready\n"), "{ready}");
    for path in ["/", "/metrics/", "/metrics?x=1", "/nothing"] {
        assert!(
            get(probe, path).await.starts_with("HTTP/1.1 404"),
            "{path} answered"
        );
    }
}

#[test]
fn no_series_names_a_space_collection_project_or_user() {
    const FORBIDDEN: &[&str] = &[
        "user",
        "project",
        "execution",
        "run",
        "tenant",
        "agent",
        "space",
        "collection",
        "repository",
        "document",
        "token",
        "host",
        "target",
    ];
    let metrics = elitea_vector::metrics::VectorMetrics::new();
    let registry = metrics.registry();
    registry.validate().expect("the registry is well formed");
    for family in registry.families() {
        for label in family.label_names {
            assert!(
                !FORBIDDEN
                    .iter()
                    .any(|forbidden| label == forbidden
                        || label.starts_with(&format!("{forbidden}_"))),
                "{} carries the label {label}",
                family.name
            );
        }
    }
}
