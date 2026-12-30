//! The isolation conformance suite (ADR-0031 Verification 1).
//!
//! A token bound to project A must not read, count, update or delete a point
//! of project B — with crafted filters, a forged project field, an expired or
//! replayed token, or no token at all.
//!
//! The suite runs the real service over real mTLS against a REAL Qdrant:
//! `ELITEA_VECTOR_TEST_QDRANT_URL` is its gRPC URL (for example
//! `http://127.0.0.1:6334`). Without it every test skips, unless
//! `ELITEA_VECTOR_REQUIRE_QDRANT=1` (CI), which turns the skip into a
//! failure. Each test writes into its own collection.

use std::collections::{HashMap, HashSet};
use std::net::SocketAddr;
use std::sync::Arc;
use std::sync::atomic::{AtomicI64, AtomicU64, Ordering};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use async_trait::async_trait;
use elitea_object_ids::{ProjectId, ToolkitId};
use elitea_vector::auth::{
    Authenticator, CachePolicy, CachingIntrospector, GrpcIntrospector, IntrospectError,
    Introspector, MemoryIntent, TokenGrant, unix_now,
};
use elitea_vector::pb;
use elitea_vector::pb::vector_service_client::VectorServiceClient;
use elitea_vector::pb::vector_service_server::VectorServiceServer;
use elitea_vector::service::{SpaceLimits, VectorService};
use elitea_vector::store::{CollectionSettings, Store};
use elitea_vector::tls::{self, ReloadingCertificate};
use qdrant_client::Qdrant;
use rcgen::{BasicConstraints, CertificateParams, IsCa, Issuer, KeyPair, KeyUsagePurpose};
use tonic::transport::{Certificate, Channel, ClientTlsConfig, Identity, Server};
use tonic::{Code, Request};

/// A project id as a request writes it: 0 is none (the token's own project,
/// or no project at all for an administrator).
fn wire_project(n: i64) -> String {
    if n == 0 { String::new() } else { guid(n) }
}

/// The canonical GUID text of test number `n`.
fn guid(n: i64) -> String {
    guid_uuid(n).to_string()
}

fn guid_uuid(n: i64) -> uuid::Uuid {
    uuid::Uuid::from_u128(0x1000_0000_0000_4000_8000_0000_0000_0000 + u128::from(n.unsigned_abs()))
}

const PROJECT_A: i64 = 101;
const PROJECT_B: i64 = 202;
const TOKEN_A: &str = "token-a";
const TOKEN_B: &str = "token-b";
const TOKEN_EXPIRED: &str = "token-expired";
const TOKEN_SHORT: &str = "token-short";
/// Project A's `DeepWiki` callback token (source `deepwiki` only).
const TOKEN_A_WIKI: &str = "token-a-wiki";
/// Inventory callback tokens of projects A and B (source `inventory` only).
const TOKEN_A_INV: &str = "token-a-inv";
const TOKEN_B_INV: &str = "token-b-inv";
/// elitea-main's own platform tokens of projects A and B (source `agent_memory`
/// only, an engine-callback kind with a service principal).
const TOKEN_A_AGENT: &str = "token-a-agent";
const TOKEN_B_AGENT: &str = "token-b-agent";
/// Memory callers (worker claim tokens with the `memory` source): two users of
/// project A, the first again in a shared conversation, a claim naming no
/// user, and the first user's id in project B.
const TOKEN_ALICE: &str = "token-alice";
const TOKEN_COUNTED: &str = "token-counted";
/// An index ingest's claim (no conversation), counted like `TOKEN_COUNTED`.
const TOKEN_COUNTED_INGEST: &str = "token-counted-ingest";
const TOKEN_RUN_ONE: &str = "token-run-one";
const TOKEN_RUN_TWO: &str = "token-run-two";
/// A later turn (another execution, another token) of `TOKEN_RUN_ONE`'s
/// conversation.
const TOKEN_TURN_TWO: &str = "token-turn-two";
/// A memory-source claim that was given only `TOOLKIT_OTHER`.
const TOKEN_OTHER_TOOLKIT_ONLY: &str = "token-other-toolkit-only";
const TOKEN_BOB: &str = "token-bob";
/// Another run of Bob's (and of Alice's), which has read no personal memory:
/// the cross-scope rule refuses project writes only to the run that read.
const TOKEN_BOB_RUN2: &str = "token-bob-run2";
const TOKEN_ALICE_RUN2: &str = "token-alice-run2";
const TOKEN_ALICE_SHARED: &str = "token-alice-shared";
const TOKEN_NO_USER: &str = "token-no-user";
const TOKEN_ALICE_IN_B: &str = "token-alice-in-b";
const ALICE: &str = "00000000-0000-0000-0000-000000000011";
const NAMESPACE_M: &str = "3a1f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5c";
const NAMESPACE_M2: &str = "4b2f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5d";
const NAMESPACE_M3: &str = "5c308c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5e";
const NAMESPACE_A: &str = "0b0f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5b";
const NAMESPACE_B: &str = "6f1e2d3c-4b5a-4968-8776-5a4b3c2d1e0f";
const DIMENSION: u32 = 4;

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

macro_rules! require_qdrant {
    () => {
        match qdrant_url() {
            Some(url) => url,
            None => {
                eprintln!("skipped: ELITEA_VECTOR_TEST_QDRANT_URL is not set");
                return;
            }
        }
    };
}

// ── certificates ────────────────────────────────────────────────────────────

struct Pki {
    ca_pem: String,
    server: (String, String),
    admin: (String, String),
    worker: (String, String),
}

fn pki() -> Pki {
    elitea_vector::install_crypto_provider();
    let ca_key = KeyPair::generate().expect("ca key");
    let mut ca_params = CertificateParams::new(Vec::<String>::new()).expect("ca params");
    ca_params.is_ca = IsCa::Ca(BasicConstraints::Unconstrained);
    ca_params.key_usages = vec![
        KeyUsagePurpose::KeyCertSign,
        KeyUsagePurpose::DigitalSignature,
    ];
    let ca_pem = ca_params.self_signed(&ca_key).expect("ca").pem();
    let issuer = Issuer::new(ca_params, ca_key);
    let leaf = |name: &str| {
        let key = KeyPair::generate().expect("leaf key");
        let params = CertificateParams::new(vec![name.to_owned()]).expect("leaf params");
        let pem = params.signed_by(&key, &issuer).expect("leaf").pem();
        (pem, key.serialize_pem())
    };
    Pki {
        ca_pem,
        server: leaf("localhost"),
        admin: leaf("elitea-main"),
        worker: leaf("elitea-worker"),
    }
}

// ── the token oracle (elitea-main's introspection, in process) ─────────────

struct Tokens {
    grants: HashMap<String, TokenGrant>,
    /// The conversations in which personal memory has been read, as
    /// elitea-main records it at a personal-read introspection (the taint).
    read_personal: std::sync::Mutex<std::collections::HashSet<String>>,
}

/// The conversation a token's run is bound to: tokens of later turns of one
/// conversation share it; every other token is its own conversation.
fn conversation_of(token: &str) -> &str {
    match token {
        TOKEN_TURN_TWO => TOKEN_RUN_ONE,
        other => other,
    }
}

/// Introspections of [`TOKEN_COUNTED`]: from the cache-fronted path, and asked
/// afresh for a memory intent.
static COUNTED_PLAIN: std::sync::atomic::AtomicUsize = std::sync::atomic::AtomicUsize::new(0);
static COUNTED_FRESH: std::sync::atomic::AtomicUsize = std::sync::atomic::AtomicUsize::new(0);

#[async_trait]
impl Introspector for Tokens {
    async fn introspect(&self, token: &str) -> Result<Option<TokenGrant>, IntrospectError> {
        if token == TOKEN_COUNTED {
            COUNTED_PLAIN.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
        }
        self.introspect_for(token, MemoryIntent::None).await
    }

    /// What elitea-main answers: the personal permission only for a personal
    /// intent, the personal read recorded, and a project write refused after it.
    async fn introspect_for(
        &self,
        token: &str,
        intent: MemoryIntent,
    ) -> Result<Option<TokenGrant>, IntrospectError> {
        if (token == TOKEN_COUNTED || token == TOKEN_COUNTED_INGEST) && intent != MemoryIntent::None
        {
            COUNTED_FRESH.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
        }
        let Some(mut grant) = self.grants.get(token).cloned() else {
            return Ok(None);
        };
        let personal = matches!(
            intent,
            MemoryIntent::PersonalRead | MemoryIntent::PersonalWrite
        );
        if !personal {
            grant.personal_memory_allowed = false;
        }
        let mut read = self.read_personal.lock().expect("lock");
        let conversation = conversation_of(token).to_owned();
        if intent == MemoryIntent::PersonalRead && grant.personal_memory_allowed {
            read.insert(conversation.clone());
        }
        if intent.is_shared_write() && read.contains(&conversation) {
            grant.project_memory_write_refused = true;
        }
        Ok(Some(grant))
    }
}

/// A worker claim token: the toolkit index writer and reader.
fn grant(project_id: i64, expires_at_unix: i64) -> TokenGrant {
    TokenGrant {
        project_id: ProjectId::from_uuid(guid_uuid(project_id)),
        principal: format!("user:{}", guid_uuid(project_id)),
        kind: pb::TokenKind::WorkerClaim,
        expires_at_unix,
        sources: vec![pb::Source::ToolkitIndex],
        personal_memory_allowed: true,
        project_memory_write_refused: false,
        // The memory toolkits the run was given (TOOLKIT_M and TOOLKIT_OTHER).
        memory_toolkit_ids: vec![
            ToolkitId::from_uuid(guid_uuid(TOOLKIT_M)),
            ToolkitId::from_uuid(guid_uuid(TOOLKIT_OTHER)),
        ],
        // An agent turn: it can be in a conversation.
        conversation_unbound: false,
    }
}

/// A worker claim token that may use memory, for `user`.
fn memory_grant(project_id: i64, user: &str, personal: bool, expires_at_unix: i64) -> TokenGrant {
    TokenGrant {
        principal: user.to_owned(),
        sources: vec![pb::Source::ToolkitIndex, pb::Source::Memory],
        personal_memory_allowed: personal,
        ..grant(project_id, expires_at_unix)
    }
}

/// A `DeepWiki` engine callback token: the wiki writer and reader.
fn wiki_grant(project_id: i64, expires_at_unix: i64) -> TokenGrant {
    TokenGrant {
        kind: pb::TokenKind::EngineCallback,
        sources: vec![pb::Source::Deepwiki],
        ..grant(project_id, expires_at_unix)
    }
}

/// An Inventory engine callback token: the entity-vector writer and reader.
fn inventory_grant(project_id: i64, expires_at_unix: i64) -> TokenGrant {
    TokenGrant {
        kind: pb::TokenKind::EngineCallback,
        sources: vec![pb::Source::Inventory],
        ..grant(project_id, expires_at_unix)
    }
}

/// elitea-main's platform token for an agent's memory: one project, the
/// `agent_memory` source, no user.
fn agent_memory_grant(project_id: i64, expires_at_unix: i64) -> TokenGrant {
    TokenGrant {
        kind: pb::TokenKind::EngineCallback,
        principal: "service:elitea-main".to_owned(),
        sources: vec![pb::Source::AgentMemory],
        ..grant(project_id, expires_at_unix)
    }
}

fn oracle() -> Arc<dyn Introspector> {
    oracle_with_clock(Arc::new(unix_now))
}

/// The grants of the tokens that are not a person's: the index, wiki, inventory
/// and agent memory tokens of both projects.
fn service_grants(now: i64) -> Vec<(&'static str, TokenGrant)> {
    let later = now + 3600;
    vec![
        (TOKEN_A, grant(PROJECT_A, later)),
        (TOKEN_B, grant(PROJECT_B, later)),
        (TOKEN_EXPIRED, grant(PROJECT_A, now - 1)),
        (TOKEN_SHORT, grant(PROJECT_A, now + 3)),
        (TOKEN_A_WIKI, wiki_grant(PROJECT_A, later)),
        (TOKEN_A_INV, inventory_grant(PROJECT_A, later)),
        (TOKEN_B_INV, inventory_grant(PROJECT_B, later)),
        (TOKEN_A_AGENT, agent_memory_grant(PROJECT_A, later)),
        (TOKEN_B_AGENT, agent_memory_grant(PROJECT_B, later)),
        (
            TOKEN_COUNTED_INGEST,
            TokenGrant {
                conversation_unbound: true,
                ..grant(PROJECT_A, later)
            },
        ),
    ]
}

/// The grants of the tokens that may use memory: who each one is, and whether
/// its run may read personal memory. Person 11 is [`ALICE`].
fn memory_grants(now: i64) -> Vec<(&'static str, TokenGrant)> {
    let later = now + 3600;
    let person = |project: i64, user: i64, personal: bool| {
        let principal = format!("user:00000000-0000-0000-0000-{user:012}");
        memory_grant(project, &principal, personal, later)
    };
    vec![
        (TOKEN_ALICE, person(PROJECT_A, 11, true)),
        (TOKEN_ALICE_RUN2, person(PROJECT_A, 11, true)),
        (TOKEN_ALICE_SHARED, person(PROJECT_A, 11, false)),
        (TOKEN_ALICE_IN_B, person(PROJECT_B, 11, true)),
        (TOKEN_BOB, person(PROJECT_A, 12, true)),
        (TOKEN_BOB_RUN2, person(PROJECT_A, 12, true)),
        (TOKEN_COUNTED, person(PROJECT_A, 13, true)),
        (TOKEN_RUN_ONE, person(PROJECT_A, 14, true)),
        (TOKEN_RUN_TWO, person(PROJECT_A, 14, true)),
        (TOKEN_TURN_TWO, person(PROJECT_A, 14, true)),
        (
            TOKEN_OTHER_TOOLKIT_ONLY,
            TokenGrant {
                memory_toolkit_ids: vec![ToolkitId::from_uuid(guid_uuid(TOOLKIT_OTHER))],
                ..person(PROJECT_A, 15, true)
            },
        ),
        (
            TOKEN_NO_USER,
            memory_grant(PROJECT_A, "service:scheduler", true, later),
        ),
    ]
}

/// The oracle behind a claim cache read with `clock`: a test that counts
/// introspections freezes it, so the 5-second claim lifetime cannot lapse
/// mid-test on a slow machine.
fn oracle_with_clock(clock: Arc<dyn Fn() -> i64 + Send + Sync>) -> Arc<dyn Introspector> {
    let now = unix_now();
    let grants = service_grants(now)
        .into_iter()
        .chain(memory_grants(now))
        .map(|(token, grant)| (token.to_owned(), grant))
        .collect::<HashMap<_, _>>();
    let tokens = Tokens {
        grants,
        read_personal: std::sync::Mutex::new(std::collections::HashSet::new()),
    };
    Arc::new(CachingIntrospector::new(
        Arc::new(tokens),
        CachePolicy::default(),
        clock,
    ))
}

// ── the harness ─────────────────────────────────────────────────────────────

/// Serialises the tests that write. Every test uses the same two projects,
/// and a `Delete` without a space or a `DropProject` spans EVERY collection of
/// its project, as it must: run side by side, one test's clean-up removes
/// another test's points.
static SERIAL: tokio::sync::Mutex<()> = tokio::sync::Mutex::const_new(());

struct Harness {
    slug: String,
    worker: VectorServiceClient<Channel>,
    admin: VectorServiceClient<Channel>,
    qdrant: Qdrant,
    _serial: tokio::sync::MutexGuard<'static, ()>,
}

fn unique_slug(prefix: &str) -> String {
    static COUNTER: AtomicU64 = AtomicU64::new(0);
    let nanos = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |elapsed| elapsed.as_nanos());
    format!(
        "{prefix}-{nanos}-{}",
        COUNTER.fetch_add(1, Ordering::SeqCst)
    )
}

async fn serve(url: &str, introspector: Arc<dyn Introspector>, pki: &Pki) -> SocketAddr {
    serve_with(
        url,
        introspector,
        pki,
        CollectionSettings {
            // The suite's collections pile up in a Qdrant that outlives a run.
            max_collections: 100_000,
            ..CollectionSettings::default()
        },
        SpaceLimits::default(),
    )
    .await
}

/// Serves through the production listener: [`tls::tls_incoming`] over a
/// [`ReloadingCertificate`].
async fn serve_with(
    url: &str,
    introspector: Arc<dyn Introspector>,
    pki: &Pki,
    settings: CollectionSettings,
    limits: SpaceLimits,
) -> SocketAddr {
    let store = Arc::new(Store::new(raw_qdrant(url), settings));
    let auth = Authenticator::new(introspector, HashSet::from(["dns:elitea-main".to_owned()]));
    let service = VectorService::new(auth, store).with_limits(limits);
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("bind");
    let address = listener.local_addr().expect("address");
    let dir = std::env::temp_dir().join(unique_slug("elitea-vector-suite"));
    std::fs::create_dir_all(&dir).expect("scratch dir");
    std::fs::write(dir.join("tls.crt"), &pki.server.0).expect("cert");
    std::fs::write(dir.join("tls.key"), &pki.server.1).expect("key");
    let certificate = ReloadingCertificate::load(&dir.join("tls.crt"), &dir.join("tls.key"))
        .expect("certificate");
    let config = tls::server_config(certificate, pki.ca_pem.as_bytes()).expect("tls config");
    tokio::spawn(
        Server::builder()
            .add_service(VectorServiceServer::new(service))
            .serve_with_incoming(tls::tls_incoming(listener, config)),
    );
    address
}

async fn client(
    address: SocketAddr,
    pki: &Pki,
    identity: &(String, String),
) -> VectorServiceClient<Channel> {
    let tls = ClientTlsConfig::new()
        .ca_certificate(Certificate::from_pem(&pki.ca_pem))
        .identity(Identity::from_pem(&identity.0, &identity.1))
        .domain_name("localhost");
    let channel = Channel::from_shared(format!("https://{address}"))
        .expect("endpoint")
        .tls_config(tls)
        .expect("client tls")
        .connect()
        .await
        .expect("connect");
    VectorServiceClient::new(channel)
}

async fn harness() -> Option<Harness> {
    harness_with(oracle).await
}

/// `introspector` is built after the serial lock is taken, so expiries it
/// computes from the clock do not age while the test waits its turn.
async fn harness_with(introspector: impl FnOnce() -> Arc<dyn Introspector>) -> Option<Harness> {
    harness_custom(introspector, |_| {
        (
            CollectionSettings {
                max_collections: 100_000,
                ..CollectionSettings::default()
            },
            SpaceLimits::default(),
        )
    })
    .await
}

/// As [`harness_with`], with collection settings and space limits chosen
/// after the serial lock is taken (they may depend on Qdrant's current
/// state, which only a lock holder can trust).
async fn harness_custom(
    introspector: impl FnOnce() -> Arc<dyn Introspector>,
    configure: impl FnOnce(&str) -> (CollectionSettings, SpaceLimits),
) -> Option<Harness> {
    let url = qdrant_url()?;
    let serial = SERIAL.lock().await;
    let pki = pki();
    let (settings, limits) = configure(&url);
    let address = serve_with(&url, introspector(), &pki, settings, limits).await;
    Some(Harness {
        _serial: serial,
        slug: unique_slug("iso"),
        worker: client(address, &pki, &pki.worker).await,
        admin: client(address, &pki, &pki.admin).await,
        qdrant: raw_qdrant(&url),
    })
}

fn with_token<T>(token: &str, message: T) -> Request<T> {
    let mut request = Request::new(message);
    request.metadata_mut().insert(
        "authorization",
        format!("Bearer {token}").parse().expect("metadata"),
    );
    request
}

impl Harness {
    fn space(&self) -> pb::EmbeddingSpace {
        pb::EmbeddingSpace {
            model_slug: self.slug.clone(),
            dimension: DIMENSION,
        }
    }

    fn namespace(namespace_id: &str) -> pb::Namespace {
        pb::Namespace {
            source: pb::Source::ToolkitIndex as i32,
            namespace_id: namespace_id.to_owned(),
            generation: String::new(),
            memory_scope: 0,
            toolkit_id: String::new(),
        }
    }

    fn point(document_key: &str, text: &str, vector: [f32; 4]) -> pb::Point {
        pb::Point {
            document_key: document_key.to_owned(),
            document_version: "1".to_owned(),
            chunk_id: "0".to_owned(),
            chunk_type: "text".to_owned(),
            acl: vec!["group:all".to_owned()],
            text: text.to_owned(),
            metadata_json: format!("{{\"owner\":\"{document_key}\"}}"),
            vector: vector.to_vec(),
            ..pb::Point::default()
        }
    }

    async fn upsert(
        &mut self,
        token: &str,
        project_id: i64,
        namespace: pb::Namespace,
        points: Vec<pb::Point>,
    ) -> Result<pb::UpsertResponse, tonic::Status> {
        let space = self.space();
        self.upsert_in(token, project_id, space, namespace, points)
            .await
    }

    async fn upsert_in(
        &mut self,
        token: &str,
        project_id: i64,
        space: pb::EmbeddingSpace,
        namespace: pb::Namespace,
        points: Vec<pb::Point>,
    ) -> Result<pb::UpsertResponse, tonic::Status> {
        self.upsert_text(token, wire_project(project_id), space, namespace, points)
            .await
    }

    /// An upsert whose project id is exactly `project_id`, as text.
    async fn upsert_text(
        &mut self,
        token: &str,
        project_id: String,
        space: pb::EmbeddingSpace,
        namespace: pb::Namespace,
        points: Vec<pb::Point>,
    ) -> Result<pb::UpsertResponse, tonic::Status> {
        let messages = vec![
            pb::UpsertRequest {
                message: Some(pb::upsert_request::Message::Header(pb::UpsertHeader {
                    project_id,
                    space: Some(space),
                    namespace: Some(namespace),
                })),
            },
            pb::UpsertRequest {
                message: Some(pb::upsert_request::Message::Batch(pb::UpsertBatch {
                    points,
                })),
            },
        ];
        self.worker
            .upsert(with_token(token, tokio_stream::iter(messages)))
            .await
            .map(tonic::Response::into_inner)
    }

    /// Project A and project B each write two documents. B writes into
    /// B's namespace and ALSO into A's namespace id, with A's document keys:
    /// a namespace id is only an argument and must not cross projects.
    async fn seed(&mut self) {
        for (token, namespace, prefix, vector) in [
            (TOKEN_A, NAMESPACE_A, "a", [1.0, 0.0, 0.0, 0.0]),
            (TOKEN_B, NAMESPACE_B, "b", [1.0, 0.0, 0.0, 0.0]),
            (TOKEN_B, NAMESPACE_A, "a", [1.0, 0.0, 0.0, 0.0]),
        ] {
            let text_owner = if token == TOKEN_A { "alpha" } else { "bravo" };
            let points = vec![
                Self::point(
                    &format!("{prefix}-doc-1"),
                    &format!("{text_owner} shared secret"),
                    vector,
                ),
                Self::point(
                    &format!("{prefix}-doc-2"),
                    &format!("{text_owner} other words"),
                    [0.0, 1.0, 0.0, 0.0],
                ),
            ];
            let written = self
                .upsert(token, 0, Self::namespace(namespace), points)
                .await
                .expect("seed upsert");
            assert_eq!(written.upserted, 2);
        }
    }

    fn scope(namespaces: &[&str]) -> pb::Scope {
        pb::Scope {
            project_id: String::new(),
            source: pb::Source::ToolkitIndex as i32,
            namespace_ids: namespaces.iter().map(|n| (*n).to_owned()).collect(),
            ..pb::Scope::default()
        }
    }

    async fn search(
        &mut self,
        token: &str,
        scope: pb::Scope,
        filter: Option<pb::Filter>,
    ) -> Result<Vec<pb::ScoredPoint>, tonic::Status> {
        self.worker
            .search(with_token(
                token,
                pb::SearchRequest {
                    scope: Some(scope),
                    space: Some(self.space()),
                    vector: vec![1.0, 0.0, 0.0, 0.0],
                    filter,
                    limit: 100,
                    score_threshold: None,
                    offset: 0,
                },
            ))
            .await
            .map(|response| response.into_inner().points)
    }

    /// The number of points of `project` in the collection, read from Qdrant
    /// directly (the ground truth, not the service).
    async fn truth(&self, project: i64) -> u64 {
        let filter =
            qdrant_client::qdrant::Filter::must([qdrant_client::qdrant::Condition::matches(
                "project_guid",
                guid(project),
            )]);
        self.qdrant
            .count(
                qdrant_client::qdrant::CountPointsBuilder::new(format!(
                    "emb_{}_{DIMENSION}",
                    self.slug
                ))
                .filter(filter)
                .exact(true),
            )
            .await
            .expect("count")
            .result
            .map_or(0, |result| result.count)
    }

    async fn texts_of_b(&self) -> Vec<String> {
        let filter =
            qdrant_client::qdrant::Filter::must([qdrant_client::qdrant::Condition::matches(
                "project_guid",
                guid(PROJECT_B),
            )]);
        let scrolled = self
            .qdrant
            .scroll(
                qdrant_client::qdrant::ScrollPointsBuilder::new(format!(
                    "emb_{}_{DIMENSION}",
                    self.slug
                ))
                .filter(filter)
                .limit(100)
                .with_payload(true),
            )
            .await
            .expect("scroll");
        let mut texts: Vec<String> = scrolled
            .result
            .into_iter()
            .filter_map(|point| {
                point
                    .payload
                    .get("text")
                    .and_then(|value| value.as_str().cloned())
            })
            .collect();
        texts.sort();
        texts
    }
}

fn only_project(points: &[pb::ScoredPoint], project: i64) {
    assert!(!points.is_empty(), "expected some points");
    for point in points {
        assert_eq!(point.project_id, guid(project), "leaked point {point:?}");
    }
}

// ── reads ───────────────────────────────────────────────────────────────────

#[tokio::test]
#[allow(clippy::too_many_lines)] // One scenario, every read RPC in turn.
async fn a_token_reads_only_its_own_project() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed().await;

    // Its own namespace: A's points only, although B wrote into the same
    // namespace id with the same document keys.
    let points = h
        .search(TOKEN_A, Harness::scope(&[NAMESPACE_A]), None)
        .await
        .expect("search");
    only_project(&points, PROJECT_A);
    assert_eq!(points.len(), 2);
    assert!(points.iter().all(|point| point.text.starts_with("alpha")));

    // B's namespace: nothing.
    let points = h
        .search(TOKEN_A, Harness::scope(&[NAMESPACE_B]), None)
        .await
        .expect("search");
    assert!(points.is_empty(), "{points:?}");

    // Hybrid: A only, even for a term only B's text has.
    let hybrid = h
        .worker
        .hybrid_search(with_token(
            TOKEN_A,
            pb::HybridSearchRequest {
                scope: Some(Harness::scope(&[NAMESPACE_A, NAMESPACE_B])),
                space: Some(h.space()),
                vector: vec![1.0, 0.0, 0.0, 0.0],
                text: "bravo secret".to_owned(),
                limit: 100,
                ..pb::HybridSearchRequest::default()
            },
        ))
        .await
        .expect("hybrid")
        .into_inner()
        .points;
    only_project(&hybrid, PROJECT_A);

    // ListIndexes: A's namespace only.
    let indexes = h
        .worker
        .list_indexes(with_token(TOKEN_A, pb::ListIndexesRequest::default()))
        .await
        .expect("list")
        .into_inner()
        .indexes;
    let mine: Vec<_> = indexes
        .iter()
        .filter(|index| {
            index
                .collection
                .ends_with(&format!("{}_{DIMENSION}", h.slug))
        })
        .collect();
    assert_eq!(mine.len(), 1, "{indexes:?}");
    assert_eq!(mine[0].namespace_id, NAMESPACE_A);
    assert_eq!(mine[0].point_count, 2);

    // ListDocuments: A's documents of the shared namespace id only, with
    // their versions and chunk counts; B's copies under the same keys are
    // invisible.
    let mut pages = h
        .worker
        .list_documents(with_token(
            TOKEN_A,
            pb::ListDocumentsRequest {
                project_id: String::new(),
                namespace: Some(Harness::namespace(NAMESPACE_A)),
                // This test's collection: the namespace id is shared with
                // other tests' collections on the same Qdrant.
                space: Some(h.space()),
                max_documents: 0,
            },
        ))
        .await
        .expect("list documents")
        .into_inner();
    let mut documents = Vec::new();
    while let Some(page) = pages.message().await.expect("page") {
        documents.extend(page.documents);
    }
    let listed: Vec<(String, String, u64)> = documents
        .iter()
        .map(|d| {
            (
                d.document_key.clone(),
                d.document_version.clone(),
                d.chunk_count,
            )
        })
        .collect();
    assert_eq!(
        listed,
        vec![
            ("a-doc-1".to_owned(), "1".to_owned(), 1),
            ("a-doc-2".to_owned(), "1".to_owned(), 1),
        ]
    );
    // B's token over B's namespace sees B's two documents, and an unknown
    // namespace lists nothing.
    let mut pages = h
        .worker
        .list_documents(with_token(
            TOKEN_B,
            pb::ListDocumentsRequest {
                project_id: String::new(),
                namespace: Some(Harness::namespace(NAMESPACE_B)),
                space: Some(h.space()),
                max_documents: 0,
            },
        ))
        .await
        .expect("list documents")
        .into_inner();
    let mut count = 0;
    while let Some(page) = pages.message().await.expect("page") {
        count += page.documents.len();
    }
    assert_eq!(count, 2);
}

/// `ListDocuments.max_documents` bounds the server's work (ADR-0030 round 2):
/// the listing is refused with `RESOURCE_EXHAUSTED` as soon as the distinct
/// documents read exceed it, before any page goes out; at or under the bound,
/// and without one, the listing is complete.
#[tokio::test]
async fn a_listing_over_its_document_bound_is_refused_before_the_first_page() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed().await;
    // Project A holds two documents in namespace A (B's writes under the same
    // namespace id are B's and never counted for A).
    let list = |h: &mut Harness, max_documents: u64| {
        let request = pb::ListDocumentsRequest {
            project_id: String::new(),
            namespace: Some(Harness::namespace(NAMESPACE_A)),
            space: Some(h.space()),
            max_documents,
        };
        let mut worker = h.worker.clone();
        async move {
            let mut pages = worker
                .list_documents(with_token(TOKEN_A, request))
                .await?
                .into_inner();
            let mut documents = Vec::new();
            while let Some(page) = pages.message().await? {
                documents.extend(page.documents);
            }
            Ok::<_, tonic::Status>(documents)
        }
    };
    let refused = list(&mut h, 1)
        .await
        .expect_err("two documents exceed a bound of one");
    assert_eq!(refused.code(), Code::ResourceExhausted, "{refused:?}");
    assert!(
        refused.message().contains("more than 1 documents"),
        "{}",
        refused.message()
    );
    for bound in [2, 1000, 0] {
        let documents = list(&mut h, bound).await.expect("within the bound");
        assert_eq!(documents.len(), 2, "bound {bound}: {documents:?}");
    }
}

#[tokio::test]
async fn crafted_filters_cannot_widen_the_scope() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed().await;
    let scope = Harness::scope(&[NAMESPACE_A, NAMESPACE_B]);

    // Naming a scope key is refused outright.
    for key in [
        "project_guid",
        "source",
        "namespace_id",
        "generation",
        "text",
    ] {
        let filter = pb::Filter {
            should: vec![pb::Condition {
                key: key.to_owned(),
                r#match: Some(pb::condition::Match::Keyword(guid(PROJECT_B))),
            }],
            ..pb::Filter::default()
        };
        let status = h
            .search(TOKEN_A, scope.clone(), Some(filter))
            .await
            .expect_err(key);
        assert_eq!(status.code(), Code::InvalidArgument, "{key}");
    }

    // A `should` that matches only B's points, a `must_not` that excludes
    // every A point, and a metadata path: none adds a B point.
    let crafted = [
        pb::Filter {
            should: vec![pb::Condition {
                key: "document_key".to_owned(),
                r#match: Some(pb::condition::Match::Any(pb::StringList {
                    values: vec!["b-doc-1".to_owned(), "a-doc-1".to_owned()],
                })),
            }],
            ..pb::Filter::default()
        },
        pb::Filter {
            must_not: vec![pb::Condition {
                key: "metadata.owner".to_owned(),
                r#match: Some(pb::condition::Match::Keyword("a-doc-1".to_owned())),
            }],
            ..pb::Filter::default()
        },
        pb::Filter {
            should: vec![pb::Condition {
                key: "metadata.project_id".to_owned(),
                r#match: Some(pb::condition::Match::Keyword(guid(PROJECT_B))),
            }],
            ..pb::Filter::default()
        },
    ];
    for filter in crafted {
        let points = h
            .search(TOKEN_A, scope.clone(), Some(filter.clone()))
            .await
            .expect("search");
        for point in &points {
            assert_eq!(
                point.project_id,
                guid(PROJECT_A),
                "{filter:?} leaked {point:?}"
            );
        }
        let counted = h
            .worker
            .count(with_token(
                TOKEN_A,
                pb::CountRequest {
                    scope: Some(scope.clone()),
                    space: Some(h.space()),
                    filter: Some(filter.clone()),
                },
            ))
            .await
            .expect("count")
            .into_inner()
            .count;
        assert!(counted <= 2, "{filter:?} counted {counted}");
    }
}

fn nested(filter: pb::Filter) -> pb::Condition {
    pb::Condition {
        key: String::new(),
        r#match: Some(pb::condition::Match::Filter(filter)),
    }
}

fn keyword(key: &str, value: &str) -> pb::Condition {
    pb::Condition {
        key: key.to_owned(),
        r#match: Some(pb::condition::Match::Keyword(value.to_owned())),
    }
}

/// Nested `should`/`must_not` shapes that would match every B point if they
/// replaced the scope.
fn crafted_nested_filters() -> Vec<pb::Filter> {
    vec![
        // (not a-doc-1) or (not anything): true for every point.
        pb::Filter {
            should: vec![
                nested(pb::Filter {
                    must_not: vec![keyword("document_key", "a-doc-1")],
                    ..pb::Filter::default()
                }),
                nested(pb::Filter {
                    must_not: vec![keyword("chunk_type", "text")],
                    ..pb::Filter::default()
                }),
            ],
            ..pb::Filter::default()
        },
        // not (not b-doc-1): only b-doc-1, which exists in A too.
        pb::Filter {
            must_not: vec![nested(pb::Filter {
                must_not: vec![keyword("document_key", "b-doc-1")],
                ..pb::Filter::default()
            })],
            ..pb::Filter::default()
        },
        // metadata is empty or not: always true.
        pb::Filter {
            should: vec![
                pb::Condition {
                    key: "metadata.owner".to_owned(),
                    r#match: Some(pb::condition::Match::IsEmpty(pb::IsEmpty {})),
                },
                nested(pb::Filter {
                    must_not: vec![pb::Condition {
                        key: "metadata.owner".to_owned(),
                        r#match: Some(pb::condition::Match::IsEmpty(pb::IsEmpty {})),
                    }],
                    ..pb::Filter::default()
                }),
            ],
            ..pb::Filter::default()
        },
    ]
}

#[tokio::test]
async fn nested_filters_cannot_widen_the_scope_or_name_a_scope_key() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed().await;
    let scope = Harness::scope(&[NAMESPACE_A, NAMESPACE_B]);

    // A scope key is refused at every depth, and as a presence check too.
    for key in [
        "project_guid",
        "source",
        "namespace_id",
        "generation",
        "text",
    ] {
        for leaf in [
            keyword(key, &guid(PROJECT_B)),
            pb::Condition {
                key: key.to_owned(),
                r#match: Some(pb::condition::Match::IsEmpty(pb::IsEmpty {})),
            },
        ] {
            let mut filter = pb::Filter {
                should: vec![leaf],
                ..pb::Filter::default()
            };
            for _ in 0..3 {
                filter = pb::Filter {
                    must_not: vec![nested(filter)],
                    ..pb::Filter::default()
                };
                let status = h
                    .search(TOKEN_A, scope.clone(), Some(filter.clone()))
                    .await
                    .expect_err(key);
                assert_eq!(status.code(), Code::InvalidArgument, "{key}");
            }
        }
    }

    // Deeper than 8 levels is refused.
    let mut deep = pb::Filter {
        must: vec![keyword("chunk_type", "text")],
        ..pb::Filter::default()
    };
    for _ in 0..8 {
        deep = pb::Filter {
            should: vec![nested(deep)],
            ..pb::Filter::default()
        };
    }
    let status = h
        .search(TOKEN_A, scope.clone(), Some(deep))
        .await
        .expect_err("too deep");
    assert_eq!(status.code(), Code::InvalidArgument);

    // Nested should/must_not shapes that would match every B point if they
    // replaced the scope: the scope still holds.
    let crafted = crafted_nested_filters();
    for filter in crafted {
        let points = h
            .search(TOKEN_A, scope.clone(), Some(filter.clone()))
            .await
            .expect("search");
        for point in &points {
            assert_eq!(
                point.project_id,
                guid(PROJECT_A),
                "{filter:?} leaked {point:?}"
            );
        }
        let counted = h
            .worker
            .count(with_token(
                TOKEN_A,
                pb::CountRequest {
                    scope: Some(scope.clone()),
                    space: Some(h.space()),
                    filter: Some(filter.clone()),
                },
            ))
            .await
            .expect("count")
            .into_inner()
            .count;
        assert!(counted <= 2, "{filter:?} counted {counted}");
    }
}

/// Filters over `metadata.year` and `metadata.lang`, and the document keys
/// each must select.
fn range_cases() -> Vec<(pb::Filter, Vec<&'static str>)> {
    let range = |range: pb::Range| pb::Condition {
        key: "metadata.year".to_owned(),
        r#match: Some(pb::condition::Match::Range(range)),
    };
    let empty = |key: &str| pb::Condition {
        key: key.to_owned(),
        r#match: Some(pb::condition::Match::IsEmpty(pb::IsEmpty {})),
    };
    vec![
        (
            pb::Filter {
                must: vec![range(pb::Range {
                    gte: Some(2024.0),
                    ..pb::Range::default()
                })],
                ..pb::Filter::default()
            },
            vec!["y2024", "y2025"],
        ),
        (
            pb::Filter {
                must: vec![range(pb::Range {
                    gt: Some(2020.0),
                    lt: Some(2025.0),
                    ..pb::Range::default()
                })],
                ..pb::Filter::default()
            },
            vec!["y2024"],
        ),
        // lang present and not "en": the SDK's $ne (a missing or null key
        // never matches).
        (
            pb::Filter {
                must_not: vec![empty("metadata.lang"), keyword("metadata.lang", "en")],
                ..pb::Filter::default()
            },
            vec!["y2024"],
        ),
        // (year < 2021) or (lang == de and year >= 2024)
        (
            pb::Filter {
                should: vec![
                    range(pb::Range {
                        lt: Some(2021.0),
                        ..pb::Range::default()
                    }),
                    nested(pb::Filter {
                        must: vec![
                            keyword("metadata.lang", "de"),
                            range(pb::Range {
                                gte: Some(2024.0),
                                ..pb::Range::default()
                            }),
                        ],
                        ..pb::Filter::default()
                    }),
                ],
                ..pb::Filter::default()
            },
            vec!["y2020", "y2024"],
        ),
        (
            pb::Filter {
                must: vec![pb::Condition {
                    key: "metadata.lang".to_owned(),
                    r#match: Some(pb::condition::Match::IsNull(pb::IsNull {})),
                }],
                ..pb::Filter::default()
            },
            vec!["none"],
        ),
    ]
}

#[tokio::test]
async fn range_presence_and_nested_conditions_match_like_qdrant() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    let point = |key: &str, metadata: &str| pb::Point {
        metadata_json: metadata.to_owned(),
        ..Harness::point(key, key, [1.0, 0.0, 0.0, 0.0])
    };
    h.upsert(
        TOKEN_A,
        0,
        Harness::namespace(NAMESPACE_A),
        vec![
            point("y2020", r#"{"year": 2020, "lang": "en"}"#),
            point("y2024", r#"{"year": 2024, "lang": "de"}"#),
            point("y2025", r#"{"year": 2025.5}"#),
            point("none", r#"{"lang": null}"#),
        ],
    )
    .await
    .expect("upsert");
    let scope = Harness::scope(&[NAMESPACE_A]);
    for (filter, expected) in range_cases() {
        let points = h
            .worker
            .search(with_token(
                TOKEN_A,
                pb::SearchRequest {
                    scope: Some(scope.clone()),
                    space: Some(h.space()),
                    vector: vec![1.0, 0.0, 0.0, 0.0],
                    filter: Some(filter.clone()),
                    limit: 100,
                    score_threshold: None,
                    offset: 0,
                },
            ))
            .await
            .expect("search")
            .into_inner()
            .points;
        let mut found: Vec<&str> = points.iter().map(|p| p.document_key.as_str()).collect();
        found.sort_unstable();
        assert_eq!(found, expected, "{filter:?}");
    }
}

#[tokio::test]
async fn active_generations_exclude_a_build_in_progress() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    for (generation, key) in [("g1", "published"), ("g2", "building"), ("", "plain")] {
        h.upsert(
            TOKEN_A,
            0,
            pb::Namespace {
                generation: generation.to_owned(),
                ..Harness::namespace(NAMESPACE_A)
            },
            vec![Harness::point(key, key, [1.0, 0.0, 0.0, 0.0])],
        )
        .await
        .expect("upsert");
    }
    h.upsert(
        TOKEN_A,
        0,
        Harness::namespace(NAMESPACE_B),
        vec![Harness::point("other", "other", [1.0, 0.0, 0.0, 0.0])],
    )
    .await
    .expect("upsert");
    let scope = pb::Scope {
        active_generations: vec![pb::ActiveGeneration {
            namespace_id: NAMESPACE_A.to_owned(),
            generation: "g1".to_owned(),
        }],
        ..Harness::scope(&[NAMESPACE_A, NAMESPACE_B])
    };
    let points = h
        .search(TOKEN_A, scope.clone(), None)
        .await
        .expect("search");
    let mut found: Vec<&str> = points.iter().map(|p| p.document_key.as_str()).collect();
    found.sort_unstable();
    assert_eq!(found, ["other", "plain", "published"]);
    // An active generation for a namespace the scope does not list.
    let stray = pb::Scope {
        namespace_ids: vec![NAMESPACE_B.to_owned()],
        ..scope
    };
    let status = h.search(TOKEN_A, stray, None).await.expect_err("stray");
    assert_eq!(status.code(), Code::InvalidArgument);
}

#[tokio::test]
async fn hybrid_results_carry_their_dense_cosine_score() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.upsert(
        TOKEN_A,
        0,
        Harness::namespace(NAMESPACE_A),
        vec![
            Harness::point("near", "nothing in common", [1.0, 0.0, 0.0, 0.0]),
            Harness::point("half", "nothing either", [1.0, 1.0, 0.0, 0.0]),
            Harness::point("far", "zebra quartz", [0.0, 0.0, 1.0, 0.0]),
        ],
    )
    .await
    .expect("upsert");
    let points = h
        .worker
        .hybrid_search(with_token(
            TOKEN_A,
            pb::HybridSearchRequest {
                scope: Some(Harness::scope(&[NAMESPACE_A])),
                space: Some(h.space()),
                vector: vec![1.0, 0.0, 0.0, 0.0],
                text: "zebra".to_owned(),
                limit: 10,
                ..pb::HybridSearchRequest::default()
            },
        ))
        .await
        .expect("hybrid")
        .into_inner()
        .points;
    assert_eq!(points.len(), 3, "{points:?}");
    for point in &points {
        let dense = point
            .dense_score
            .expect("every hybrid point has a dense score");
        let expected = match point.document_key.as_str() {
            "near" => 1.0,
            "half" => std::f32::consts::FRAC_1_SQRT_2,
            _ => 0.0,
        };
        // float16 storage and int8 quantization are not used by exact search
        // over the originals, but the originals are float16.
        assert!((dense - expected).abs() < 0.01, "{point:?}");
        assert!(
            point.score < 0.1,
            "the fused score is rank-based: {point:?}"
        );
    }
    // A dense search reports the same score twice, and the hybrid dense
    // score equals it for every point: both are the cosine of the stored
    // (float16, normalised) vector against the query, one computed by
    // Qdrant and one by the service from the returned vector.
    let dense = h
        .search(TOKEN_A, Harness::scope(&[NAMESPACE_A]), None)
        .await
        .expect("search");
    assert_eq!(dense.len(), 3);
    assert!(dense.iter().all(|p| p.dense_score == Some(p.score)));
    for point in &points {
        let reference = dense
            .iter()
            .find(|p| p.id == point.id)
            .unwrap_or_else(|| panic!("{} not in the dense search", point.document_key));
        let delta = (point.dense_score.expect("dense") - reference.score).abs();
        assert!(delta < 1e-3, "{}: {delta} off", point.document_key);
    }
}

#[tokio::test]
async fn a_hybrid_search_that_skips_the_dense_score_ranks_the_same_without_it() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.upsert(
        TOKEN_A,
        0,
        Harness::namespace(NAMESPACE_A),
        vec![
            Harness::point("near", "nothing in common", [1.0, 0.0, 0.0, 0.0]),
            Harness::point("half", "nothing either", [1.0, 1.0, 0.0, 0.0]),
            Harness::point("far", "zebra quartz", [0.0, 0.0, 1.0, 0.0]),
        ],
    )
    .await
    .expect("upsert");
    let ask = |skip_dense_score: bool| {
        let request = pb::HybridSearchRequest {
            scope: Some(Harness::scope(&[NAMESPACE_A])),
            space: Some(h.space()),
            vector: vec![1.0, 0.0, 0.0, 0.0],
            text: "zebra".to_owned(),
            limit: 10,
            skip_dense_score,
            ..pb::HybridSearchRequest::default()
        };
        let mut worker = h.worker.clone();
        async move {
            worker
                .hybrid_search(with_token(TOKEN_A, request))
                .await
                .expect("hybrid")
                .into_inner()
                .points
        }
    };
    let with = ask(false).await;
    let without = ask(true).await;
    assert_eq!(with.len(), 3);
    assert!(with.iter().all(|point| point.dense_score.is_some()));
    assert!(without.iter().all(|point| point.dense_score.is_none()));
    let ranking = |points: &[pb::ScoredPoint]| {
        points
            .iter()
            .map(|point| (point.id.clone(), point.score))
            .collect::<Vec<_>>()
    };
    assert_eq!(ranking(&with), ranking(&without));
}

#[tokio::test]
async fn a_point_with_a_numeric_id_gets_its_hybrid_dense_score() {
    // Points the service writes have UUID ids, but Qdrant also allows
    // integer ids and the facade must not depend on the id's form: the
    // dense score comes from the point's own vector, not from a second
    // query by id.
    let url = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.upsert(
        TOKEN_A,
        0,
        Harness::namespace(NAMESPACE_A),
        vec![Harness::point(
            "written",
            "ordinary words",
            [1.0, 0.0, 0.0, 0.0],
        )],
    )
    .await
    .expect("upsert");
    let qdrant = raw_qdrant(&url);
    let collection = format!("emb_{}_{DIMENSION}", h.slug);
    let mut payload = qdrant_client::Payload::new();
    payload.insert("project_guid", guid(PROJECT_A));
    payload.insert("source", "toolkit_index");
    payload.insert("namespace_id", NAMESPACE_A);
    payload.insert("document_key", "numeric");
    payload.insert("document_version", "1");
    payload.insert("parent_id", "");
    payload.insert("chunk_id", "0");
    payload.insert("chunk_type", "text");
    payload.insert(
        "acl",
        qdrant_client::qdrant::Value::from(serde_json::json!(["group:all"])),
    );
    payload.insert("text", "zebra quartz");
    payload.insert(
        "metadata",
        qdrant_client::qdrant::Value::from(serde_json::json!({})),
    );
    let vectors = qdrant_client::qdrant::NamedVectors::default()
        .add_vector(
            "dense",
            qdrant_client::qdrant::Vector::new_dense(vec![1.0, 1.0, 0.0, 0.0]),
        )
        .add_vector(
            "bm25",
            qdrant_client::qdrant::Document::new("zebra quartz", "qdrant/bm25"),
        );
    qdrant
        .upsert_points(
            qdrant_client::qdrant::UpsertPointsBuilder::new(
                &collection,
                vec![qdrant_client::qdrant::PointStruct::new(
                    7_u64, vectors, payload,
                )],
            )
            .wait(true),
        )
        .await
        .expect("raw upsert");
    let points = h
        .worker
        .hybrid_search(with_token(
            TOKEN_A,
            pb::HybridSearchRequest {
                scope: Some(Harness::scope(&[NAMESPACE_A])),
                space: Some(h.space()),
                vector: vec![1.0, 0.0, 0.0, 0.0],
                text: "zebra".to_owned(),
                limit: 10,
                ..pb::HybridSearchRequest::default()
            },
        ))
        .await
        .expect("hybrid")
        .into_inner()
        .points;
    assert_eq!(points.len(), 2, "{points:?}");
    let numeric = points
        .iter()
        .find(|p| p.document_key == "numeric")
        .expect("the numeric-id point");
    assert_eq!(numeric.id, "7");
    let dense = numeric.dense_score.expect("dense score");
    assert!(
        (dense - std::f32::consts::FRAC_1_SQRT_2).abs() < 0.01,
        "{numeric:?}"
    );
    let written = points
        .iter()
        .find(|p| p.document_key == "written")
        .expect("the written point");
    assert!((written.dense_score.expect("dense") - 1.0).abs() < 0.01);
}

// ── the forged project field ────────────────────────────────────────────────

#[tokio::test]
async fn a_forged_project_field_is_refused() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed().await;
    let before = h.truth(PROJECT_B).await;

    let forged = pb::Scope {
        project_id: guid(PROJECT_B),
        ..Harness::scope(&[NAMESPACE_B])
    };
    let status = h
        .search(TOKEN_A, forged.clone(), None)
        .await
        .expect_err("search");
    assert_eq!(status.code(), Code::PermissionDenied);

    let status = h
        .worker
        .count(with_token(
            TOKEN_A,
            pb::CountRequest {
                scope: Some(forged),
                space: None,
                filter: None,
            },
        ))
        .await
        .expect_err("count");
    assert_eq!(status.code(), Code::PermissionDenied);

    let status = h
        .worker
        .list_indexes(with_token(
            TOKEN_A,
            pb::ListIndexesRequest {
                project_id: guid(PROJECT_B),
                source: 0,
            },
        ))
        .await
        .expect_err("list");
    assert_eq!(status.code(), Code::PermissionDenied);

    let status = h
        .upsert(
            TOKEN_A,
            PROJECT_B,
            Harness::namespace(NAMESPACE_B),
            vec![Harness::point(
                "b-doc-1",
                "overwritten",
                [0.0, 0.0, 1.0, 0.0],
            )],
        )
        .await
        .expect_err("upsert");
    assert_eq!(status.code(), Code::PermissionDenied);

    let status = h
        .worker
        .delete(with_token(
            TOKEN_A,
            pb::DeleteRequest {
                project_id: guid(PROJECT_B),
                space: None,
                namespace: Some(Harness::namespace(NAMESPACE_B)),
                selector: Some(pb::delete_request::Selector::WholeNamespace(
                    pb::WholeNamespace {},
                )),
            },
        ))
        .await
        .expect_err("delete");
    assert_eq!(status.code(), Code::PermissionDenied);

    // The metadata cannot carry a project either: it stays metadata.
    h.upsert(
        TOKEN_A,
        0,
        Harness::namespace(NAMESPACE_B),
        vec![pb::Point {
            metadata_json: format!("{{\"project_id\":\"{}\"}}", guid(PROJECT_B)),
            ..Harness::point("forged", "alpha forged", [0.0, 0.0, 0.0, 1.0])
        }],
    )
    .await
    .expect("own upsert");
    assert_eq!(h.truth(PROJECT_B).await, before);
    assert_eq!(h.truth(PROJECT_A).await, 3);
}

// ── updates and deletes ─────────────────────────────────────────────────────

/// Point ids carry the chunk type for every type, and are never recomputed to
/// find existing points: a document is replaced by a delete on its key and a
/// fresh upsert, an unchanged one is left alone. Points under a different id
/// rule coexist with new ones.
#[tokio::test(flavor = "multi_thread")]
async fn chunks_of_one_passage_are_separate_points_and_replacement_is_by_filter() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    let typed = |key: &str, chunk_type: &str| {
        let mut point = Harness::point(key, chunk_type, [1.0, 0.0, 0.0, 0.0]);
        chunk_type.clone_into(&mut point.chunk_type);
        point.chunk_id = "3".to_owned();
        point
    };
    // The collection exists once something is written to it.
    h.seed().await;
    let before = h.truth(PROJECT_A).await;
    h.upsert(
        TOKEN_A,
        0,
        Harness::namespace(NAMESPACE_A),
        vec![
            typed("p-doc", "document"),
            typed("p-doc", "title"),
            typed("p-doc", "summary"),
            typed("p-doc", "anything-else"),
            typed("p-other", "document"),
        ],
    )
    .await
    .expect("upsert");
    assert_eq!(
        h.truth(PROJECT_A).await,
        before + 5,
        "five chunks, five points"
    );

    // Replace p-doc: delete by filter, upsert fewer chunks. p-other is not
    // rewritten and stays.
    h.worker
        .delete(with_token(
            TOKEN_A,
            pb::DeleteRequest {
                project_id: String::new(),
                space: None,
                namespace: Some(Harness::namespace(NAMESPACE_A)),
                selector: Some(pb::delete_request::Selector::Documents(pb::DocumentKeys {
                    document_keys: vec!["p-doc".to_owned()],
                })),
            },
        ))
        .await
        .expect("delete");
    assert_eq!(h.truth(PROJECT_A).await, before + 1);
    h.upsert(
        TOKEN_A,
        0,
        Harness::namespace(NAMESPACE_A),
        vec![typed("p-doc", "document"), typed("p-doc", "title")],
    )
    .await
    .expect("upsert");
    assert_eq!(h.truth(PROJECT_A).await, before + 3);
}

#[tokio::test]
async fn a_token_cannot_update_or_delete_another_projects_points() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed().await;
    let b_texts = h.texts_of_b().await;
    assert_eq!(b_texts.len(), 4);

    // An upsert with B's namespace and B's document keys writes A's own
    // points; B's are not overwritten.
    h.upsert(
        TOKEN_A,
        0,
        Harness::namespace(NAMESPACE_B),
        vec![Harness::point(
            "b-doc-1",
            "alpha overwrite",
            [0.0, 0.0, 1.0, 0.0],
        )],
    )
    .await
    .expect("upsert");
    assert_eq!(h.texts_of_b().await, b_texts);

    // Every delete selector, aimed at B's namespace and keys.
    let selectors = [
        pb::delete_request::Selector::WholeNamespace(pb::WholeNamespace {}),
        pb::delete_request::Selector::Documents(pb::DocumentKeys {
            document_keys: vec!["b-doc-1".to_owned(), "a-doc-1".to_owned()],
        }),
        pb::delete_request::Selector::Generations(pb::Generations {
            generations: vec!["g1".to_owned()],
        }),
        pb::delete_request::Selector::GenerationsExcept(pb::GenerationsExcept {
            keep: "nothing".to_owned(),
        }),
    ];
    for namespace in [NAMESPACE_B, NAMESPACE_A] {
        for selector in selectors.clone() {
            h.worker
                .delete(with_token(
                    TOKEN_A,
                    pb::DeleteRequest {
                        project_id: String::new(),
                        space: None,
                        namespace: Some(Harness::namespace(namespace)),
                        selector: Some(selector),
                    },
                ))
                .await
                .expect("own-scope delete");
        }
    }
    assert_eq!(h.texts_of_b().await, b_texts);
    assert_eq!(h.truth(PROJECT_A).await, 0, "A's own points are gone");

    // DropProject is for administrators only.
    let status = h
        .worker
        .drop_project(with_token(
            TOKEN_A,
            pb::DropProjectRequest {
                project_id: guid(PROJECT_B),
            },
        ))
        .await
        .expect_err("drop");
    assert_eq!(status.code(), Code::PermissionDenied);
    assert_eq!(h.truth(PROJECT_B).await, 4);
}

// ── tokens ──────────────────────────────────────────────────────────────────

#[tokio::test]
async fn missing_expired_and_unknown_tokens_are_refused() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    let scope = Harness::scope(&[NAMESPACE_A]);

    // A replayed token past its expiry: admitted, cached, then refused.
    h.search(TOKEN_SHORT, scope.clone(), None)
        .await
        .expect("fresh");
    tokio::time::sleep(Duration::from_millis(3200)).await;
    let status = h
        .search(TOKEN_SHORT, scope.clone(), None)
        .await
        .expect_err("replayed");
    assert_eq!(status.code(), Code::Unauthenticated);

    h.seed().await;

    // No token from a non-administrator certificate: every RPC refused.
    let status = h
        .worker
        .search(pb::SearchRequest {
            scope: Some(scope.clone()),
            space: Some(h.space()),
            vector: vec![1.0, 0.0, 0.0, 0.0],
            limit: 10,
            ..pb::SearchRequest::default()
        })
        .await
        .expect_err("search");
    assert_eq!(status.code(), Code::Unauthenticated);
    let status = h
        .worker
        .count(pb::CountRequest {
            scope: Some(pb::Scope {
                project_id: guid(PROJECT_B),
                ..scope.clone()
            }),
            ..pb::CountRequest::default()
        })
        .await
        .expect_err("count");
    assert_eq!(status.code(), Code::Unauthenticated);
    let status = h
        .worker
        .drop_project(pb::DropProjectRequest {
            project_id: guid(PROJECT_B),
        })
        .await
        .expect_err("drop");
    assert_eq!(status.code(), Code::Unauthenticated);
    let status = h
        .worker
        .upsert(tokio_stream::iter(Vec::<pb::UpsertRequest>::new()))
        .await
        .expect_err("upsert");
    assert_eq!(status.code(), Code::Unauthenticated);

    for token in [TOKEN_EXPIRED, "unknown-token"] {
        let status = h.search(token, scope.clone(), None).await.expect_err(token);
        assert_eq!(status.code(), Code::Unauthenticated, "{token}");
    }
}

#[tokio::test]
async fn an_administrator_names_the_project_and_cannot_search() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed().await;

    // An administrator must name the project.
    let status = h
        .admin
        .drop_project(pb::DropProjectRequest {
            project_id: String::new(),
        })
        .await
        .expect_err("unnamed");
    assert_eq!(status.code(), Code::InvalidArgument);

    // It cannot search or write.
    let status = h
        .admin
        .search(pb::SearchRequest {
            scope: Some(pb::Scope {
                project_id: guid(PROJECT_A),
                ..Harness::scope(&[NAMESPACE_A])
            }),
            space: Some(h.space()),
            vector: vec![1.0, 0.0, 0.0, 0.0],
            limit: 10,
            ..pb::SearchRequest::default()
        })
        .await
        .expect_err("search");
    assert_eq!(status.code(), Code::PermissionDenied);

    let counted = h
        .admin
        .count(pb::CountRequest {
            scope: Some(pb::Scope {
                project_id: guid(PROJECT_B),
                ..Harness::scope(&[])
            }),
            space: Some(h.space()),
            filter: None,
        })
        .await
        .expect("count")
        .into_inner()
        .count;
    assert_eq!(counted, 4);

    // DropProject removes the named project only.
    h.admin
        .drop_project(pb::DropProjectRequest {
            project_id: guid(PROJECT_A),
        })
        .await
        .expect("drop");
    assert_eq!(h.truth(PROJECT_A).await, 0);
    assert_eq!(h.truth(PROJECT_B).await, 4);
}

/// elitea-main's two deletions (ADR-0031 decision 4), as its vectorclient
/// sends them: a whole-namespace `Delete` of one toolkit index for the named
/// project (no space: every collection), and `DropProject`. Both are
/// idempotent — a namespace that holds nothing, a repeat, a project never
/// written — and a delete under one project never touches another project's
/// points in the SAME namespace id (the sweeper's tombstone names both).
#[tokio::test]
async fn an_administrator_deletes_a_namespace_and_a_project_idempotently() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed().await;
    // A holds 2 points in NAMESPACE_A; B holds 2 in NAMESPACE_B and 2 in
    // NAMESPACE_A (its own, under the same namespace id).
    assert_eq!(h.truth(PROJECT_A).await, 2);
    assert_eq!(h.truth(PROJECT_B).await, 4);

    let whole = |project_id: i64, namespace: &str| pb::DeleteRequest {
        project_id: wire_project(project_id),
        space: None,
        namespace: Some(Harness::namespace(namespace)),
        selector: Some(pb::delete_request::Selector::WholeNamespace(
            pb::WholeNamespace {},
        )),
    };

    // An administrator must name the project on Delete too.
    let status = h
        .admin
        .delete(whole(0, NAMESPACE_A))
        .await
        .expect_err("unnamed");
    assert_eq!(status.code(), Code::InvalidArgument);

    // A's index namespace goes; B's points under the same namespace id stay.
    let deleted = h
        .admin
        .delete(whole(PROJECT_A, NAMESPACE_A))
        .await
        .expect("delete")
        .into_inner();
    assert!(deleted.collections >= 1, "{deleted:?}");
    assert_eq!(h.truth(PROJECT_A).await, 0);
    assert_eq!(h.truth(PROJECT_B).await, 4);

    // Repeating it, and deleting a namespace that was never written, are
    // clean successes: the sweeper replays a tombstone it is not sure of.
    h.admin
        .delete(whole(PROJECT_A, NAMESPACE_A))
        .await
        .expect("repeat");
    h.admin
        .delete(whole(PROJECT_A, "7c9e6679-7425-40de-944b-e07fc1f90ae7"))
        .await
        .expect("unknown namespace");
    assert_eq!(h.truth(PROJECT_B).await, 4);

    // DropProject on a project that was never written is a clean success and
    // touches nobody; on B it removes every namespace of B.
    h.admin
        .drop_project(pb::DropProjectRequest {
            project_id: guid(999_999),
        })
        .await
        .expect("unknown project");
    assert_eq!(h.truth(PROJECT_B).await, 4);
    h.admin
        .drop_project(pb::DropProjectRequest {
            project_id: guid(PROJECT_B),
        })
        .await
        .expect("drop b");
    assert_eq!(h.truth(PROJECT_B).await, 0);
    h.admin
        .drop_project(pb::DropProjectRequest {
            project_id: guid(PROJECT_B),
        })
        .await
        .expect("repeat drop");
}

// ── shape ───────────────────────────────────────────────────────────────────

#[tokio::test]
async fn a_query_vector_of_another_dimension_is_refused() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed().await;
    let status = h
        .worker
        .search(with_token(
            TOKEN_A,
            pb::SearchRequest {
                scope: Some(Harness::scope(&[NAMESPACE_A])),
                space: Some(h.space()),
                vector: vec![1.0, 0.0, 0.0],
                limit: 10,
                ..pb::SearchRequest::default()
            },
        ))
        .await
        .expect_err("dimension");
    assert_eq!(status.code(), Code::InvalidArgument);
    let status = h
        .upsert(
            TOKEN_A,
            0,
            Harness::namespace(NAMESPACE_A),
            vec![pb::Point {
                vector: vec![1.0; 5],
                ..Harness::point("x", "x", [1.0, 0.0, 0.0, 0.0])
            }],
        )
        .await
        .expect_err("dimension");
    assert_eq!(status.code(), Code::InvalidArgument);
}

#[tokio::test]
async fn generations_publish_atomically_and_clean_up_lazily() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    for generation in ["g1", "g2"] {
        h.upsert(
            TOKEN_A,
            0,
            pb::Namespace {
                generation: generation.to_owned(),
                ..Harness::namespace(NAMESPACE_A)
            },
            vec![Harness::point("doc", generation, [1.0, 0.0, 0.0, 0.0])],
        )
        .await
        .expect("upsert");
    }
    // An incremental update written without a generation, before the
    // clean-up: it belongs to no build and the clean-up must keep it.
    h.upsert(
        TOKEN_A,
        0,
        Harness::namespace(NAMESPACE_A),
        vec![Harness::point("incremental", "plain", [1.0, 0.0, 0.0, 0.0])],
    )
    .await
    .expect("upsert");
    let read = |generation: &str| pb::Scope {
        generation: generation.to_owned(),
        ..Harness::scope(&[NAMESPACE_A])
    };
    let g1 = h.search(TOKEN_A, read("g1"), None).await.expect("g1");
    assert_eq!(g1.len(), 1);
    assert_eq!(g1[0].text, "g1");
    assert_eq!(h.truth(PROJECT_A).await, 3);
    h.worker
        .delete(with_token(
            TOKEN_A,
            pb::DeleteRequest {
                project_id: String::new(),
                space: Some(h.space()),
                namespace: Some(Harness::namespace(NAMESPACE_A)),
                selector: Some(pb::delete_request::Selector::GenerationsExcept(
                    pb::GenerationsExcept {
                        keep: "g2".to_owned(),
                    },
                )),
            },
        ))
        .await
        .expect("cleanup");
    assert_eq!(h.search(TOKEN_A, read("g1"), None).await.expect("g1"), []);
    assert_eq!(
        h.search(TOKEN_A, read("g2"), None).await.expect("g2").len(),
        1
    );
    // The unversioned point survived: the toolkit scope (active generation
    // g2 plus unversioned points) reads both, and the collection holds
    // exactly those two.
    let published = pb::Scope {
        active_generations: vec![pb::ActiveGeneration {
            namespace_id: NAMESPACE_A.to_owned(),
            generation: "g2".to_owned(),
        }],
        ..Harness::scope(&[NAMESPACE_A])
    };
    let mut texts: Vec<String> = h
        .search(TOKEN_A, published, None)
        .await
        .expect("published")
        .into_iter()
        .map(|p| p.text)
        .collect();
    texts.sort();
    assert_eq!(texts, ["g2", "plain"]);
    assert_eq!(h.truth(PROJECT_A).await, 2, "g1 alone was removed");
}

// ── sources ─────────────────────────────────────────────────────────────────

fn wiki_namespace(namespace_id: &str) -> pb::Namespace {
    pb::Namespace {
        source: pb::Source::Deepwiki as i32,
        ..Harness::namespace(namespace_id)
    }
}

fn wiki_scope(namespaces: &[&str]) -> pb::Scope {
    pb::Scope {
        source: pb::Source::Deepwiki as i32,
        ..Harness::scope(namespaces)
    }
}

impl Harness {
    /// The points of `project` and `source`, read from Qdrant directly.
    async fn truth_of(&self, project: i64, source: &str) -> u64 {
        let filter = qdrant_client::qdrant::Filter::must([
            qdrant_client::qdrant::Condition::matches("project_guid", guid(project)),
            qdrant_client::qdrant::Condition::matches("source", source.to_owned()),
        ]);
        self.qdrant
            .count(
                qdrant_client::qdrant::CountPointsBuilder::new(format!(
                    "emb_{}_{DIMENSION}",
                    self.slug
                ))
                .filter(filter)
                .exact(true),
            )
            .await
            .expect("count")
            .result
            .map_or(0, |result| result.count)
    }

    /// Project A's worker writes a toolkit index and A's `DeepWiki` engine
    /// writes a wiki, under the SAME namespace id.
    async fn seed_both_sources(&mut self) {
        let points = || {
            vec![
                Self::point("doc-1", "alpha shared secret", [1.0, 0.0, 0.0, 0.0]),
                Self::point("doc-2", "alpha other words", [0.0, 1.0, 0.0, 0.0]),
            ]
        };
        self.upsert(TOKEN_A, 0, Self::namespace(NAMESPACE_A), points())
            .await
            .expect("toolkit index upsert");
        self.upsert(TOKEN_A_WIKI, 0, wiki_namespace(NAMESPACE_A), points())
            .await
            .expect("wiki upsert");
        assert_eq!(self.truth_of(PROJECT_A, "toolkit_index").await, 2);
        assert_eq!(self.truth_of(PROJECT_A, "deepwiki").await, 2);
    }

    /// Every way `token` can name `namespace`'s source is refused with
    /// `PERMISSION_DENIED`: write, search, hybrid search, count, delete and
    /// listing that one source.
    async fn assert_source_refused(
        &mut self,
        token: &str,
        namespace: pb::Namespace,
        scope: pb::Scope,
    ) {
        let mut statuses = vec![
            (
                "upsert",
                self.upsert(
                    token,
                    0,
                    namespace.clone(),
                    vec![Self::point("doc-1", "overwrite", [0.0, 0.0, 1.0, 0.0])],
                )
                .await
                .expect_err("upsert"),
            ),
            (
                "search",
                self.search(token, scope.clone(), None)
                    .await
                    .expect_err("search"),
            ),
        ];
        statuses.push((
            "hybrid",
            self.worker
                .hybrid_search(with_token(
                    token,
                    pb::HybridSearchRequest {
                        scope: Some(scope.clone()),
                        space: Some(self.space()),
                        vector: vec![1.0, 0.0, 0.0, 0.0],
                        text: "alpha".to_owned(),
                        limit: 10,
                        ..pb::HybridSearchRequest::default()
                    },
                ))
                .await
                .expect_err("hybrid"),
        ));
        statuses.push((
            "count",
            self.worker
                .count(with_token(
                    token,
                    pb::CountRequest {
                        scope: Some(scope.clone()),
                        ..pb::CountRequest::default()
                    },
                ))
                .await
                .expect_err("count"),
        ));
        statuses.push((
            "delete",
            self.worker
                .delete(with_token(
                    token,
                    pb::DeleteRequest {
                        project_id: String::new(),
                        space: None,
                        namespace: Some(namespace.clone()),
                        selector: Some(pb::delete_request::Selector::WholeNamespace(
                            pb::WholeNamespace {},
                        )),
                    },
                ))
                .await
                .expect_err("delete"),
        ));
        statuses.push((
            "list",
            self.worker
                .list_indexes(with_token(
                    token,
                    pb::ListIndexesRequest {
                        project_id: String::new(),
                        source: namespace.source,
                    },
                ))
                .await
                .expect_err("list"),
        ));
        for (operation, status) in statuses {
            assert_eq!(status.code(), Code::PermissionDenied, "{operation}");
        }
    }

    /// The sources `token` sees listed in this test's collection.
    async fn listed_sources(&mut self, token: &str) -> Vec<i32> {
        let indexes = self
            .worker
            .list_indexes(with_token(token, pb::ListIndexesRequest::default()))
            .await
            .expect("list")
            .into_inner()
            .indexes;
        let suffix = format!("{}_{DIMENSION}", self.slug);
        indexes
            .into_iter()
            .filter(|index| index.collection.ends_with(&suffix))
            .map(|index| index.source)
            .collect()
    }
}

#[tokio::test]
async fn a_worker_token_cannot_touch_deepwiki_points() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed_both_sources().await;

    // Same project, same namespace id: only the source differs.
    h.assert_source_refused(
        TOKEN_A,
        wiki_namespace(NAMESPACE_A),
        wiki_scope(&[NAMESPACE_A]),
    )
    .await;
    assert_eq!(h.truth_of(PROJECT_A, "deepwiki").await, 2);

    // Its own source still works, and lists no wiki.
    let points = h
        .search(TOKEN_A, Harness::scope(&[NAMESPACE_A]), None)
        .await
        .expect("own source");
    assert_eq!(points.len(), 2);
    assert!(
        points
            .iter()
            .all(|point| point.source == pb::Source::ToolkitIndex as i32)
    );
    assert_eq!(
        h.listed_sources(TOKEN_A).await,
        vec![pb::Source::ToolkitIndex as i32]
    );
}

#[tokio::test]
async fn a_callback_token_cannot_touch_toolkit_index_points() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed_both_sources().await;

    h.assert_source_refused(
        TOKEN_A_WIKI,
        Harness::namespace(NAMESPACE_A),
        Harness::scope(&[NAMESPACE_A]),
    )
    .await;
    assert_eq!(h.truth_of(PROJECT_A, "toolkit_index").await, 2);

    let points = h
        .search(TOKEN_A_WIKI, wiki_scope(&[NAMESPACE_A]), None)
        .await
        .expect("own source");
    assert_eq!(points.len(), 2);
    assert!(
        points
            .iter()
            .all(|point| point.source == pb::Source::Deepwiki as i32)
    );
    assert_eq!(
        h.listed_sources(TOKEN_A_WIKI).await,
        vec![pb::Source::Deepwiki as i32]
    );
}

fn agent_memory_namespace(namespace_id: &str) -> pb::Namespace {
    pb::Namespace {
        source: pb::Source::AgentMemory as i32,
        ..Harness::namespace(namespace_id)
    }
}

fn agent_memory_scope(namespaces: &[&str]) -> pb::Scope {
    pb::Scope {
        source: pb::Source::AgentMemory as i32,
        ..Harness::scope(namespaces)
    }
}

/// Issue 1657: an agent's memory is an ordinary shared-family source. A token
/// for project A and `agent_memory` writes and reads only that, never project
/// B's points and never another source's; no other token reaches it; and it
/// is not an index, so listing never shows it.
#[tokio::test]
#[allow(clippy::too_many_lines)] // One scenario, every RPC in turn.
async fn an_agent_memory_token_reaches_only_its_own_project_and_source() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed_both_sources().await;

    let points = |prefix: &str| {
        vec![
            Harness::point(
                &format!("{prefix}1"),
                "the deploy runs on friday",
                [1.0, 0.0, 0.0, 0.0],
            ),
            Harness::point(
                &format!("{prefix}2"),
                "release day is the last weekday",
                [0.0, 1.0, 0.0, 0.0],
            ),
        ]
    };
    let written = h
        .upsert(
            TOKEN_A_AGENT,
            0,
            agent_memory_namespace(NAMESPACE_A),
            points("a-"),
        )
        .await
        .expect("agent memory upsert (project A)");
    assert_eq!(written.upserted, 2);
    assert_eq!(written.collection, h.shared_collection());
    h.upsert(
        TOKEN_B_AGENT,
        0,
        agent_memory_namespace(NAMESPACE_A),
        points("b-"),
    )
    .await
    .expect("agent memory upsert (project B, same namespace id)");
    assert_eq!(h.truth_of(PROJECT_A, "agent_memory").await, 2);
    assert_eq!(h.truth_of(PROJECT_B, "agent_memory").await, 2);

    // Project A's token reads project A's points only, in its own source.
    let found = h
        .search(TOKEN_A_AGENT, agent_memory_scope(&[NAMESPACE_A]), None)
        .await
        .expect("own source and project");
    assert_eq!(found.len(), 2);
    only_project(&found, PROJECT_A);
    assert!(
        found
            .iter()
            .all(|point| point.source == pb::Source::AgentMemory as i32)
    );

    // A forged project is refused, as for every token.
    let forged = h
        .upsert(
            TOKEN_A_AGENT,
            PROJECT_B,
            agent_memory_namespace(NAMESPACE_A),
            points("x-"),
        )
        .await
        .expect_err("a forged project");
    assert_eq!(forged.code(), tonic::Code::PermissionDenied);
    assert_eq!(h.truth_of(PROJECT_B, "agent_memory").await, 2);

    // The token cannot name another source: the toolkit index and DeepWiki
    // points of the same project and namespace stay untouched.
    h.assert_source_refused(
        TOKEN_A_AGENT,
        Harness::namespace(NAMESPACE_A),
        Harness::scope(&[NAMESPACE_A]),
    )
    .await;
    h.assert_source_refused(
        TOKEN_A_AGENT,
        wiki_namespace(NAMESPACE_A),
        wiki_scope(&[NAMESPACE_A]),
    )
    .await;
    assert_eq!(h.truth_of(PROJECT_A, "toolkit_index").await, 2);
    assert_eq!(h.truth_of(PROJECT_A, "deepwiki").await, 2);

    // No other token reaches the source: a worker claim, a wiki callback and an
    // Inventory callback of the same project are all refused.
    for token in [TOKEN_A, TOKEN_A_WIKI, TOKEN_A_INV] {
        h.assert_source_refused(
            token,
            agent_memory_namespace(NAMESPACE_A),
            agent_memory_scope(&[NAMESPACE_A]),
        )
        .await;
    }
    assert_eq!(h.truth_of(PROJECT_A, "agent_memory").await, 2);

    // It is not an index: the token's listing shows nothing of it, and a
    // listing that names it is refused for a token that lacks it.
    assert_eq!(h.listed_sources(TOKEN_A_AGENT).await, [] as [i32; 0]);
    assert!(
        !h.listed_sources(TOKEN_A)
            .await
            .contains(&(pb::Source::AgentMemory as i32))
    );

    // The administrator removes one entry's document, then the namespace, in
    // every collection (removal needs no token).
    h.admin
        .delete(pb::DeleteRequest {
            project_id: guid(PROJECT_A),
            namespace: Some(agent_memory_namespace(NAMESPACE_A)),
            selector: Some(pb::delete_request::Selector::Documents(pb::DocumentKeys {
                document_keys: vec!["a-1".to_owned()],
            })),
            ..pb::DeleteRequest::default()
        })
        .await
        .expect("administrator deletes a document");
    assert_eq!(h.truth_of(PROJECT_A, "agent_memory").await, 1);
    assert_eq!(h.truth_of(PROJECT_B, "agent_memory").await, 2);
    h.admin
        .delete(pb::DeleteRequest {
            project_id: guid(PROJECT_A),
            namespace: Some(agent_memory_namespace(NAMESPACE_A)),
            selector: Some(pb::delete_request::Selector::WholeNamespace(
                pb::WholeNamespace {},
            )),
            ..pb::DeleteRequest::default()
        })
        .await
        .expect("administrator deletes the namespace");
    assert_eq!(h.truth_of(PROJECT_A, "agent_memory").await, 0);
    assert_eq!(h.truth_of(PROJECT_A, "toolkit_index").await, 2);
}

// ── revocation ──────────────────────────────────────────────────────────────

/// elitea-main's introspection over live claims: a token is active until its
/// execution settles.
struct LiveClaims(std::sync::Mutex<HashMap<String, TokenGrant>>);

#[async_trait]
impl Introspector for LiveClaims {
    async fn introspect(&self, token: &str) -> Result<Option<TokenGrant>, IntrospectError> {
        Ok(self.0.lock().expect("claims").get(token).cloned())
    }
}

#[tokio::test]
async fn a_token_for_a_settled_execution_is_refused() {
    const TOKEN_CLAIM: &str = "token-claim";
    let _ = require_qdrant!();
    let start = unix_now();
    let claims = Arc::new(LiveClaims(std::sync::Mutex::new(HashMap::from([(
        TOKEN_CLAIM.to_owned(),
        grant(PROJECT_A, start + 3600),
    )]))));
    let now = Arc::new(AtomicI64::new(start));
    let clock = {
        let now = Arc::clone(&now);
        Arc::new(move || now.load(Ordering::SeqCst))
    };
    let policy = CachePolicy::default();
    let introspector = Arc::new(CachingIntrospector::new(
        Arc::clone(&claims) as Arc<dyn Introspector>,
        policy,
        clock,
    ));
    let mut h = harness_with(move || introspector as Arc<dyn Introspector>)
        .await
        .expect("harness");

    h.upsert(
        TOKEN_CLAIM,
        0,
        Harness::namespace(NAMESPACE_A),
        vec![Harness::point(
            "doc-1",
            "alpha shared secret",
            [1.0, 0.0, 0.0, 0.0],
        )],
    )
    .await
    .expect("live claim writes");
    assert_eq!(h.truth(PROJECT_A).await, 1);

    // The execution settles: elitea-main now answers the token inactive. The
    // token is still an hour from its expiry, so only the worker-claim cache
    // cap stands between the settle and the refusal.
    claims.0.lock().expect("claims").remove(TOKEN_CLAIM);
    now.fetch_add(policy.worker_claim_max_ttl_seconds, Ordering::SeqCst);

    let status = h
        .upsert(
            TOKEN_CLAIM,
            0,
            Harness::namespace(NAMESPACE_A),
            vec![Harness::point("doc-2", "late write", [0.0, 1.0, 0.0, 0.0])],
        )
        .await
        .expect_err("settled upsert");
    assert_eq!(status.code(), Code::Unauthenticated);
    let status = h
        .search(TOKEN_CLAIM, Harness::scope(&[NAMESPACE_A]), None)
        .await
        .expect_err("settled search");
    assert_eq!(status.code(), Code::Unauthenticated);
    let status = h
        .worker
        .delete(with_token(
            TOKEN_CLAIM,
            pb::DeleteRequest {
                project_id: String::new(),
                space: None,
                namespace: Some(Harness::namespace(NAMESPACE_A)),
                selector: Some(pb::delete_request::Selector::WholeNamespace(
                    pb::WholeNamespace {},
                )),
            },
        ))
        .await
        .expect_err("settled delete");
    assert_eq!(status.code(), Code::Unauthenticated);
    assert_eq!(h.truth(PROJECT_A).await, 1, "nothing written or deleted");
}

// ── elitea-main unreachable ─────────────────────────────────────────────────

#[tokio::test]
async fn an_unreachable_introspection_service_fails_closed() {
    let url = require_qdrant!();
    let pki = pki();
    // Nothing listens on this port.
    let dead = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("bind");
    let dead_address = dead.local_addr().expect("address");
    drop(dead);
    let channel = Channel::from_shared(format!("https://{dead_address}"))
        .expect("endpoint")
        .tls_config(
            ClientTlsConfig::new()
                .ca_certificate(Certificate::from_pem(&pki.ca_pem))
                .identity(Identity::from_pem(&pki.worker.0, &pki.worker.1))
                .domain_name("localhost"),
        )
        .expect("tls")
        .connect_lazy();
    let introspector = Arc::new(GrpcIntrospector::new(channel, Duration::from_millis(500)));
    let address = serve(&url, introspector, &pki).await;
    let mut worker = client(address, &pki, &pki.worker).await;
    let status = worker
        .list_indexes(with_token(TOKEN_A, pb::ListIndexesRequest::default()))
        .await
        .expect_err("refused");
    assert_eq!(status.code(), Code::Unavailable);
}

// ── review round 1: indexes, space limits, mid-stream revocation ───────────

/// Every Qdrant client of this suite, the service's included. The client's
/// default request timeout is 5 s, and a shared CI runner's Qdrant, holding
/// every earlier test's on-disk collections, has stalled a collection and
/// index creation past it (one test took 18 s where its neighbours took under
/// one). The timeout then reached the caller as UNAVAILABLE. The suite proves
/// isolation, not latency, so it allows a stall that long.
const QDRANT_TIMEOUT: Duration = Duration::from_secs(60);

fn raw_qdrant(url: &str) -> Qdrant {
    Qdrant::from_url(url)
        .skip_compatibility_check()
        .timeout(QDRANT_TIMEOUT)
        .build()
        .expect("qdrant")
}

/// A collection in the service's layout but with NO payload index, as an
/// older build, or a run that stopped before indexing, leaves it.
async fn bare_collection(qdrant: &Qdrant, slug: &str) -> String {
    use qdrant_client::qdrant::{
        CreateCollectionBuilder, Datatype, Distance, Modifier, SparseVectorParamsBuilder,
        SparseVectorsConfigBuilder, VectorParamsBuilder, VectorsConfigBuilder,
    };
    let name = format!("emb_{slug}_{DIMENSION}");
    let mut vectors = VectorsConfigBuilder::default();
    vectors.add_named_vector_params(
        "dense",
        VectorParamsBuilder::new(u64::from(DIMENSION), Distance::Cosine)
            .datatype(Datatype::Float16),
    );
    let mut sparse = SparseVectorsConfigBuilder::default();
    sparse.add_named_vector_params(
        "bm25",
        SparseVectorParamsBuilder::default().modifier(Modifier::Idf),
    );
    qdrant
        .create_collection(
            CreateCollectionBuilder::new(&name)
                .vectors_config(vectors)
                .sparse_vectors_config(sparse),
        )
        .await
        .expect("bare collection");
    name
}

async fn indexed_fields(qdrant: &Qdrant, collection: &str) -> HashSet<String> {
    qdrant
        .collection_info(collection)
        .await
        .expect("info")
        .result
        .map(|info| info.payload_schema.into_keys().collect())
        .unwrap_or_default()
}

/// The GUID keys of ADR-0068: also made on a collection that exists already.
const GUID_FIELDS: [&str; 2] = ["project_guid", "toolkit_guid"];

const REQUIRED_FIELDS: [&str; 9] = [
    "source",
    "namespace_id",
    "generation",
    "document_key",
    "document_version",
    "parent_id",
    "chunk_type",
    "acl",
    "text",
];

#[tokio::test]
async fn an_existing_collection_without_indexes_gets_them_on_write_and_on_read() {
    let url = require_qdrant!();
    let mut h = harness().await.expect("harness");
    let qdrant = raw_qdrant(&url);

    // Write path: the collection exists, bare.
    let written = bare_collection(&qdrant, &h.slug).await;
    assert!(indexed_fields(&qdrant, &written).await.is_empty());
    h.upsert(
        TOKEN_A,
        0,
        Harness::namespace(NAMESPACE_A),
        vec![Harness::point("doc-1", "alpha", [1.0, 0.0, 0.0, 0.0])],
    )
    .await
    .expect("upsert into a bare collection");
    let fields = indexed_fields(&qdrant, &written).await;
    for field in REQUIRED_FIELDS {
        assert!(fields.contains(field), "{field} is indexed after a write");
    }
    for field in GUID_FIELDS {
        assert!(
            fields.contains(field),
            "{field} is indexed on a collection that existed before"
        );
    }

    // Read path: another bare collection, first touched by a search.
    let read_slug = unique_slug("bare-read");
    let read = bare_collection(&qdrant, &read_slug).await;
    let response = h
        .worker
        .search(with_token(
            TOKEN_A,
            pb::SearchRequest {
                scope: Some(Harness::scope(&[NAMESPACE_A])),
                space: Some(pb::EmbeddingSpace {
                    model_slug: read_slug,
                    dimension: DIMENSION,
                }),
                vector: vec![1.0, 0.0, 0.0, 0.0],
                limit: 10,
                ..pb::SearchRequest::default()
            },
        ))
        .await
        .expect("search a bare collection")
        .into_inner();
    assert_eq!(response.points, []);
    let fields = indexed_fields(&qdrant, &read).await;
    for field in REQUIRED_FIELDS {
        assert!(fields.contains(field), "{field} is indexed after a read");
    }
    for field in GUID_FIELDS {
        assert!(
            fields.contains(field),
            "{field} is indexed on a collection that existed before"
        );
    }
}

#[tokio::test]
async fn the_collection_cap_refuses_a_new_space_but_not_an_existing_one() {
    let url = require_qdrant!();
    let mut h = harness_custom(oracle, |url| {
        let present = owned_collections(url);
        (
            CollectionSettings {
                max_collections: present + 1,
                ..CollectionSettings::default()
            },
            SpaceLimits::default(),
        )
    })
    .await
    .expect("harness");
    let qdrant = raw_qdrant(&url);
    h.upsert(
        TOKEN_A,
        0,
        Harness::namespace(NAMESPACE_A),
        vec![Harness::point("doc-1", "alpha", [1.0, 0.0, 0.0, 0.0])],
    )
    .await
    .expect("the one allowed new space");

    let other = pb::EmbeddingSpace {
        model_slug: unique_slug("over-cap"),
        dimension: DIMENSION,
    };
    let status = h
        .upsert_in(
            TOKEN_A,
            0,
            other.clone(),
            Harness::namespace(NAMESPACE_A),
            vec![Harness::point("doc-1", "alpha", [1.0, 0.0, 0.0, 0.0])],
        )
        .await
        .expect_err("over the cap");
    assert_eq!(status.code(), Code::ResourceExhausted);
    assert!(status.message().contains("ELITEA_VECTOR_MAX_COLLECTIONS"));
    assert!(
        !qdrant
            .collection_exists(format!("emb_{}_{DIMENSION}", other.model_slug))
            .await
            .expect("exists"),
        "nothing was created"
    );
    // The space that exists keeps working.
    h.upsert(
        TOKEN_A,
        0,
        Harness::namespace(NAMESPACE_A),
        vec![Harness::point("doc-2", "alpha", [0.0, 1.0, 0.0, 0.0])],
    )
    .await
    .expect("an existing space is not a new collection");
}

/// The collections the service owns (`emb_*` and `inv_*`) that Qdrant holds
/// now, counted the way the service counts them. `harness_custom`'s closure is synchronous, so this runs the
/// async call on a helper thread.
fn owned_collections(url: &str) -> usize {
    let qdrant = raw_qdrant(url);
    std::thread::spawn(move || {
        tokio::runtime::Builder::new_current_thread()
            .enable_all()
            .build()
            .expect("runtime")
            .block_on(async move {
                qdrant
                    .list_collections()
                    .await
                    .expect("list")
                    .collections
                    .into_iter()
                    .filter(|collection| {
                        elitea_vector::layout::Space::from_collection(&collection.name).is_some()
                    })
                    .count()
            })
    })
    .join()
    .expect("counted")
}

#[tokio::test]
async fn the_space_allowlist_and_dimension_bound_are_checked_before_anything_is_made() {
    let url = require_qdrant!();
    let listed = unique_slug("listed");
    let allowed = elitea_vector::layout::Space::new(&listed, DIMENSION).expect("space");
    let mut h = harness_custom(oracle, move |_| {
        (
            CollectionSettings {
                max_collections: 100_000,
                ..CollectionSettings::default()
            },
            SpaceLimits {
                max_dimension: 4096,
                allowed: Some(HashSet::from([allowed])),
            },
        )
    })
    .await
    .expect("harness");
    let qdrant = raw_qdrant(&url);
    let point = || vec![Harness::point("doc-1", "alpha", [1.0, 0.0, 0.0, 0.0])];

    let status = h
        .upsert(TOKEN_A, 0, Harness::namespace(NAMESPACE_A), point())
        .await
        .expect_err("not on the allowlist");
    assert_eq!(status.code(), Code::PermissionDenied);
    assert!(
        !qdrant
            .collection_exists(format!("emb_{}_{DIMENSION}", h.slug))
            .await
            .expect("exists")
    );

    let listed_space = pb::EmbeddingSpace {
        model_slug: listed.clone(),
        dimension: DIMENSION,
    };
    h.upsert_in(
        TOKEN_A,
        0,
        listed_space,
        Harness::namespace(NAMESPACE_A),
        point(),
    )
    .await
    .expect("the listed space may be created");

    // Out-of-range dimensions never reach Qdrant.
    for dimension in [0, 4097, 65_536] {
        let slug = unique_slug("dim");
        let status = h
            .upsert_in(
                TOKEN_A,
                0,
                pb::EmbeddingSpace {
                    model_slug: slug.clone(),
                    dimension,
                },
                Harness::namespace(NAMESPACE_A),
                Vec::new(),
            )
            .await
            .expect_err("dimension out of range");
        assert_eq!(status.code(), Code::InvalidArgument, "{dimension}");
        assert!(
            !qdrant
                .collection_exists(format!("emb_{slug}_{dimension}"))
                .await
                .expect("exists")
        );
    }
}

#[tokio::test]
async fn a_non_finite_score_threshold_is_an_invalid_argument() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed().await;
    for threshold in [f32::NAN, f32::INFINITY, f32::NEG_INFINITY] {
        let status = h
            .worker
            .search(with_token(
                TOKEN_A,
                pb::SearchRequest {
                    scope: Some(Harness::scope(&[NAMESPACE_A])),
                    space: Some(h.space()),
                    vector: vec![1.0, 0.0, 0.0, 0.0],
                    limit: 10,
                    score_threshold: Some(threshold),
                    ..pb::SearchRequest::default()
                },
            ))
            .await
            .expect_err("refused");
        assert_eq!(status.code(), Code::InvalidArgument, "{threshold}");
    }
}

/// A token revoked while an Upsert stream is open is refused at the next
/// batch; what the earlier batch wrote stays.
#[tokio::test]
async fn a_token_revoked_mid_stream_is_refused_at_the_next_batch() {
    const TOKEN_CLAIM: &str = "token-claim-stream";
    let url = require_qdrant!();
    let start = unix_now();
    let claims = Arc::new(LiveClaims(std::sync::Mutex::new(HashMap::from([(
        TOKEN_CLAIM.to_owned(),
        grant(PROJECT_A, start + 3600),
    )]))));
    let now = Arc::new(AtomicI64::new(start));
    let policy = CachePolicy::default();
    let introspector = {
        let now = Arc::clone(&now);
        Arc::new(CachingIntrospector::new(
            Arc::clone(&claims) as Arc<dyn Introspector>,
            policy,
            Arc::new(move || now.load(Ordering::SeqCst)),
        ))
    };
    let h = harness_with(move || introspector as Arc<dyn Introspector>)
        .await
        .expect("harness");

    let (sender, receiver) = tokio::sync::mpsc::channel::<pb::UpsertRequest>(4);
    let header = pb::UpsertRequest {
        message: Some(pb::upsert_request::Message::Header(pb::UpsertHeader {
            project_id: String::new(),
            space: Some(h.space()),
            namespace: Some(Harness::namespace(NAMESPACE_A)),
        })),
    };
    let batch = |key: &str, vector: [f32; 4]| pb::UpsertRequest {
        message: Some(pb::upsert_request::Message::Batch(pb::UpsertBatch {
            points: vec![Harness::point(key, "streamed", vector)],
        })),
    };
    sender.send(header).await.expect("header");
    sender
        .send(batch("doc-1", [1.0, 0.0, 0.0, 0.0]))
        .await
        .expect("first batch");
    let qdrant = raw_qdrant(&url);
    let mut worker = h.worker.clone();
    let call = tokio::spawn(async move {
        worker
            .upsert(with_token(
                TOKEN_CLAIM,
                tokio_stream::wrappers::ReceiverStream::new(receiver),
            ))
            .await
    });
    // The first batch lands.
    let mut written = 0;
    // Creating the collection and its (now nine) payload indexes takes a few
    // seconds on a cold Qdrant; 20 s leaves room.
    for _ in 0..400 {
        // The collection appears with the first batch.
        if qdrant
            .collection_exists(format!("emb_{}_{DIMENSION}", h.slug))
            .await
            .expect("exists")
        {
            written = h.truth(PROJECT_A).await;
        }
        if written == 1 {
            break;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    assert_eq!(written, 1, "the first batch was written");

    // The claim settles; the cache cap passes; the stream is still open.
    claims.0.lock().expect("claims").remove(TOKEN_CLAIM);
    now.fetch_add(policy.worker_claim_max_ttl_seconds, Ordering::SeqCst);
    sender
        .send(batch("doc-2", [0.0, 1.0, 0.0, 0.0]))
        .await
        .expect("second batch");
    let status = call
        .await
        .expect("joined")
        .expect_err("the stream is aborted");
    assert_eq!(status.code(), Code::Unauthenticated);
    assert_eq!(
        h.truth(PROJECT_A).await,
        1,
        "the refused batch wrote nothing"
    );
}

/// `ListIndexes` and a space-less `Count` fan out over every collection
/// concurrently; the answer stays sorted and complete.
#[tokio::test]
async fn fan_out_over_collections_is_complete_and_sorted() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    let other = pb::EmbeddingSpace {
        model_slug: format!("{}-b", h.slug),
        dimension: DIMENSION,
    };
    let second_namespace = "1c2d3e4f-5a6b-4c7d-8e9f-a0b1c2d3e4f5";
    let points = || {
        vec![
            Harness::point("doc-1", "alpha shared secret", [1.0, 0.0, 0.0, 0.0]),
            Harness::point("doc-2", "alpha other words", [0.0, 1.0, 0.0, 0.0]),
        ]
    };
    h.upsert(TOKEN_A, 0, Harness::namespace(NAMESPACE_A), points())
        .await
        .expect("first space");
    h.upsert_in(
        TOKEN_A,
        0,
        other.clone(),
        Harness::namespace(second_namespace),
        points(),
    )
    .await
    .expect("second space");
    h.upsert_in(TOKEN_A, 0, other, Harness::namespace(NAMESPACE_A), points())
        .await
        .expect("second space, first namespace");

    let slug = h.slug.clone();
    let indexes: Vec<_> = h
        .worker
        .list_indexes(with_token(TOKEN_A, pb::ListIndexesRequest::default()))
        .await
        .expect("list")
        .into_inner()
        .indexes
        .into_iter()
        .filter(|index| index.collection.contains(&slug))
        .collect();
    assert_eq!(indexes.len(), 3, "{indexes:?}");
    let keys: Vec<_> = indexes
        .iter()
        .map(|index| {
            (
                index.collection.clone(),
                index.source,
                index.namespace_id.clone(),
            )
        })
        .collect();
    let mut sorted = keys.clone();
    sorted.sort();
    assert_eq!(keys, sorted, "ListIndexes is sorted");
    assert!(indexes.iter().all(|index| index.point_count == 2));

    // Without a space, Count adds up every collection (this test's two, at
    // least; other tests' collections hold other projects' points only).
    let counted = h
        .worker
        .count(with_token(
            TOKEN_A,
            pb::CountRequest {
                scope: Some(Harness::scope(&[NAMESPACE_A, second_namespace])),
                ..pb::CountRequest::default()
            },
        ))
        .await
        .expect("count")
        .into_inner()
        .count;
    assert!(counted >= 6, "{counted}");
}

// ── memory: owner enforcement ───────────────────────────────────────────────

const PERSONAL: i32 = pb::MemoryScope::Personal as i32;
const PROJECT: i32 = pb::MemoryScope::Project as i32;

/// The memory toolkit every default helper names.
const TOOLKIT_M: i64 = 41;
/// Another memory toolkit of the same project.
const TOOLKIT_OTHER: i64 = 42;

fn memory_namespace(namespace_id: &str, scope: i32) -> pb::Namespace {
    memory_namespace_in(TOOLKIT_M, namespace_id, scope)
}

fn memory_namespace_in(toolkit_id: i64, namespace_id: &str, scope: i32) -> pb::Namespace {
    pb::Namespace {
        source: pb::Source::Memory as i32,
        namespace_id: namespace_id.to_owned(),
        generation: String::new(),
        memory_scope: scope,
        toolkit_id: guid(toolkit_id),
    }
}

fn memory_scope_of(namespace_id: &str, scope: i32) -> pb::Scope {
    memory_scope_in(TOOLKIT_M, namespace_id, scope)
}

fn memory_scope_in(toolkit_id: i64, namespace_id: &str, scope: i32) -> pb::Scope {
    pb::Scope {
        source: pb::Source::Memory as i32,
        namespace_ids: vec![namespace_id.to_owned()],
        memory_scope: scope,
        toolkit_id: guid(toolkit_id),
        ..pb::Scope::default()
    }
}

fn memory_point(key: &str, version: u32, text: &str, vector: [f32; 4]) -> pb::Point {
    pb::Point {
        document_key: key.to_owned(),
        document_version: "1".to_owned(),
        chunk_id: format!("v{version}"),
        chunk_type: "memory".to_owned(),
        text: text.to_owned(),
        // A client that tries to claim an owner through the metadata.
        metadata_json: "{\"m\":{\"owner\":\"user:00000000-0000-0000-0000-000000000999\"},\"t\":{\"version\":1}}".to_owned(),
        vector: vector.to_vec(),
        ..pb::Point::default()
    }
}

impl Harness {
    async fn memory_upsert(
        &mut self,
        token: &str,
        scope: i32,
        namespace_id: &str,
        points: Vec<pb::Point>,
    ) -> Result<pb::UpsertResponse, tonic::Status> {
        self.upsert(token, 0, memory_namespace(namespace_id, scope), points)
            .await
    }

    async fn memory_upsert_in(
        &mut self,
        token: &str,
        toolkit_id: i64,
        scope: i32,
        namespace_id: &str,
        points: Vec<pb::Point>,
    ) -> Result<pb::UpsertResponse, tonic::Status> {
        self.upsert(
            token,
            0,
            memory_namespace_in(toolkit_id, namespace_id, scope),
            points,
        )
        .await
    }

    async fn memory_search_in(
        &mut self,
        token: &str,
        toolkit_id: i64,
        scope: i32,
        namespace_id: &str,
    ) -> Result<Vec<pb::ScoredPoint>, tonic::Status> {
        self.search(
            token,
            memory_scope_in(toolkit_id, namespace_id, scope),
            None,
        )
        .await
    }

    async fn memory_search(
        &mut self,
        token: &str,
        scope: i32,
        namespace_id: &str,
    ) -> Result<Vec<pb::ScoredPoint>, tonic::Status> {
        self.search(token, memory_scope_of(namespace_id, scope), None)
            .await
    }

    async fn memory_delete_in(
        &mut self,
        token: &str,
        toolkit_id: i64,
        scope: i32,
        namespace_id: &str,
        selector: pb::delete_request::Selector,
    ) -> Result<(), tonic::Status> {
        let space = self.space();
        self.worker
            .delete(with_token(
                token,
                pb::DeleteRequest {
                    project_id: String::new(),
                    space: Some(space),
                    namespace: Some(memory_namespace_in(toolkit_id, namespace_id, scope)),
                    selector: Some(selector),
                },
            ))
            .await
            .map(|_| ())
    }

    /// Memory points of `project` stamped with `toolkit_id`, read from Qdrant
    /// directly.
    async fn truth_toolkit(&self, project: i64, toolkit_id: i64) -> u64 {
        self.qdrant
            .count(
                qdrant_client::qdrant::CountPointsBuilder::new(format!(
                    "emb_{}_{DIMENSION}",
                    self.slug
                ))
                .filter(qdrant_client::qdrant::Filter::must([
                    qdrant_client::qdrant::Condition::matches("project_guid", guid(project)),
                    qdrant_client::qdrant::Condition::matches("source", "memory".to_owned()),
                    qdrant_client::qdrant::Condition::matches("toolkit_guid", guid(toolkit_id)),
                ]))
                .exact(true),
            )
            .await
            .expect("count")
            .result
            .map_or(0, |result| result.count)
    }

    async fn memory_read(
        &mut self,
        token: &str,
        scope: i32,
        namespace_id: &str,
        filter: Option<pb::Filter>,
    ) -> Result<Vec<pb::ScoredPoint>, tonic::Status> {
        let space = self.space();
        self.worker
            .read_memory(with_token(
                token,
                pb::ReadMemoryRequest {
                    scope: Some(memory_scope_of(namespace_id, scope)),
                    space: Some(space),
                    filter,
                    limit: 100,
                },
            ))
            .await
            .map(|response| response.into_inner().points)
    }

    async fn memory_count(
        &mut self,
        token: &str,
        scope: i32,
        namespace_id: &str,
    ) -> Result<u64, tonic::Status> {
        self.worker
            .count(with_token(
                token,
                pb::CountRequest {
                    scope: Some(memory_scope_of(namespace_id, scope)),
                    space: Some(self.space()),
                    filter: None,
                },
            ))
            .await
            .map(|response| response.into_inner().count)
    }

    async fn memory_delete(
        &mut self,
        token: &str,
        scope: i32,
        namespace_id: &str,
        selector: pb::delete_request::Selector,
    ) -> Result<(), tonic::Status> {
        let space = self.space();
        self.worker
            .delete(with_token(
                token,
                pb::DeleteRequest {
                    project_id: String::new(),
                    space: Some(space),
                    namespace: Some(memory_namespace(namespace_id, scope)),
                    selector: Some(selector),
                },
            ))
            .await
            .map(|_| ())
    }

    async fn memory_documents(
        &mut self,
        token: &str,
        scope: i32,
        namespace_id: &str,
    ) -> Result<usize, tonic::Status> {
        let space = self.space();
        let mut stream = self
            .worker
            .list_documents(with_token(
                token,
                pb::ListDocumentsRequest {
                    project_id: String::new(),
                    namespace: Some(memory_namespace(namespace_id, scope)),
                    space: Some(space),
                    max_documents: 0,
                },
            ))
            .await?
            .into_inner();
        let mut documents = 0;
        while let Some(page) = stream.message().await? {
            documents += page.documents.len();
        }
        Ok(documents)
    }

    /// Memory points of `project` owned by `owner` (`None`: any owner), read
    /// from Qdrant directly.
    async fn truth_memory(&self, project: i64, owner: Option<&str>) -> u64 {
        let mut must = vec![
            qdrant_client::qdrant::Condition::matches("project_guid", guid(project)),
            qdrant_client::qdrant::Condition::matches("source", "memory".to_owned()),
        ];
        if let Some(owner) = owner {
            must.push(qdrant_client::qdrant::Condition::matches(
                "owner",
                owner.to_owned(),
            ));
        }
        self.qdrant
            .count(
                qdrant_client::qdrant::CountPointsBuilder::new(format!(
                    "emb_{}_{DIMENSION}",
                    self.slug
                ))
                .filter(qdrant_client::qdrant::Filter::must(must))
                .exact(true),
            )
            .await
            .expect("count")
            .result
            .map_or(0, |result| result.count)
    }

    /// Alice and Bob each write a personal memory under the SAME key, and
    /// Alice writes a project one. Every point is one document of one chunk.
    async fn seed_memory(&mut self) {
        for (token, scope, text) in [
            (TOKEN_ALICE, PERSONAL, "alice private pasta"),
            (TOKEN_BOB, PERSONAL, "bob private pasta"),
            (TOKEN_ALICE, PROJECT, "team shared pasta"),
        ] {
            let written = self
                .memory_upsert(
                    token,
                    scope,
                    NAMESPACE_M,
                    vec![memory_point("k", 1, text, [1.0, 0.0, 0.0, 0.0])],
                )
                .await
                .expect("seed memory");
            assert_eq!(written.upserted, 1);
        }
    }
}

#[tokio::test]
async fn the_service_stamps_the_owner_from_the_token_and_gives_each_owner_its_own_point() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed_memory().await;
    // Three points for one (project, namespace, key, chunk): the owner is part
    // of the point id, so Bob's write did not overwrite Alice's.
    assert_eq!(h.truth_memory(PROJECT_A, None).await, 3);
    assert_eq!(
        h.truth_memory(PROJECT_A, Some("user:00000000-0000-0000-0000-000000000011"))
            .await,
        1
    );
    assert_eq!(
        h.truth_memory(PROJECT_A, Some("user:00000000-0000-0000-0000-000000000012"))
            .await,
        1
    );
    assert_eq!(h.truth_memory(PROJECT_A, Some("project")).await, 1);
    // The owner the client tried to smuggle through metadata is only metadata.
    assert_eq!(
        h.truth_memory(PROJECT_A, Some("user:00000000-0000-0000-0000-000000000999"))
            .await,
        0
    );
    // Each reads its own back.
    for (token, scope, text) in [
        (TOKEN_ALICE, PERSONAL, "alice private pasta"),
        (TOKEN_BOB, PERSONAL, "bob private pasta"),
        (TOKEN_BOB, PROJECT, "team shared pasta"),
    ] {
        let points = h
            .memory_search(token, scope, NAMESPACE_M)
            .await
            .expect("search");
        assert_eq!(points.len(), 1, "{token}");
        assert_eq!(points[0].text, text);
    }
}

#[tokio::test]
#[allow(clippy::too_many_lines)] // One scenario, every RPC in turn.
async fn user_b_cannot_read_count_list_or_delete_user_as_personal_memories_even_with_the_namespace_id()
 {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    // Only Alice writes a personal memory; Bob knows the namespace id.
    h.memory_upsert(
        TOKEN_ALICE,
        PERSONAL,
        NAMESPACE_M,
        vec![memory_point(
            "secret",
            1,
            "alice diagnosis",
            [1.0, 0.0, 0.0, 0.0],
        )],
    )
    .await
    .expect("alice writes");
    assert_eq!(
        h.truth_memory(PROJECT_A, Some("user:00000000-0000-0000-0000-000000000011"))
            .await,
        1
    );

    // Search, hybrid search, read, count and list: nothing, in either scope.
    for scope in [PERSONAL, PROJECT] {
        assert!(
            h.memory_search(TOKEN_BOB, scope, NAMESPACE_M)
                .await
                .expect("search")
                .is_empty(),
            "search {scope}"
        );
        assert!(
            h.memory_read(TOKEN_BOB, scope, NAMESPACE_M, None)
                .await
                .expect("read")
                .is_empty(),
            "read {scope}"
        );
        assert_eq!(
            h.memory_count(TOKEN_BOB, scope, NAMESPACE_M)
                .await
                .expect("count"),
            0,
            "count {scope}"
        );
        assert_eq!(
            h.memory_documents(TOKEN_BOB, scope, NAMESPACE_M)
                .await
                .expect("list"),
            0,
            "list {scope}"
        );
    }
    let hybrid = h
        .worker
        .hybrid_search(with_token(
            TOKEN_BOB,
            pb::HybridSearchRequest {
                scope: Some(memory_scope_of(NAMESPACE_M, PERSONAL)),
                space: Some(h.space()),
                vector: vec![1.0, 0.0, 0.0, 0.0],
                text: "alice diagnosis".to_owned(),
                limit: 10,
                ..pb::HybridSearchRequest::default()
            },
        ))
        .await
        .expect("hybrid")
        .into_inner();
    assert_eq!(hybrid.points, []);
    // A crafted filter on the document key or a catch-all `should` only
    // narrows within Bob's own (empty) scope.
    let crafted = pb::Filter {
        should: vec![pb::Condition {
            key: "document_key".to_owned(),
            r#match: Some(pb::condition::Match::Keyword("secret".to_owned())),
        }],
        ..pb::Filter::default()
    };
    assert_eq!(
        h.memory_read(TOKEN_BOB, PERSONAL, NAMESPACE_M, Some(crafted))
            .await
            .expect("read"),
        []
    );

    // Every delete selector of Bob's removes nothing of Alice's.
    for selector in [
        pb::delete_request::Selector::WholeNamespace(pb::WholeNamespace {}),
        pb::delete_request::Selector::Documents(pb::DocumentKeys {
            document_keys: vec!["secret".to_owned()],
        }),
        pb::delete_request::Selector::Generations(pb::Generations {
            generations: vec!["g".to_owned()],
        }),
    ] {
        h.memory_delete(TOKEN_BOB, PERSONAL, NAMESPACE_M, selector.clone())
            .await
            .expect("delete");
        // This run of Bob's has read personal memory above, so its project
        // delete is refused (the cross-scope rule); another run of Bob's
        // deletes in the project scope, and Alice's personal points stay.
        h.memory_delete(TOKEN_BOB, PROJECT, NAMESPACE_M, selector.clone())
            .await
            .expect_err("a project write after a personal read");
        h.memory_delete(TOKEN_BOB_RUN2, PROJECT, NAMESPACE_M, selector)
            .await
            .expect("delete");
    }
    assert_eq!(
        h.truth_memory(PROJECT_A, Some("user:00000000-0000-0000-0000-000000000011"))
            .await,
        1
    );

    // Bob cannot rewrite Alice's metadata either.
    h.worker
        .set_memory_metadata(with_token(
            TOKEN_BOB,
            pb::SetMemoryMetadataRequest {
                namespace: Some(memory_namespace(NAMESPACE_M, PERSONAL)),
                space: None,
                document_key: "secret".to_owned(),
                chunk_id: "v1".to_owned(),
                metadata_json: "{\"m\":{\"tampered\":true}}".to_owned(),
            },
        ))
        .await
        .expect("a no-op for Bob");
    let alice = h
        .memory_read(TOKEN_ALICE, PERSONAL, NAMESPACE_M, None)
        .await
        .expect("alice reads");
    assert_eq!(alice.len(), 1);
    assert!(!alice[0].metadata_json.contains("tampered"));
    // The `owner` key is not a filter key at all.
    let by_owner = pb::Filter {
        must: vec![pb::Condition {
            key: "owner".to_owned(),
            r#match: Some(pb::condition::Match::Keyword(
                "user:00000000-0000-0000-0000-000000000011".to_owned(),
            )),
        }],
        ..pb::Filter::default()
    };
    let refused = h
        .memory_read(TOKEN_BOB, PERSONAL, NAMESPACE_M, Some(by_owner))
        .await
        .expect_err("owner is not filterable");
    assert_eq!(refused.code(), Code::InvalidArgument);
}

#[tokio::test]
async fn project_memory_is_shared_inside_a_project_and_never_across_projects() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.memory_upsert(
        TOKEN_ALICE,
        PROJECT,
        NAMESPACE_M,
        vec![memory_point(
            "team",
            1,
            "team standup at nine",
            [1.0, 0.0, 0.0, 0.0],
        )],
    )
    .await
    .expect("alice writes");
    // Bob reads, and rewrites it (shared: one point, last writer wins per id
    // is not the question here, he can write his own key).
    let seen = h
        .memory_search(TOKEN_BOB, PROJECT, NAMESPACE_M)
        .await
        .expect("bob reads");
    assert_eq!(seen.len(), 1);
    h.memory_upsert(
        TOKEN_BOB,
        PROJECT,
        NAMESPACE_M,
        vec![memory_point(
            "retro",
            1,
            "retro on friday",
            [1.0, 0.0, 0.0, 0.0],
        )],
    )
    .await
    .expect("bob writes");
    assert_eq!(
        h.memory_search(TOKEN_ALICE, PROJECT, NAMESPACE_M)
            .await
            .expect("alice reads")
            .len(),
        2
    );
    // Another project, even for the same user id: nothing, in either scope.
    for scope in [PERSONAL, PROJECT] {
        assert_eq!(
            h.memory_search(TOKEN_ALICE_IN_B, scope, NAMESPACE_M)
                .await
                .expect("search"),
            []
        );
    }
    assert_eq!(
        h.memory_count(TOKEN_ALICE_IN_B, PROJECT, NAMESPACE_M)
            .await
            .expect("count"),
        0
    );
    // And its own write there stays there.
    h.memory_upsert(
        TOKEN_ALICE_IN_B,
        PERSONAL,
        NAMESPACE_M,
        vec![memory_point("k", 1, "alice in b", [1.0, 0.0, 0.0, 0.0])],
    )
    .await
    .expect("write in B");
    assert_eq!(
        h.truth_memory(PROJECT_B, Some("user:00000000-0000-0000-0000-000000000011"))
            .await,
        1
    );
    assert_eq!(
        h.truth_memory(PROJECT_A, Some("user:00000000-0000-0000-0000-000000000011"))
            .await,
        0
    );
}

#[tokio::test]
async fn personal_memory_is_refused_for_a_token_without_a_user_or_in_a_shared_conversation() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    for (token, reason) in [
        (TOKEN_NO_USER, "memory.personal_unavailable"),
        (TOKEN_ALICE_SHARED, "memory.personal_shared_conversation"),
    ] {
        let status = h
            .memory_upsert(
                token,
                PERSONAL,
                NAMESPACE_M,
                vec![memory_point("k", 1, "nope", [1.0, 0.0, 0.0, 0.0])],
            )
            .await
            .expect_err("personal upsert");
        assert_eq!(status.code(), Code::PermissionDenied, "{token}");
        assert!(
            status.message().starts_with(reason),
            "{token}: {}",
            status.message()
        );
        for status in [
            h.memory_search(token, PERSONAL, NAMESPACE_M)
                .await
                .expect_err("search"),
            h.memory_read(token, PERSONAL, NAMESPACE_M, None)
                .await
                .expect_err("read"),
            h.memory_count(token, PERSONAL, NAMESPACE_M)
                .await
                .expect_err("count"),
            h.memory_documents(token, PERSONAL, NAMESPACE_M)
                .await
                .expect_err("list"),
            h.memory_delete(
                token,
                PERSONAL,
                NAMESPACE_M,
                pb::delete_request::Selector::WholeNamespace(pb::WholeNamespace {}),
            )
            .await
            .expect_err("delete"),
        ] {
            assert_eq!(status.code(), Code::PermissionDenied, "{token}");
            assert!(status.message().starts_with(reason));
        }
        // The project's memory works for both.
        h.memory_upsert(
            token,
            PROJECT,
            NAMESPACE_M,
            vec![memory_point(token, 1, "shared fact", [1.0, 0.0, 0.0, 0.0])],
        )
        .await
        .expect("project write");
    }
    assert_eq!(h.truth_memory(PROJECT_A, Some("project")).await, 2);
    assert_eq!(
        h.truth_memory(PROJECT_A, Some("user:00000000-0000-0000-0000-000000000011"))
            .await,
        0
    );
}

#[tokio::test]
async fn memory_scope_is_required_for_memory_and_refused_elsewhere_and_other_tokens_cannot_use_memory()
 {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    // Memory without a scope.
    let status = h
        .memory_upsert(
            TOKEN_ALICE,
            0,
            NAMESPACE_M,
            vec![memory_point("k", 1, "x", [1.0, 0.0, 0.0, 0.0])],
        )
        .await
        .expect_err("no scope");
    assert_eq!(status.code(), Code::InvalidArgument);
    assert_eq!(
        h.memory_search(TOKEN_ALICE, 0, NAMESPACE_M)
            .await
            .expect_err("no scope")
            .code(),
        Code::InvalidArgument
    );
    // A scope on a source that has none.
    let mut namespace = Harness::namespace(NAMESPACE_A);
    namespace.memory_scope = PERSONAL;
    let status = h
        .upsert(
            TOKEN_ALICE,
            0,
            namespace,
            vec![Harness::point("d", "t", [1.0, 0.0, 0.0, 0.0])],
        )
        .await
        .expect_err("scope on an index");
    assert_eq!(status.code(), Code::InvalidArgument);
    // A worker token without the memory source, and a callback token.
    for token in [TOKEN_A, TOKEN_A_WIKI] {
        let status = h
            .memory_upsert(
                token,
                PROJECT,
                NAMESPACE_M,
                vec![memory_point("k", 1, "x", [1.0, 0.0, 0.0, 0.0])],
            )
            .await
            .expect_err("no memory source");
        assert_eq!(status.code(), Code::PermissionDenied, "{token}");
    }
    // An administrator has no memory scope at all.
    for scope in [PERSONAL, PROJECT] {
        let status = h
            .admin
            .count(tonic::Request::new(pb::CountRequest {
                scope: Some(pb::Scope {
                    project_id: guid(PROJECT_A),
                    ..memory_scope_of(NAMESPACE_M, scope)
                }),
                space: None,
                filter: None,
            }))
            .await
            .expect_err("admin count of memory");
        assert_eq!(status.code(), Code::PermissionDenied);
    }
}

#[tokio::test]
async fn memory_is_never_listed_as_an_index() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed_memory().await;
    h.upsert(
        TOKEN_A,
        0,
        Harness::namespace(NAMESPACE_A),
        vec![Harness::point("d", "alpha", [1.0, 0.0, 0.0, 0.0])],
    )
    .await
    .expect("an index too");
    let suffix = format!("{}_{DIMENSION}", h.slug);
    for token in [TOKEN_ALICE, TOKEN_BOB, TOKEN_A] {
        let listed = h
            .worker
            .list_indexes(with_token(token, pb::ListIndexesRequest::default()))
            .await
            .expect("list")
            .into_inner()
            .indexes;
        assert!(
            listed
                .iter()
                .filter(|index| index.collection.ends_with(&suffix))
                .all(|index| index.source != pb::Source::Memory as i32
                    && index.namespace_id != NAMESPACE_M),
            "{token}: {listed:?}"
        );
        let status = h
            .worker
            .list_indexes(with_token(
                token,
                pb::ListIndexesRequest {
                    project_id: String::new(),
                    source: pb::Source::Memory as i32,
                },
            ))
            .await
            .expect_err("memory is not an index");
        assert_eq!(status.code(), Code::InvalidArgument, "{token}");
    }
    let admin = h
        .admin
        .list_indexes(tonic::Request::new(pb::ListIndexesRequest {
            project_id: guid(PROJECT_A),
            source: 0,
        }))
        .await
        .expect("admin list")
        .into_inner()
        .indexes;
    assert!(
        admin
            .iter()
            .all(|index| index.source != pb::Source::Memory as i32)
    );
}

#[tokio::test]
async fn set_memory_metadata_changes_the_owners_point_and_keeps_its_vector() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed_memory().await;
    h.worker
        .set_memory_metadata(with_token(
            TOKEN_ALICE,
            pb::SetMemoryMetadataRequest {
                namespace: Some(memory_namespace(NAMESPACE_M, PERSONAL)),
                space: Some(h.space()),
                document_key: "k".to_owned(),
                chunk_id: "v1".to_owned(),
                metadata_json: "{\"t\":{\"valid_to\":123}}".to_owned(),
            },
        ))
        .await
        .expect("alice sets");
    let alice = h
        .memory_read(TOKEN_ALICE, PERSONAL, NAMESPACE_M, None)
        .await
        .expect("read");
    assert_eq!(alice.len(), 1);
    assert!(
        alice[0].metadata_json.contains("123"),
        "{}",
        alice[0].metadata_json
    );
    // Bob's point of the same key, and the project's, are unchanged.
    for (token, scope) in [(TOKEN_BOB, PERSONAL), (TOKEN_BOB, PROJECT)] {
        let points = h
            .memory_read(token, scope, NAMESPACE_M, None)
            .await
            .expect("read");
        assert_eq!(points.len(), 1);
        assert!(!points[0].metadata_json.contains("123"), "{scope}");
    }
    // The vector is still there: a dense search still finds it.
    assert_eq!(
        h.memory_search(TOKEN_ALICE, PERSONAL, NAMESPACE_M)
            .await
            .expect("search")
            .len(),
        1
    );
    // A non-memory source, a non-object and a missing key are refused.
    let bad = |namespace: pb::Namespace, key: &str, metadata: &str| pb::SetMemoryMetadataRequest {
        namespace: Some(namespace),
        space: None,
        document_key: key.to_owned(),
        chunk_id: "v1".to_owned(),
        metadata_json: metadata.to_owned(),
    };
    for request in [
        bad(Harness::namespace(NAMESPACE_A), "k", "{}"),
        bad(memory_namespace(NAMESPACE_M, PERSONAL), "k", "[1]"),
        bad(memory_namespace(NAMESPACE_M, PERSONAL), "", "{}"),
    ] {
        assert_eq!(
            h.worker
                .set_memory_metadata(with_token(TOKEN_ALICE, request))
                .await
                .expect_err("refused")
                .code(),
            Code::InvalidArgument
        );
    }
}

#[tokio::test]
#[allow(clippy::too_many_lines)] // One scenario, every admin RPC in turn.
async fn only_an_administrator_deletes_a_users_personal_memories_or_a_toolkit() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed_memory().await;
    h.memory_upsert(
        TOKEN_ALICE,
        PERSONAL,
        NAMESPACE_M2,
        vec![memory_point("k2", 1, "alice second", [1.0, 0.0, 0.0, 0.0])],
    )
    .await
    .expect("second namespace");
    h.memory_upsert(
        TOKEN_ALICE_IN_B,
        PERSONAL,
        NAMESPACE_M,
        vec![memory_point("k", 1, "alice in b", [1.0, 0.0, 0.0, 0.0])],
    )
    .await
    .expect("project b");

    // A token (even Alice's own) cannot use the user-wide delete.
    for token in [TOKEN_ALICE, TOKEN_BOB] {
        let status = h
            .worker
            .delete_memory_user(with_token(
                token,
                pb::DeleteMemoryUserRequest {
                    project_id: String::new(),
                    user_id: ALICE.to_owned(),
                },
            ))
            .await
            .expect_err("a token cannot");
        assert_eq!(status.code(), Code::PermissionDenied);
        let status = h
            .worker
            .delete_memory_toolkit(with_token(
                token,
                pb::DeleteMemoryToolkitRequest {
                    project_id: String::new(),
                    toolkit_id: guid(TOOLKIT_M),
                },
            ))
            .await
            .expect_err("a token cannot");
        assert_eq!(status.code(), Code::PermissionDenied);
    }
    assert_eq!(h.truth_memory(PROJECT_A, None).await, 4);

    // The administrator removes Alice's personal points in project A only.
    h.admin
        .delete_memory_user(tonic::Request::new(pb::DeleteMemoryUserRequest {
            project_id: guid(PROJECT_A),
            user_id: ALICE.to_owned(),
        }))
        .await
        .expect("delete user");
    assert_eq!(
        h.truth_memory(PROJECT_A, Some("user:00000000-0000-0000-0000-000000000011"))
            .await,
        0
    );
    assert_eq!(
        h.truth_memory(PROJECT_A, Some("user:00000000-0000-0000-0000-000000000012"))
            .await,
        1,
        "Bob's stay"
    );
    assert_eq!(
        h.truth_memory(PROJECT_A, Some("project")).await,
        1,
        "the project's stay"
    );
    assert_eq!(
        h.truth_memory(PROJECT_B, Some("user:00000000-0000-0000-0000-000000000011"))
            .await,
        1,
        "another project's stay"
    );
    // Not the GUID of a user: empty, an old number, upper case, the nil GUID.
    for user_id in [
        "",
        "11",
        "0000000A-0000-0000-0000-000000000011",
        "00000000-0000-0000-0000-000000000000",
    ] {
        assert_eq!(
            h.admin
                .delete_memory_user(tonic::Request::new(pb::DeleteMemoryUserRequest {
                    project_id: guid(PROJECT_A),
                    user_id: user_id.to_owned(),
                }))
                .await
                .expect_err("invalid")
                .code(),
            Code::InvalidArgument,
            "{user_id:?}"
        );
    }

    // The toolkit delete removes every owner's points of that toolkit, every
    // namespace of it.
    h.admin
        .delete_memory_toolkit(tonic::Request::new(pb::DeleteMemoryToolkitRequest {
            project_id: guid(PROJECT_A),
            toolkit_id: guid(TOOLKIT_M),
        }))
        .await
        .expect("delete toolkit");
    assert_eq!(h.truth_memory(PROJECT_A, None).await, 0);
    assert_eq!(
        h.truth_memory(PROJECT_B, None).await,
        1,
        "another project's stay"
    );

    // Project 0 removes the user's personal points in every project.
    h.admin
        .delete_memory_user(tonic::Request::new(pb::DeleteMemoryUserRequest {
            project_id: String::new(),
            user_id: ALICE.to_owned(),
        }))
        .await
        .expect("delete user everywhere");
    assert_eq!(h.truth_memory(PROJECT_B, None).await, 0);
}

#[tokio::test]
async fn memory_is_scoped_to_its_toolkit_even_with_the_same_namespace_id() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    // Alice's toolkit holds a personal and a project memory.
    h.seed_memory().await;
    let point = || vec![memory_point("k", 1, "other toolkit", [1.0, 0.0, 0.0, 0.0])];
    // Another toolkit writes under the very same namespace id and key, as the
    // same user and as another user.
    for (token, scope) in [(TOKEN_ALICE, PERSONAL), (TOKEN_BOB, PROJECT)] {
        h.memory_upsert_in(token, TOOLKIT_OTHER, scope, NAMESPACE_M, point())
            .await
            .expect("other toolkit write");
    }
    // Nothing of toolkit M was overwritten: 3 + 2 points.
    assert_eq!(h.truth_memory(PROJECT_A, None).await, 5);
    // Each toolkit reads only its own.
    let own = h
        .memory_search_in(TOKEN_ALICE, TOOLKIT_M, PERSONAL, NAMESPACE_M)
        .await
        .expect("own");
    assert_eq!(own.len(), 1);
    assert_eq!(own[0].text, "alice private pasta");
    let other = h
        .memory_search_in(TOKEN_ALICE, TOOLKIT_OTHER, PERSONAL, NAMESPACE_M)
        .await
        .expect("other");
    assert_eq!(other.len(), 1);
    assert_eq!(other[0].text, "other toolkit");
    // A toolkit the run was not given is refused outright (it would read
    // nothing of the others' anyway).
    for scope in [PERSONAL, PROJECT] {
        let status = h
            .memory_search_in(TOKEN_ALICE, 43, scope, NAMESPACE_M)
            .await
            .expect_err("not the run's toolkit");
        assert!(
            status.message().starts_with("memory.toolkit_not_in_run"),
            "{}",
            status.message()
        );
    }
    // Deleting through the other toolkit does not touch toolkit M. (Another
    // run of Alice's: the one above has read her personal memory, so its
    // project writes are refused.)
    h.memory_delete_in(
        TOKEN_ALICE_RUN2,
        TOOLKIT_OTHER,
        PROJECT,
        NAMESPACE_M,
        pb::delete_request::Selector::WholeNamespace(pb::WholeNamespace {}),
    )
    .await
    .expect("delete");
    assert_eq!(h.truth_memory(PROJECT_A, None).await, 4);
    assert_eq!(
        h.memory_search_in(TOKEN_ALICE, TOOLKIT_M, PROJECT, NAMESPACE_M)
            .await
            .expect("still")
            .len(),
        1
    );
    // The toolkit id is stamped on every point and a client cannot filter on it.
    let truth = h.truth_toolkit(PROJECT_A, TOOLKIT_M).await;
    assert_eq!(truth, 3);
    let crafted = pb::Filter {
        should: vec![pb::Condition {
            key: "toolkit_guid".to_owned(),
            r#match: Some(pb::condition::Match::Keyword(guid(TOOLKIT_OTHER))),
        }],
        ..pb::Filter::default()
    };
    let status = h
        .memory_read(TOKEN_ALICE, PERSONAL, NAMESPACE_M, Some(crafted))
        .await
        .expect_err("toolkit_guid is not a filter key");
    assert_eq!(status.code(), Code::InvalidArgument);
    // Deleting a toolkit removes every namespace and owner of it, nothing else.
    h.memory_upsert_in(
        TOKEN_ALICE,
        TOOLKIT_M,
        PERSONAL,
        NAMESPACE_M2,
        vec![memory_point(
            "k2",
            1,
            "second namespace",
            [1.0, 0.0, 0.0, 0.0],
        )],
    )
    .await
    .expect("second namespace");
    assert_eq!(h.truth_toolkit(PROJECT_A, TOOLKIT_M).await, 4);
    h.admin
        .delete_memory_toolkit(tonic::Request::new(pb::DeleteMemoryToolkitRequest {
            project_id: guid(PROJECT_A),
            toolkit_id: guid(TOOLKIT_M),
        }))
        .await
        .expect("delete toolkit");
    assert_eq!(h.truth_toolkit(PROJECT_A, TOOLKIT_M).await, 0);
    assert_eq!(h.truth_toolkit(PROJECT_A, TOOLKIT_OTHER).await, 1);
}

#[tokio::test]
async fn read_memory_is_newest_first_across_collections_and_beyond_one_page() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    let second = pb::EmbeddingSpace {
        model_slug: format!("{}-b", h.slug),
        dimension: DIMENSION,
    };
    // 30 versions of one key, valid_from 1000..1029, written in a shuffled
    // order into two embedding spaces (two collections).
    let mut order: Vec<i64> = (0..30).collect();
    order.reverse();
    order.rotate_left(7);
    for i in order {
        let mut point = memory_point("k", 1, "version", [1.0, 0.0, 0.0, 0.0]);
        point.chunk_id = format!("v{i}");
        point.metadata_json =
            serde_json::json!({"m": {}, "t": {"valid_from": 1000 + i, "id": i}}).to_string();
        let space = if i % 2 == 0 {
            h.space()
        } else {
            second.clone()
        };
        h.upsert_in(
            TOKEN_ALICE,
            0,
            space,
            memory_namespace(NAMESPACE_M3, PROJECT),
            vec![point],
        )
        .await
        .expect("write");
    }
    let read = |limit: u32| {
        let mut worker = h.worker.clone();
        async move {
            worker
                .read_memory(with_token(
                    TOKEN_ALICE,
                    pb::ReadMemoryRequest {
                        scope: Some(memory_scope_of(NAMESPACE_M3, PROJECT)),
                        space: None,
                        filter: None,
                        limit,
                    },
                ))
                .await
                .expect("read")
                .into_inner()
                .points
        }
    };
    let all = read(100).await;
    let ids: Vec<String> = all.iter().map(|point| point.chunk_id.clone()).collect();
    let expected: Vec<String> = (0..30).rev().map(|i| format!("v{i}")).collect();
    assert_eq!(ids, expected, "newest first across both collections");
    // A smaller limit keeps the newest, not an arbitrary subset.
    let limited = read(5).await;
    let ids: Vec<&str> = limited
        .iter()
        .map(|point| point.chunk_id.as_str())
        .collect();
    assert_eq!(ids, ["v29", "v28", "v27", "v26", "v25"]);
    // The same answer twice.
    assert_eq!(
        read(5)
            .await
            .iter()
            .map(|point| point.id.clone())
            .collect::<Vec<_>>(),
        limited
            .iter()
            .map(|point| point.id.clone())
            .collect::<Vec<_>>()
    );
}

#[tokio::test]
async fn an_administrator_cannot_name_memory_through_the_ordinary_operations() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed_memory().await;
    for scope in [PERSONAL, PROJECT, 0] {
        let status = h
            .admin
            .delete(tonic::Request::new(pb::DeleteRequest {
                project_id: guid(PROJECT_A),
                space: None,
                namespace: Some(memory_namespace(NAMESPACE_M, scope)),
                selector: Some(pb::delete_request::Selector::WholeNamespace(
                    pb::WholeNamespace {},
                )),
            }))
            .await
            .expect_err("admin delete of memory");
        assert!(
            matches!(
                status.code(),
                Code::PermissionDenied | Code::InvalidArgument
            ),
            "{scope}: {status:?}"
        );
    }
    assert_eq!(h.truth_memory(PROJECT_A, None).await, 3);
    // DropProject still removes everything of the project, memory included.
    h.admin
        .drop_project(tonic::Request::new(pb::DropProjectRequest {
            project_id: guid(PROJECT_A),
        }))
        .await
        .expect("drop");
    assert_eq!(h.truth_memory(PROJECT_A, None).await, 0);
}

/// The temporal filters the memory tools send (`is_null` and ranges on
/// `metadata.t.*`, a nested `should`) mean what the tools assume on the real
/// store, and closing a version in place changes what they select.
#[tokio::test]
#[allow(clippy::too_many_lines)] // One scenario, each filter in turn.
async fn the_memory_tools_temporal_filters_work_on_the_real_store() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    let version = |id: &str, from: i64, to: Option<i64>| {
        let mut point = memory_point("k", 1, &format!("version {id}"), [1.0, 0.0, 0.0, 0.0]);
        point.chunk_id = format!("v{id}");
        point.metadata_json =
            serde_json::json!({"m": {}, "t": {"valid_from": from, "valid_to": to, "id": id}})
                .to_string();
        point
    };
    for (id, from, to, generation) in [("a", 500, Some(1000), "g-a"), ("b", 1000, None, "g-b")] {
        let mut namespace = memory_namespace(NAMESPACE_M, PROJECT);
        namespace.generation = generation.to_owned();
        h.upsert(TOKEN_ALICE, 0, namespace, vec![version(id, from, to)])
            .await
            .expect("version");
    }
    let key = |value: &str| pb::Condition {
        key: "document_key".to_owned(),
        r#match: Some(pb::condition::Match::Keyword(value.to_owned())),
    };
    let is_null = pb::Condition {
        key: "metadata.t.valid_to".to_owned(),
        r#match: Some(pb::condition::Match::IsNull(pb::IsNull {})),
    };
    let range = |name: &str, gt: Option<f64>, lte: Option<f64>| pb::Condition {
        key: name.to_owned(),
        r#match: Some(pb::condition::Match::Range(pb::Range {
            gt,
            gte: None,
            lt: None,
            lte,
        })),
    };
    let ids = |points: &[pb::ScoredPoint]| {
        let mut ids: Vec<String> = points.iter().map(|p| p.chunk_id.clone()).collect();
        ids.sort();
        ids
    };
    let filter = |must: Vec<pb::Condition>| {
        Some(pb::Filter {
            must,
            ..pb::Filter::default()
        })
    };

    // Open versions: only "b".
    let open = h
        .memory_read(
            TOKEN_ALICE,
            PROJECT,
            NAMESPACE_M,
            filter(vec![key("k"), is_null.clone()]),
        )
        .await
        .expect("open");
    assert_eq!(ids(&open), ["vb"]);
    // As of 700: valid_from <= 700 AND (valid_to is null OR valid_to > 700): "a".
    let as_of = |at: f64| {
        filter(vec![
            key("k"),
            range("metadata.t.valid_from", None, Some(at)),
            pb::Condition {
                key: String::new(),
                r#match: Some(pb::condition::Match::Filter(pb::Filter {
                    should: vec![
                        is_null.clone(),
                        range("metadata.t.valid_to", Some(at), None),
                    ],
                    ..pb::Filter::default()
                })),
            },
        ])
    };
    assert_eq!(
        ids(&h
            .memory_read(TOKEN_ALICE, PROJECT, NAMESPACE_M, as_of(700.0))
            .await
            .expect("as of")),
        ["va"]
    );
    // At the boundary instant the newer version is the one valid.
    assert_eq!(
        ids(&h
            .memory_read(TOKEN_ALICE, PROJECT, NAMESPACE_M, as_of(1000.0))
            .await
            .expect("boundary")),
        ["vb"]
    );
    assert_eq!(
        h.memory_read(TOKEN_ALICE, PROJECT, NAMESPACE_M, as_of(100.0))
            .await
            .expect("before"),
        []
    );
    // The same filters on a search.
    let hits = h
        .search(
            TOKEN_ALICE,
            memory_scope_of(NAMESPACE_M, PROJECT),
            as_of(700.0),
        )
        .await
        .expect("search");
    assert_eq!(ids(&hits), ["va"]);

    // Close "b" in place: it is no longer open, its vector is still searchable.
    h.worker
        .set_memory_metadata(with_token(
            TOKEN_ALICE,
            pb::SetMemoryMetadataRequest {
                namespace: Some(pb::Namespace {
                    generation: "g-b".to_owned(),
                    ..memory_namespace(NAMESPACE_M, PROJECT)
                }),
                space: Some(h.space()),
                document_key: "k".to_owned(),
                chunk_id: "vb".to_owned(),
                metadata_json: serde_json::json!({"m": {}, "t": {"valid_from": 1000, "valid_to": 2000, "id": "b"}}).to_string(),
            },
        ))
        .await
        .expect("close");
    assert_eq!(
        h.memory_read(
            TOKEN_ALICE,
            PROJECT,
            NAMESPACE_M,
            filter(vec![key("k"), is_null])
        )
        .await
        .expect("none open"),
        []
    );
    let hits = h
        .memory_search(TOKEN_ALICE, PROJECT, NAMESPACE_M)
        .await
        .expect("search");
    assert_eq!(hits.len(), 2, "both versions are still points with vectors");
    // A version is deleted alone by its generation; the other stays.
    h.memory_delete(
        TOKEN_ALICE,
        PROJECT,
        NAMESPACE_M,
        pb::delete_request::Selector::Generations(pb::Generations {
            generations: vec!["g-a".to_owned()],
        }),
    )
    .await
    .expect("delete one version");
    let left = h
        .memory_read(TOKEN_ALICE, PROJECT, NAMESPACE_M, None)
        .await
        .expect("left");
    assert_eq!(ids(&left), ["vb"]);
}

// ── review 3: cross-scope rule, caching, ordering ───────────────────────────

#[tokio::test]
#[allow(clippy::too_many_lines)] // one conversation's whole story, in order
async fn a_conversation_that_read_personal_memory_cannot_write_shared_data() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    // One key per write, so every admitted write leaves its own point.
    let point = |text: &str| vec![memory_point(text, 1, text, [1.0, 0.0, 0.0, 0.0])];

    // Before any personal read, a project write is allowed.
    h.memory_upsert(TOKEN_RUN_ONE, PROJECT, NAMESPACE_M, point("shared before"))
        .await
        .expect("a project write before any personal read");
    // A personal WRITE does not count as a read.
    h.memory_upsert(TOKEN_RUN_ONE, PERSONAL, NAMESPACE_M, point("private"))
        .await
        .expect("a personal write");
    h.memory_upsert(
        TOKEN_RUN_ONE,
        PROJECT,
        NAMESPACE_M,
        point("shared after write"),
    )
    .await
    .expect("still allowed after a personal write");
    // Reading personal memory marks the run.
    let seen = h
        .memory_read(TOKEN_RUN_ONE, PERSONAL, NAMESPACE_M, None)
        .await
        .expect("a personal read");
    assert_eq!(seen.len(), 1);
    // Now every project WRITE of the run is refused: upsert, delete, metadata.
    let refused = |status: tonic::Status| {
        assert_eq!(status.code(), Code::PermissionDenied);
        assert!(
            status
                .message()
                .starts_with("memory.project_write_after_personal_read"),
            "{}",
            status.message()
        );
    };
    refused(
        h.memory_upsert(TOKEN_RUN_ONE, PROJECT, NAMESPACE_M, point("copied"))
            .await
            .expect_err("project write after a personal read"),
    );
    refused(
        h.memory_delete(
            TOKEN_RUN_ONE,
            PROJECT,
            NAMESPACE_M,
            pb::delete_request::Selector::WholeNamespace(pb::WholeNamespace {}),
        )
        .await
        .expect_err("project delete after a personal read"),
    );
    refused(
        h.worker
            .set_memory_metadata(with_token(
                TOKEN_RUN_ONE,
                pb::SetMemoryMetadataRequest {
                    namespace: Some(memory_namespace(NAMESPACE_M, PROJECT)),
                    space: Some(h.space()),
                    document_key: "shared before".to_owned(),
                    chunk_id: "v1".to_owned(),
                    metadata_json: "{}".to_owned(),
                },
            ))
            .await
            .expect_err("project metadata write after a personal read"),
    );
    // Reads of project memory, and personal writes, still work.
    assert_eq!(
        h.memory_read(TOKEN_RUN_ONE, PROJECT, NAMESPACE_M, None)
            .await
            .expect("project read")
            .len(),
        2
    );
    h.memory_upsert(TOKEN_RUN_ONE, PERSONAL, NAMESPACE_M, point("private again"))
        .await
        .expect("a personal write after a personal read");
    // The shared memory was not changed by the refused writes.
    assert_eq!(h.truth_memory(PROJECT_A, Some("project")).await, 2);

    // Turn 2 of the SAME conversation (a new execution, a new token) is
    // refused too: the taint is the conversation's. Its toolkit-index writes
    // (a shared index) are refused as well.
    refused(
        h.memory_upsert(TOKEN_TURN_TWO, PROJECT, NAMESPACE_M, point("turn two"))
            .await
            .expect_err("a later turn of a tainted conversation"),
    );
    let index_refused = |status: tonic::Status| {
        assert_eq!(status.code(), Code::PermissionDenied);
        assert!(
            status
                .message()
                .starts_with("memory.shared_write_after_personal_read"),
            "{}",
            status.message()
        );
    };
    index_refused(
        h.upsert(
            TOKEN_TURN_TWO,
            0,
            Harness::namespace(NAMESPACE_A),
            vec![Harness::point(
                "leak",
                "personal text",
                [1.0, 0.0, 0.0, 0.0],
            )],
        )
        .await
        .expect_err("an index upsert in a tainted conversation"),
    );
    index_refused(
        h.worker
            .delete(with_token(
                TOKEN_TURN_TWO,
                pb::DeleteRequest {
                    project_id: String::new(),
                    space: None,
                    namespace: Some(Harness::namespace(NAMESPACE_A)),
                    selector: Some(pb::delete_request::Selector::WholeNamespace(
                        pb::WholeNamespace {},
                    )),
                },
            ))
            .await
            .expect_err("an index delete in a tainted conversation"),
    );
    // Reading an index is still allowed.
    h.search(TOKEN_TURN_TWO, Harness::scope(&[NAMESPACE_A]), None)
        .await
        .expect("an index read in a tainted conversation");

    // Another conversation of the same user is unaffected, index writes too.
    h.memory_upsert(TOKEN_RUN_TWO, PROJECT, NAMESPACE_M, point("other run"))
        .await
        .expect("another conversation's project write");
    h.upsert(
        TOKEN_RUN_TWO,
        0,
        Harness::namespace(NAMESPACE_A),
        vec![Harness::point("d", "t", [1.0, 0.0, 0.0, 0.0])],
    )
    .await
    .expect("another conversation's index write");
}

#[tokio::test]
async fn only_memory_scope_personal_and_project_writes_ask_main_afresh() {
    use std::sync::atomic::Ordering::SeqCst;
    let _ = require_qdrant!();
    // The cache's clock is frozen: what is counted is the cache's behaviour,
    // not how long Qdrant takes to make a collection.
    let mut h = harness_with(|| {
        let frozen = unix_now();
        oracle_with_clock(Arc::new(move || frozen))
    })
    .await
    .expect("harness");
    COUNTED_PLAIN.store(0, SeqCst);
    COUNTED_FRESH.store(0, SeqCst);

    // Toolkit-index upserts and searches use the claim cache.
    h.upsert(
        TOKEN_COUNTED,
        0,
        Harness::namespace(NAMESPACE_A),
        vec![Harness::point("d", "t", [1.0, 0.0, 0.0, 0.0])],
    )
    .await
    .expect("index upsert");
    for _ in 0..3 {
        h.search(TOKEN_COUNTED, Harness::scope(&[NAMESPACE_A]), None)
            .await
            .expect("index search");
    }
    // The index upsert of a worker claim is a shared write: decided afresh
    // once, at the stream's header (a tainted conversation cannot write a
    // shared index); its batch and the searches use the claim cache.
    assert_eq!(
        COUNTED_FRESH.load(SeqCst),
        1,
        "only the index write's header asks afresh"
    );
    assert_eq!(COUNTED_PLAIN.load(SeqCst), 1, "one cached introspection");

    // An index ingest's claim (no conversation) writes an index without any
    // fresh introspection: it cannot be in a tainted conversation.
    h.upsert(
        TOKEN_COUNTED_INGEST,
        0,
        Harness::namespace(NAMESPACE_A),
        vec![Harness::point("ingest", "t", [1.0, 0.0, 0.0, 0.0])],
    )
    .await
    .expect("ingest upsert");
    assert_eq!(
        COUNTED_FRESH.load(SeqCst),
        1,
        "an unbound token never asks afresh"
    );

    // A project-scope memory READ also uses the cache.
    h.memory_read(TOKEN_COUNTED, PROJECT, NAMESPACE_M, None)
        .await
        .expect("project read");
    h.memory_search(TOKEN_COUNTED, PROJECT, NAMESPACE_M)
        .await
        .expect("project search");
    assert_eq!(
        COUNTED_FRESH.load(SeqCst),
        1,
        "project reads keep the cache"
    );
    assert_eq!(COUNTED_PLAIN.load(SeqCst), 1);

    // A personal-scope request and a project write ask afresh, each time.
    h.memory_read(TOKEN_COUNTED, PERSONAL, NAMESPACE_M, None)
        .await
        .expect("personal read");
    h.memory_upsert(
        TOKEN_COUNTED,
        PERSONAL,
        NAMESPACE_M,
        vec![memory_point("k", 1, "x", [1.0, 0.0, 0.0, 0.0])],
    )
    .await
    .expect("personal write");
    // The read asked once; the upsert stream asks at its header, and its one
    // batch (within UPSERT_REVERIFY_INTERVAL) uses the header's decision.
    assert_eq!(COUNTED_FRESH.load(SeqCst), 3);
    // A burst of personal reads in one turn reuses the first answer
    // (PERSONAL_READ_REUSE_SECONDS; the cache clock is frozen here).
    for _ in 0..3 {
        h.memory_read(TOKEN_COUNTED, PERSONAL, NAMESPACE_M, None)
            .await
            .expect("personal read");
    }
    assert_eq!(COUNTED_FRESH.load(SeqCst), 3);
    // (The project write is refused at its header: this token read personal
    // memory above, so its batch is never reached.)
    let _ = h
        .memory_upsert(
            TOKEN_COUNTED,
            PROJECT,
            NAMESPACE_M,
            vec![memory_point("k", 1, "x", [1.0, 0.0, 0.0, 0.0])],
        )
        .await;
    assert_eq!(COUNTED_FRESH.load(SeqCst), 4);
    // The batch re-check's plain verify is served by the cache throughout.
    assert_eq!(COUNTED_PLAIN.load(SeqCst), 1);
}

#[tokio::test]
async fn read_memory_orders_equal_valid_from_by_the_version_id() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    // Three versions with one valid_from; ids "c" > "b" > "a" written in
    // another order. Point ids are unrelated to them.
    for (chunk, id) in [("v1", "b"), ("v2", "c"), ("v3", "a")] {
        let mut point = memory_point("k", 1, "version", [1.0, 0.0, 0.0, 0.0]);
        point.chunk_id = chunk.to_owned();
        point.metadata_json =
            serde_json::json!({"m": {}, "t": {"valid_from": 1000, "id": id}}).to_string();
        h.memory_upsert(TOKEN_ALICE, PROJECT, NAMESPACE_M, vec![point])
            .await
            .expect("write");
    }
    let read = h
        .memory_read(TOKEN_ALICE, PROJECT, NAMESPACE_M, None)
        .await
        .expect("read");
    let ids: Vec<&str> = read.iter().map(|point| point.chunk_id.as_str()).collect();
    assert_eq!(ids, ["v2", "v1", "v3"], "c, b, a");
}

/// A token reaches only the memory toolkits its run was given: another
/// toolkit id is refused for every operation, whatever the namespace id.
#[tokio::test]
async fn a_token_reaches_only_the_memory_toolkits_its_run_was_given() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    let point = || vec![memory_point("k", 1, "x", [1.0, 0.0, 0.0, 0.0])];
    h.memory_upsert_in(TOKEN_ALICE, TOOLKIT_M, PROJECT, NAMESPACE_M, point())
        .await
        .expect("TOOLKIT_M's own run writes");
    let not_given = |status: tonic::Status| {
        assert_eq!(status.code(), Code::PermissionDenied);
        assert!(
            status.message().starts_with("memory.toolkit_not_in_run"),
            "{}",
            status.message()
        );
    };
    for scope in [PROJECT, PERSONAL] {
        not_given(
            h.memory_upsert_in(
                TOKEN_OTHER_TOOLKIT_ONLY,
                TOOLKIT_M,
                scope,
                NAMESPACE_M,
                point(),
            )
            .await
            .expect_err("a toolkit the run was not given"),
        );
        not_given(
            h.memory_search_in(TOKEN_OTHER_TOOLKIT_ONLY, TOOLKIT_M, scope, NAMESPACE_M)
                .await
                .expect_err("a toolkit the run was not given"),
        );
    }
    // Its own toolkit works.
    h.memory_upsert_in(
        TOKEN_OTHER_TOOLKIT_ONLY,
        TOOLKIT_OTHER,
        PROJECT,
        NAMESPACE_M,
        point(),
    )
    .await
    .expect("its own toolkit");
    assert_eq!(h.truth_toolkit(PROJECT_A, TOOLKIT_M).await, 1);
}

/// Toolkit ids are per project (a SERIAL in each tenant schema), so the same
/// id in another project is another toolkit: its memories are a separate
/// store, and a toolkit delete in one project leaves the other's alone. That
/// is why `DeleteMemoryToolkit` is scoped to (project, toolkit) and is never a
/// cross-project delete: project B's toolkit 41 is not project A's.
#[tokio::test]
async fn the_same_toolkit_id_in_another_project_is_another_store() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    let point = |text: &str| vec![memory_point("k", 1, text, [1.0, 0.0, 0.0, 0.0])];
    // Project A: TOOLKIT_M's project memory and two owners' personal ones.
    h.memory_upsert_in(
        TOKEN_ALICE,
        TOOLKIT_M,
        PROJECT,
        NAMESPACE_M,
        point("a shared"),
    )
    .await
    .expect("A project");
    h.memory_upsert_in(
        TOKEN_ALICE,
        TOOLKIT_M,
        PERSONAL,
        NAMESPACE_M,
        point("a alice"),
    )
    .await
    .expect("A personal alice");
    h.memory_upsert_in(TOKEN_BOB, TOOLKIT_M, PERSONAL, NAMESPACE_M, point("a bob"))
        .await
        .expect("A personal bob");
    h.memory_upsert_in(
        TOKEN_ALICE,
        TOOLKIT_M,
        PROJECT,
        NAMESPACE_A,
        point("a second namespace"),
    )
    .await
    .expect("A second namespace");
    // Project B: the SAME toolkit id and namespace id, written by B's run.
    h.memory_upsert_in(
        TOKEN_ALICE_IN_B,
        TOOLKIT_M,
        PROJECT,
        NAMESPACE_M,
        point("b shared"),
    )
    .await
    .expect("B project");
    h.memory_upsert_in(
        TOKEN_ALICE_IN_B,
        TOOLKIT_M,
        PERSONAL,
        NAMESPACE_M,
        point("b alice"),
    )
    .await
    .expect("B personal");
    assert_eq!(h.truth_toolkit(PROJECT_A, TOOLKIT_M).await, 4);
    assert_eq!(h.truth_toolkit(PROJECT_B, TOOLKIT_M).await, 2);
    // B's run does not see A's (same toolkit id, same namespace id).
    let seen = h
        .memory_read(TOKEN_ALICE_IN_B, PROJECT, NAMESPACE_M, None)
        .await
        .expect("B reads");
    assert_eq!(seen.len(), 1);
    assert_eq!(seen[0].text, "b shared");

    // A's toolkit delete removes every owner and namespace of A's toolkit,
    // and nothing of B's.
    h.admin
        .delete_memory_toolkit(tonic::Request::new(pb::DeleteMemoryToolkitRequest {
            project_id: guid(PROJECT_A),
            toolkit_id: guid(TOOLKIT_M),
        }))
        .await
        .expect("delete A's toolkit");
    assert_eq!(h.truth_toolkit(PROJECT_A, TOOLKIT_M).await, 0);
    assert_eq!(
        h.truth_toolkit(PROJECT_B, TOOLKIT_M).await,
        2,
        "another project's toolkit with the same id keeps its memories"
    );
    // A delete with no project is refused: there is no cross-project toolkit.
    assert_eq!(
        h.admin
            .delete_memory_toolkit(tonic::Request::new(pb::DeleteMemoryToolkitRequest {
                project_id: String::new(),
                toolkit_id: guid(TOOLKIT_M),
            }))
            .await
            .expect_err("no project")
            .code(),
        Code::InvalidArgument
    );
}

// ── inventory ───────────────────────────────────────────────────────────────

fn inventory_namespace(namespace_id: &str) -> pb::Namespace {
    pb::Namespace {
        source: pb::Source::Inventory as i32,
        ..Harness::namespace(namespace_id)
    }
}

fn inventory_scope(namespaces: &[&str]) -> pb::Scope {
    pb::Scope {
        source: pb::Source::Inventory as i32,
        ..Harness::scope(namespaces)
    }
}

/// The exact cosine similarity, in f64.
fn exact_cosine(left: &[f32], right: &[f32]) -> f64 {
    let dot: f64 = left
        .iter()
        .zip(right)
        .map(|(l, r)| f64::from(*l) * f64::from(*r))
        .sum();
    let norm = |v: &[f32]| v.iter().map(|x| f64::from(*x).powi(2)).sum::<f64>().sqrt();
    dot / (norm(left) * norm(right))
}

/// What a collection was made with, read from Qdrant.
struct MadeWith {
    datatype: Option<i32>,
    quantized: bool,
    sparse: bool,
}

impl Harness {
    fn inventory_collection(&self) -> String {
        format!("inv_{}_{DIMENSION}", self.slug)
    }

    fn shared_collection(&self) -> String {
        format!("emb_{}_{DIMENSION}", self.slug)
    }

    /// The points of `project` (and `source`, when given) in `collection`,
    /// read from Qdrant directly.
    async fn truth_in(&self, collection: &str, project: i64, source: Option<&str>) -> u64 {
        let mut conditions = vec![qdrant_client::qdrant::Condition::matches(
            "project_guid",
            guid(project),
        )];
        if let Some(source) = source {
            conditions.push(qdrant_client::qdrant::Condition::matches(
                "source",
                source.to_owned(),
            ));
        }
        self.qdrant
            .count(
                qdrant_client::qdrant::CountPointsBuilder::new(collection)
                    .filter(qdrant_client::qdrant::Filter::must(conditions))
                    .exact(true),
            )
            .await
            .expect("count")
            .result
            .map_or(0, |result| result.count)
    }

    async fn made_with(&self, collection: &str) -> MadeWith {
        let config = self
            .qdrant
            .collection_info(collection)
            .await
            .expect("collection info")
            .result
            .and_then(|info| info.config)
            .expect("config");
        let params = config.params.expect("params");
        let dense = match params
            .vectors_config
            .and_then(|vectors| vectors.config)
            .expect("vectors")
        {
            qdrant_client::qdrant::vectors_config::Config::ParamsMap(map) => map.map["dense"],
            qdrant_client::qdrant::vectors_config::Config::Params(_) => {
                panic!("named vectors expected")
            }
        };
        MadeWith {
            datatype: dense.datatype,
            quantized: config.quantization_config.is_some() || dense.quantization_config.is_some(),
            sparse: params
                .sparse_vectors_config
                .is_some_and(|sparse| !sparse.map.is_empty()),
        }
    }

    async fn inventory_search(
        &mut self,
        token: &str,
        scope: pb::Scope,
        vector: [f32; 4],
        limit: u32,
        offset: u32,
    ) -> Result<Vec<pb::ScoredPoint>, tonic::Status> {
        self.worker
            .search(with_token(
                token,
                pb::SearchRequest {
                    scope: Some(scope),
                    space: Some(self.space()),
                    vector: vector.to_vec(),
                    limit,
                    offset,
                    ..pb::SearchRequest::default()
                },
            ))
            .await
            .map(|response| response.into_inner().points)
    }

    /// Project A's wiki and A's and B's Inventory, in one space and under one
    /// namespace id.
    async fn seed_inventory(&mut self) -> Vec<(String, [f32; 4])> {
        let entities: Vec<(String, [f32; 4])> = vec![
            ("entity-1".to_owned(), [0.9, 0.1, 0.0, 0.0]),
            ("entity-2".to_owned(), [0.3, 0.7, 0.123_456_7, 0.0]),
            ("entity-3".to_owned(), [0.123_456_7, 0.765_432_1, 0.5, 0.25]),
        ];
        let points = |prefix: &str| {
            entities
                .iter()
                .map(|(key, vector)| {
                    Harness::point(
                        &format!("{prefix}{key}"),
                        &format!("{prefix}{key}"),
                        *vector,
                    )
                })
                .collect::<Vec<_>>()
        };
        let wiki = self
            .upsert(
                TOKEN_A_WIKI,
                0,
                wiki_namespace(NAMESPACE_A),
                points("wiki-"),
            )
            .await
            .expect("wiki upsert");
        assert_eq!(wiki.collection, self.shared_collection());
        let a = self
            .upsert(TOKEN_A_INV, 0, inventory_namespace(NAMESPACE_A), points(""))
            .await
            .expect("inventory upsert a");
        assert_eq!(a.collection, self.inventory_collection());
        assert_eq!(a.upserted, 3);
        let b = self
            .upsert(
                TOKEN_B_INV,
                0,
                inventory_namespace(NAMESPACE_A),
                points("b-"),
            )
            .await
            .expect("inventory upsert b");
        assert_eq!(b.collection, self.inventory_collection());
        entities
    }
}

/// Inventory points go to their own float32, unquantized, BM25-less
/// collection; the shared sources stay in the float16, quantized one; and
/// neither ever holds the other's points. Scores are the exact cosine.
#[tokio::test]
#[allow(clippy::too_many_lines)] // One scenario: write, inspect, read back.
async fn inventory_writes_use_a_float32_collection_without_quantization() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    let entities = h.seed_inventory().await;
    let inventory = h.inventory_collection();
    let shared = h.shared_collection();

    let made = h.made_with(&inventory).await;
    assert!(
        matches!(
            made.datatype.map(qdrant_client::qdrant::Datatype::try_from),
            None | Some(Ok(
                qdrant_client::qdrant::Datatype::Float32 | qdrant_client::qdrant::Datatype::Default
            ))
        ),
        "inventory is float32: {:?}",
        made.datatype
    );
    assert!(!made.quantized, "inventory is not quantized");
    assert!(!made.sparse, "inventory has no BM25 vector");
    let made = h.made_with(&shared).await;
    assert_eq!(
        made.datatype,
        Some(qdrant_client::qdrant::Datatype::Float16 as i32),
        "the shared family stays float16"
    );
    assert!(made.quantized && made.sparse);

    // Each collection holds its own family's points only.
    assert_eq!(
        h.truth_in(&inventory, PROJECT_A, Some("inventory")).await,
        3
    );
    assert_eq!(h.truth_in(&inventory, PROJECT_A, None).await, 3);
    assert_eq!(h.truth_in(&inventory, PROJECT_B, None).await, 3);
    assert_eq!(h.truth_in(&shared, PROJECT_A, Some("deepwiki")).await, 3);
    assert_eq!(h.truth_in(&shared, PROJECT_A, Some("inventory")).await, 0);

    // A reads A's inventory only, with the exact cosine scores, in order.
    let query = [0.5, 0.5, 0.1, 0.0];
    let found = h
        .inventory_search(TOKEN_A_INV, inventory_scope(&[NAMESPACE_A]), query, 10, 0)
        .await
        .expect("search");
    only_project(&found, PROJECT_A);
    assert_eq!(found.len(), 3);
    for point in &found {
        assert_eq!(point.source, pb::Source::Inventory as i32);
        let vector = entities
            .iter()
            .find(|(key, _)| *key == point.document_key)
            .map(|(_, vector)| vector)
            .expect("an entity of A");
        let expected = exact_cosine(&query, vector);
        assert!(
            (f64::from(point.score) - expected).abs() < 1e-6,
            "{}: {} vs exact {expected}",
            point.document_key,
            point.score
        );
        assert_eq!(point.dense_score, Some(point.score));
    }
    assert!(found.windows(2).all(|pair| pair[0].score >= pair[1].score));

    // Count, list and the document listing see A's inventory alone.
    let counted = h
        .worker
        .count(with_token(
            TOKEN_A_INV,
            pb::CountRequest {
                scope: Some(inventory_scope(&[NAMESPACE_A])),
                // This test's collection: other tests' collections hold
                // points under the same projects and namespace id.
                space: Some(h.space()),
                ..pb::CountRequest::default()
            },
        ))
        .await
        .expect("count")
        .into_inner()
        .count;
    assert_eq!(counted, 3);
    let documents = h
        .worker
        .list_documents(with_token(
            TOKEN_A_INV,
            pb::ListDocumentsRequest {
                namespace: Some(inventory_namespace(NAMESPACE_A)),
                ..pb::ListDocumentsRequest::default()
            },
        ))
        .await
        .expect("documents")
        .into_inner()
        .message()
        .await
        .expect("page")
        .expect("a page")
        .documents;
    let keys: Vec<&str> = documents.iter().map(|d| d.document_key.as_str()).collect();
    assert_eq!(keys, ["entity-1", "entity-2", "entity-3"]);
    assert_eq!(
        h.listed_sources(TOKEN_A_INV).await,
        vec![pb::Source::Inventory as i32],
        "an inventory token lists inventory, by default"
    );
    // An administrator's default listing has both families, each source in
    // its own collection only.
    let listed = h
        .admin
        .list_indexes(pb::ListIndexesRequest {
            project_id: guid(PROJECT_A),
            source: 0,
        })
        .await
        .expect("admin list")
        .into_inner()
        .indexes;
    let mine: Vec<(String, i32)> = listed
        .into_iter()
        .filter(|index| index.collection == inventory || index.collection == shared)
        .map(|index| (index.collection, index.source))
        .collect();
    assert_eq!(
        mine,
        vec![
            (shared.clone(), pb::Source::Deepwiki as i32),
            (inventory.clone(), pb::Source::Inventory as i32),
        ]
    );

    // The wiki search does not see inventory, and the inventory search not
    // the wiki.
    let wiki = h
        .search(TOKEN_A_WIKI, wiki_scope(&[NAMESPACE_A]), None)
        .await
        .expect("wiki search");
    assert!(wiki.iter().all(|p| p.source == pb::Source::Deepwiki as i32));
    assert_eq!(wiki.len(), 3);
}

/// An Inventory search reads its whole depth in one call (one exact scan);
/// a shared-family search keeps its 1000-result bound, and the depth bound
/// holds for both.
#[tokio::test]
async fn an_inventory_search_reads_its_whole_depth_in_one_call() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed_inventory().await;
    let query = [0.5, 0.5, 0.1, 0.0];
    let found = h
        .inventory_search(
            TOKEN_A_INV,
            inventory_scope(&[NAMESPACE_A]),
            query,
            10_000,
            0,
        )
        .await
        .expect("a whole-depth inventory search");
    assert_eq!(found.len(), 3);
    for (limit, offset) in [(10_001, 0), (10_000, 1)] {
        let refused = h
            .inventory_search(
                TOKEN_A_INV,
                inventory_scope(&[NAMESPACE_A]),
                query,
                limit,
                offset,
            )
            .await
            .expect_err("past the bound");
        assert_eq!(refused.code(), Code::InvalidArgument, "{limit}+{offset}");
    }
    let refused = h
        .worker
        .search(with_token(
            TOKEN_A_WIKI,
            pb::SearchRequest {
                scope: Some(wiki_scope(&[NAMESPACE_A])),
                space: Some(h.space()),
                vector: query.to_vec(),
                limit: 1001,
                ..pb::SearchRequest::default()
            },
        ))
        .await
        .expect_err("a shared-family search keeps its bound");
    assert_eq!(refused.code(), Code::InvalidArgument);
}

#[tokio::test]
async fn hybrid_search_on_inventory_is_refused() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed_inventory().await;
    let status = h
        .worker
        .hybrid_search(with_token(
            TOKEN_A_INV,
            pb::HybridSearchRequest {
                scope: Some(inventory_scope(&[NAMESPACE_A])),
                space: Some(h.space()),
                vector: vec![1.0, 0.0, 0.0, 0.0],
                text: "entity".to_owned(),
                limit: 10,
                ..pb::HybridSearchRequest::default()
            },
        ))
        .await
        .expect_err("hybrid on inventory");
    assert_eq!(status.code(), Code::InvalidArgument);
    assert!(status.message().contains("hybrid"), "{status:?}");
}

/// The source gate and the project scope hold for Inventory as for every
/// other source: no other source's token reaches it, it reaches no other
/// source, and project B cannot read, count, list, overwrite or delete A's
/// entities, with a forged project field or without.
#[tokio::test]
#[allow(clippy::too_many_lines)] // One scenario, every RPC in turn.
async fn inventory_is_isolated_by_source_and_by_project() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed_inventory().await;
    let inventory = h.inventory_collection();

    // Other sources' tokens cannot name inventory, nor inventory theirs.
    for token in [TOKEN_A, TOKEN_A_WIKI] {
        h.assert_source_refused(
            token,
            inventory_namespace(NAMESPACE_A),
            inventory_scope(&[NAMESPACE_A]),
        )
        .await;
    }
    h.assert_source_refused(
        TOKEN_A_INV,
        wiki_namespace(NAMESPACE_A),
        wiki_scope(&[NAMESPACE_A]),
    )
    .await;
    h.assert_source_refused(
        TOKEN_A_INV,
        Harness::namespace(NAMESPACE_A),
        Harness::scope(&[NAMESPACE_A]),
    )
    .await;
    assert_eq!(h.truth_in(&inventory, PROJECT_A, None).await, 3);

    // B, under A's namespace id, reads only its own entities.
    let found = h
        .inventory_search(
            TOKEN_B_INV,
            inventory_scope(&[NAMESPACE_A]),
            [1.0, 0.0, 0.0, 0.0],
            100,
            0,
        )
        .await
        .expect("b search");
    only_project(&found, PROJECT_B);
    assert!(found.iter().all(|p| p.document_key.starts_with("b-")));
    let counted = h
        .worker
        .count(with_token(
            TOKEN_B_INV,
            pb::CountRequest {
                scope: Some(inventory_scope(&[NAMESPACE_A])),
                // This test's collection: other tests' collections hold
                // points under the same projects and namespace id.
                space: Some(h.space()),
                ..pb::CountRequest::default()
            },
        ))
        .await
        .expect("b count")
        .into_inner()
        .count;
    assert_eq!(counted, 3, "B counts its own three");

    // A forged project field is refused everywhere.
    let forged = pb::Scope {
        project_id: guid(PROJECT_A),
        ..inventory_scope(&[NAMESPACE_A])
    };
    let status = h
        .inventory_search(TOKEN_B_INV, forged.clone(), [1.0, 0.0, 0.0, 0.0], 10, 0)
        .await
        .expect_err("forged search");
    assert_eq!(status.code(), Code::PermissionDenied);
    let status = h
        .worker
        .count(with_token(
            TOKEN_B_INV,
            pb::CountRequest {
                scope: Some(forged),
                ..pb::CountRequest::default()
            },
        ))
        .await
        .expect_err("forged count");
    assert_eq!(status.code(), Code::PermissionDenied);
    let status = h
        .upsert(
            TOKEN_B_INV,
            PROJECT_A,
            inventory_namespace(NAMESPACE_A),
            vec![Harness::point(
                "entity-1",
                "overwritten",
                [0.0, 0.0, 1.0, 0.0],
            )],
        )
        .await
        .expect_err("forged upsert");
    assert_eq!(status.code(), Code::PermissionDenied);
    let whole = |project_id: i64| pb::DeleteRequest {
        project_id: wire_project(project_id),
        space: None,
        namespace: Some(inventory_namespace(NAMESPACE_A)),
        selector: Some(pb::delete_request::Selector::WholeNamespace(
            pb::WholeNamespace {},
        )),
    };
    let status = h
        .worker
        .delete(with_token(TOKEN_B_INV, whole(PROJECT_A)))
        .await
        .expect_err("forged delete");
    assert_eq!(status.code(), Code::PermissionDenied);
    let status = h
        .worker
        .list_indexes(with_token(
            TOKEN_B_INV,
            pb::ListIndexesRequest {
                project_id: guid(PROJECT_A),
                source: pb::Source::Inventory as i32,
            },
        ))
        .await
        .expect_err("forged list");
    assert_eq!(status.code(), Code::PermissionDenied);

    // B's own delete of "the same" namespace removes B's entities only.
    h.worker
        .delete(with_token(TOKEN_B_INV, whole(0)))
        .await
        .expect("b delete");
    assert_eq!(h.truth_in(&inventory, PROJECT_B, None).await, 0);
    assert_eq!(h.truth_in(&inventory, PROJECT_A, None).await, 3);

    // DropProject spans the inventory family too.
    h.admin
        .drop_project(pb::DropProjectRequest {
            project_id: guid(PROJECT_A),
        })
        .await
        .expect("drop a");
    assert_eq!(h.truth_in(&inventory, PROJECT_A, None).await, 0);
    assert_eq!(h.truth_in(&h.shared_collection(), PROJECT_A, None).await, 0);
}

/// Pages of a search are disjoint, ordered, and together equal the one-shot
/// ranking, ties included; for the exact family and the shared one (whose
/// deeper pages read their payloads separately).
#[tokio::test]
#[allow(clippy::too_many_lines)] // Both families, one scenario.
async fn offset_paging_returns_disjoint_ordered_pages() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    // 23 entities; groups of identical vectors make exact score ties that
    // straddle the page cuts.
    #[allow(clippy::cast_precision_loss)]
    let points: Vec<pb::Point> = (0..23_u32)
        .map(|index| {
            let group = (index / 4) as f32;
            Harness::point(
                &format!("entity-{index:02}"),
                &format!("entity {index}"),
                [1.0, group * 0.25, 0.1, 0.0],
            )
        })
        .collect();
    h.upsert(
        TOKEN_A_INV,
        0,
        inventory_namespace(NAMESPACE_A),
        points.clone(),
    )
    .await
    .expect("inventory upsert");
    h.upsert(TOKEN_A, 0, Harness::namespace(NAMESPACE_A), points)
        .await
        .expect("toolkit upsert");
    let query = [1.0, 0.0, 0.1, 0.0];

    for (token, scope) in [
        (TOKEN_A_INV, inventory_scope(&[NAMESPACE_A])),
        (TOKEN_A, Harness::scope(&[NAMESPACE_A])),
    ] {
        let mut whole_ranking = None;
        // The one-shot ranking, read twice: the same answer every time.
        for _ in 0..2 {
            let all = h
                .inventory_search(token, scope.clone(), query, 23, 0)
                .await
                .expect("one shot");
            assert_eq!(all.len(), 23, "{token}");
            if let Some(previous) = &whole_ranking {
                assert_eq!(&all, previous, "{token}: the ranking is stable");
            }
            whole_ranking = Some(all);
        }
        let whole_ranking = whole_ranking.expect("ranking");
        for pair in whole_ranking.windows(2) {
            assert!(
                pair[0].score > pair[1].score
                    || (pair[0].score.total_cmp(&pair[1].score).is_eq() && pair[0].id < pair[1].id),
                "{token}: score desc, then id: {pair:?}"
            );
        }
        for size in [1_u32, 3, 4, 5, 7] {
            let mut paged = Vec::new();
            let mut offset = 0;
            loop {
                let page = h
                    .inventory_search(token, scope.clone(), query, size, offset)
                    .await
                    .expect("page");
                assert!(page.len() <= size as usize);
                if page.is_empty() {
                    break;
                }
                // A deeper page carries its payload like the first.
                for point in &page {
                    assert_eq!(point.project_id, guid(PROJECT_A));
                    assert!(!point.text.is_empty() && !point.document_key.is_empty());
                }
                offset += size;
                paged.extend(page);
            }
            assert_eq!(paged, whole_ranking, "{token}: pages of {size}");
            let ids: HashSet<&str> = paged.iter().map(|p| p.id.as_str()).collect();
            assert_eq!(ids.len(), paged.len(), "{token}: disjoint pages of {size}");
        }
        let status = h
            .inventory_search(token, scope.clone(), query, 1000, 9001)
            .await
            .expect_err("too deep");
        assert_eq!(status.code(), Code::InvalidArgument);
        let deepest = h
            .inventory_search(token, scope.clone(), query, 1000, 9000)
            .await
            .expect("at the bound");
        assert_eq!(deepest, [] as [elitea_vector::pb::ScoredPoint; 0]);
    }
}

// ── the GUID keys of ADR-0068 ───────────────────────────────────────────────

impl Harness {
    /// The payload of every point of `project`, read from Qdrant directly.
    async fn payloads_of(
        &self,
        project: i64,
    ) -> Vec<HashMap<String, qdrant_client::qdrant::Value>> {
        let filter =
            qdrant_client::qdrant::Filter::must([qdrant_client::qdrant::Condition::matches(
                "project_guid",
                guid(project),
            )]);
        self.qdrant
            .scroll(
                qdrant_client::qdrant::ScrollPointsBuilder::new(format!(
                    "emb_{}_{DIMENSION}",
                    self.slug
                ))
                .filter(filter)
                .limit(100)
                .with_payload(true),
            )
            .await
            .expect("scroll")
            .result
            .into_iter()
            .map(|point| point.payload)
            .collect()
    }
}

#[tokio::test]
async fn a_new_point_carries_the_project_guid_and_no_number_key() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.upsert(
        TOKEN_A,
        0,
        Harness::namespace(NAMESPACE_A),
        vec![Harness::point("a-doc-1", "alpha", [1.0, 0.0, 0.0, 0.0])],
    )
    .await
    .expect("index write");
    h.upsert(
        TOKEN_A_WIKI,
        PROJECT_A,
        wiki_namespace(NAMESPACE_B),
        vec![Harness::point("w-1", "wiki", [1.0, 0.0, 0.0, 0.0])],
    )
    .await
    .expect("wiki write");
    let payloads = h.payloads_of(PROJECT_A).await;
    assert_eq!(payloads.len(), 2);
    for payload in &payloads {
        assert_eq!(
            payload
                .get("project_guid")
                .and_then(|v| v.as_str().cloned()),
            Some(guid(PROJECT_A))
        );
        // No number key is written, and no owner key for a source whose owner
        // the request does not name.
        for name in ["project_id", "toolkit_id", "toolkit_guid", "agent_guid"] {
            assert!(!payload.contains_key(name), "{name}");
        }
    }
    assert_eq!(h.truth(PROJECT_A).await, 2);
}

#[tokio::test]
async fn the_project_guid_is_the_tenant_index_and_no_number_index_is_made() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.upsert(
        TOKEN_A,
        0,
        Harness::namespace(NAMESPACE_A),
        vec![Harness::point("a-doc-1", "alpha", [1.0, 0.0, 0.0, 0.0])],
    )
    .await
    .expect("write");
    let info = h
        .qdrant
        .collection_info(format!("emb_{}_{DIMENSION}", h.slug))
        .await
        .expect("info")
        .result
        .expect("result");
    for name in ["project_guid", "toolkit_guid"] {
        let schema = info
            .payload_schema
            .get(name)
            .unwrap_or_else(|| panic!("{name} is indexed"));
        assert_eq!(
            schema.data_type,
            qdrant_client::qdrant::PayloadSchemaType::Keyword as i32,
            "{name}"
        );
    }
    for name in ["project_id", "toolkit_id", "agent_guid"] {
        assert!(!info.payload_schema.contains_key(name), "{name}");
    }
    let tenant = info.payload_schema["project_guid"]
        .params
        .as_ref()
        .and_then(|params| params.index_params.as_ref())
        .is_some_and(|params| {
            matches!(
                params,
                qdrant_client::qdrant::payload_index_params::IndexParams::KeywordIndexParams(keyword)
                    if keyword.is_tenant == Some(true)
            )
        });
    assert!(tenant, "project_guid is the tenant index");
}

#[tokio::test]
async fn a_project_id_that_is_not_a_canonical_guid_is_refused() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed().await;
    let own = guid(PROJECT_A);
    for bad in [
        "101".to_owned(),
        guid(PROJECT_B).to_uppercase(),
        own.replace('-', ""),
        "00000000-0000-0000-0000-000000000000".to_owned(),
    ] {
        let space = h.space();
        let status = h
            .upsert_text(
                TOKEN_A,
                bad.clone(),
                space,
                Harness::namespace(NAMESPACE_A),
                vec![Harness::point("x", "x", [1.0, 0.0, 0.0, 0.0])],
            )
            .await
            .expect_err("not a canonical GUID");
        assert_eq!(status.code(), Code::InvalidArgument, "{bad}");
        let status = h
            .search(
                TOKEN_A,
                pb::Scope {
                    project_id: bad.clone(),
                    ..Harness::scope(&[NAMESPACE_A])
                },
                None,
            )
            .await
            .expect_err("not a canonical GUID");
        assert_eq!(status.code(), Code::InvalidArgument, "{bad}");
    }
    // Another project's GUID is a refusal of another kind.
    let status = h
        .search(
            TOKEN_A,
            pb::Scope {
                project_id: guid(PROJECT_B),
                ..Harness::scope(&[NAMESPACE_A])
            },
            None,
        )
        .await
        .expect_err("another project");
    assert_eq!(status.code(), Code::PermissionDenied);
}

#[tokio::test]
async fn the_key_move_calls_are_for_the_administrator_and_no_caller_can_filter_on_a_guid_key() {
    let _ = require_qdrant!();
    let mut h = harness().await.expect("harness");
    h.seed().await;
    let mut statuses = vec![
        h.worker
            .list_old_key_projects(with_token(TOKEN_A, pb::ListOldKeyProjectsRequest {}))
            .await
            .expect_err("a token cannot list"),
        h.worker
            .list_old_key_groups(with_token(TOKEN_A, pb::ListOldKeyGroupsRequest::default()))
            .await
            .expect_err("a token cannot list"),
        h.worker
            .rewrite_keys(with_token(TOKEN_A, pb::RewriteKeysRequest::default()))
            .await
            .expect_err("a token cannot move"),
        h.worker
            .purge_key_copies(with_token(TOKEN_A, pb::PurgeKeyCopiesRequest::default()))
            .await
            .expect_err("a token cannot purge"),
        h.worker
            .drop_old_keys(with_token(TOKEN_A, pb::DropOldKeysRequest::default()))
            .await
            .expect_err("a token cannot clean up"),
    ];
    // The administrator is refused a request that names no points.
    statuses.push(
        h.admin
            .rewrite_keys(pb::RewriteKeysRequest::default())
            .await
            .expect_err("no group"),
    );
    let codes: Vec<Code> = statuses.iter().map(tonic::Status::code).collect();
    assert_eq!(
        codes,
        [
            Code::PermissionDenied,
            Code::PermissionDenied,
            Code::PermissionDenied,
            Code::PermissionDenied,
            Code::PermissionDenied,
            Code::InvalidArgument,
        ]
    );
    for key in ["project_guid", "toolkit_guid", "agent_guid"] {
        let status = h
            .search(
                TOKEN_A,
                Harness::scope(&[NAMESPACE_A]),
                Some(pb::Filter {
                    must: vec![keyword(key, &guid(PROJECT_B))],
                    ..pb::Filter::default()
                }),
            )
            .await
            .expect_err("a GUID key is the service's own");
        assert_eq!(status.code(), Code::InvalidArgument, "{key}");
    }
}

// ── the move of old points to the GUID keys (ADR-0068) ─────────────────────

mod key_move {
    use std::collections::BTreeMap;

    use super::*;
    use qdrant_client::Payload;
    use qdrant_client::qdrant::{
        Condition, CountPointsBuilder, DeletePayloadPointsBuilder, Filter, SetPayloadPointsBuilder,
    };

    /// A project number that no other run of this suite uses: the Qdrant of a
    /// run outlives it.
    fn unique_number() -> String {
        let nanos = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map_or(1, |elapsed| elapsed.as_nanos());
        (nanos % 1_000_000_000_000_000 + 1).to_string()
    }

    impl Harness {
        fn collection(&self) -> String {
            format!("emb_{}_{DIMENSION}", self.slug)
        }

        /// The points that match `must`, counted in Qdrant itself.
        async fn count_of(&self, must: Vec<Condition>) -> u64 {
            self.qdrant
                .count(
                    CountPointsBuilder::new(self.collection())
                        .filter(Filter::must(must))
                        .exact(true),
                )
                .await
                .expect("count")
                .result
                .map_or(0, |result| result.count)
        }

        /// The points of a project NUMBER and a source.
        async fn old_truth(&self, number: &str, source: &str) -> u64 {
            self.count_of(vec![
                Condition::matches("project_id", number.to_owned()),
                Condition::matches("source", source.to_owned()),
            ])
            .await
        }

        /// Gives the points of `project` and `source` the keys that the release
        /// before the switch wrote: the number in `project_id`, no `project_guid`.
        async fn make_old(&self, project: i64, source: &str, number: &str) {
            let mut payload = Payload::new();
            payload.insert("project_id", number.to_owned());
            self.qdrant
                .set_payload(
                    SetPayloadPointsBuilder::new(self.collection(), payload)
                        .points_selector(Filter::must([
                            Condition::matches("project_guid", guid(project)),
                            Condition::matches("source", source.to_owned()),
                        ]))
                        .wait(true),
                )
                .await
                .expect("the number key");
            self.qdrant
                .delete_payload(
                    DeletePayloadPointsBuilder::new(
                        self.collection(),
                        vec!["project_guid".to_owned()],
                    )
                    .points_selector(Filter::must([
                        Condition::matches("project_id", number.to_owned()),
                        Condition::matches("source", source.to_owned()),
                    ]))
                    .wait(true),
                )
                .await
                .expect("no project GUID");
        }

        /// Moves one group, a page of `limit` points at a time; the points
        /// written and the number of calls.
        async fn move_group(
            &mut self,
            number: &str,
            group: &pb::OldKeyGroup,
            new_namespace_id: &str,
            limit: u32,
        ) -> (u64, u32) {
            let (mut written, mut calls, mut cursor) = (0, 0, String::new());
            loop {
                let response = self
                    .admin
                    .rewrite_keys(pb::RewriteKeysRequest {
                        project_number: number.to_owned(),
                        project_guid: guid(PROJECT_A),
                        group: Some(group.clone()),
                        new_namespace_id: new_namespace_id.to_owned(),
                        cursor: cursor.clone(),
                        limit,
                        ..pb::RewriteKeysRequest::default()
                    })
                    .await
                    .expect("a page")
                    .into_inner();
                written += response.written;
                calls += 1;
                assert!(calls < 20, "the cursor must end");
                if response.next_cursor.is_empty() {
                    return (written, calls);
                }
                cursor = response.next_cursor;
            }
        }

        async fn counts(
            &mut self,
            number: &str,
            group: &pb::OldKeyGroup,
            new_namespace_id: &str,
        ) -> (u64, u64) {
            let response = self
                .admin
                .rewrite_keys(pb::RewriteKeysRequest {
                    project_number: number.to_owned(),
                    project_guid: guid(PROJECT_A),
                    group: Some(group.clone()),
                    new_namespace_id: new_namespace_id.to_owned(),
                    check_only: true,
                    ..pb::RewriteKeysRequest::default()
                })
                .await
                .expect("counts")
                .into_inner();
            (response.old_points, response.done_points)
        }
    }

    async fn group_of(h: &mut Harness, number: &str, source: pb::Source) -> pb::OldKeyGroup {
        let listed = h
            .admin
            .list_old_key_groups(pb::ListOldKeyGroupsRequest {
                project_number: number.to_owned(),
            })
            .await
            .expect("groups")
            .into_inner();
        assert!(!listed.truncated);
        let mut groups: Vec<_> = listed
            .groups
            .into_iter()
            .filter(|group| group.source == source as i32)
            .collect();
        assert_eq!(groups.len(), 1, "one group of {source:?}");
        groups.remove(0)
    }

    /// The points of [`NAMESPACE_B`] that a hybrid search for "other" finds.
    async fn hybrid_other(h: &mut Harness) -> Vec<pb::ScoredPoint> {
        h.worker
            .hybrid_search(with_token(
                TOKEN_A_WIKI,
                pb::HybridSearchRequest {
                    scope: Some(wiki_scope(&[NAMESPACE_B])),
                    space: Some(h.space()),
                    vector: vec![0.0, 0.0, 1.0, 0.0],
                    text: "other".to_owned(),
                    limit: 10,
                    ..pb::HybridSearchRequest::default()
                },
            ))
            .await
            .expect("hybrid")
            .into_inner()
            .points
    }

    #[tokio::test]
    async fn old_points_move_with_their_vectors_and_the_old_points_stay_until_the_clean_up() {
        let _ = require_qdrant!();
        let mut h = harness().await.expect("harness");
        h.seed_both_sources().await;
        let number = unique_number();
        h.make_old(PROJECT_A, "deepwiki", &number).await;
        h.make_old(PROJECT_A, "toolkit_index", &number).await;
        // The platform reads nothing of them now.
        assert_eq!(h.truth(PROJECT_A).await, 0);

        let projects = h
            .admin
            .list_old_key_projects(pb::ListOldKeyProjectsRequest {})
            .await
            .expect("projects")
            .into_inner();
        let listed = projects
            .projects
            .iter()
            .find(|project| project.project_number == number)
            .expect("the project is listed");
        assert_eq!(listed.points, 4);
        // The collection was made by this release, which has no index on the old
        // key; the listing made it, so the facet could count.
        assert!(
            indexed_fields(&h.qdrant, &h.collection())
                .await
                .contains("project_id")
        );

        // A wiki is copied under its new namespace, one point a call.
        let wiki = group_of(&mut h, &number, pb::Source::Deepwiki).await;
        assert_eq!(
            (wiki.namespace_id.as_str(), wiki.points),
            (NAMESPACE_A, 2),
            "the group is listed by its old namespace"
        );
        assert_eq!(h.counts(&number, &wiki, NAMESPACE_B).await, (2, 0));
        let (written, calls) = h.move_group(&number, &wiki, NAMESPACE_B, 1).await;
        assert_eq!((written, calls), (2, 2));
        assert_eq!(h.counts(&number, &wiki, NAMESPACE_B).await, (2, 2));
        // The old points are as they were; the copies are the platform's.
        assert_eq!(h.old_truth(&number, "deepwiki").await, 2);
        assert_eq!(h.truth_of(PROJECT_A, "deepwiki").await, 2);

        // The copies answer a search by vector and by text: the vector was kept
        // and the BM25 vector was made again from the text.
        let found = h
            .search(TOKEN_A_WIKI, wiki_scope(&[NAMESPACE_B]), None)
            .await
            .expect("the new namespace");
        assert_eq!(found.len(), 2);
        assert_eq!(found[0].document_key, "doc-1");
        assert!(found[0].score > 0.99, "{}", found[0].score);
        assert!(found.iter().all(|point| point.namespace_id == NAMESPACE_B));
        let hybrid = hybrid_other(&mut h).await;
        assert_eq!(hybrid[0].document_key, "doc-2");

        // A repeat writes the same points.
        h.move_group(&number, &wiki, NAMESPACE_B, 512).await;
        assert_eq!(h.truth_of(PROJECT_A, "deepwiki").await, 2);

        // A toolkit index keeps its namespace and gets its project GUID where it is.
        let index = group_of(&mut h, &number, pb::Source::ToolkitIndex).await;
        assert_eq!(h.counts(&number, &index, "").await, (2, 0));
        assert_eq!(h.move_group(&number, &index, "", 512).await, (2, 1));
        assert_eq!(h.counts(&number, &index, "").await, (2, 2));
        assert_eq!(h.truth_of(PROJECT_A, "toolkit_index").await, 2);

        // The copies of an earlier attempt are removed before a new one, and
        // the old points are not touched.
        h.admin
            .purge_key_copies(pb::PurgeKeyCopiesRequest {
                project_guid: guid(PROJECT_A),
            })
            .await
            .expect("purge");
        assert_eq!(h.truth_of(PROJECT_A, "deepwiki").await, 0);
        assert_eq!(h.old_truth(&number, "deepwiki").await, 2);
        assert_eq!(
            h.truth_of(PROJECT_A, "toolkit_index").await,
            2,
            "a point that holds a number key is not a copy"
        );
        // With no copy the old points are not deleted, whoever asks.
        let refused = h
            .admin
            .drop_old_keys(pb::DropOldKeysRequest {
                project_number: number.clone(),
                group: Some(wiki.clone()),
                project_guid: guid(PROJECT_A),
            })
            .await
            .expect_err("no copy");
        assert_eq!(refused.code(), Code::FailedPrecondition);
        assert_eq!(h.old_truth(&number, "deepwiki").await, 2);
        h.move_group(&number, &wiki, NAMESPACE_B, 512).await;
        assert_eq!(h.truth_of(PROJECT_A, "deepwiki").await, 2);

        // The clean-up deletes the old wiki points and only strips the number
        // keys of the toolkit index, whose points are the live ones.
        for group in [&wiki, &index] {
            h.admin
                .drop_old_keys(pb::DropOldKeysRequest {
                    project_number: number.clone(),
                    group: Some(group.clone()),
                    project_guid: guid(PROJECT_A),
                })
                .await
                .expect("clean up");
        }
        assert_eq!(h.old_truth(&number, "deepwiki").await, 0);
        assert_eq!(h.old_truth(&number, "toolkit_index").await, 0);
        assert_eq!(h.truth_of(PROJECT_A, "deepwiki").await, 2);
        assert_eq!(h.truth_of(PROJECT_A, "toolkit_index").await, 2);
    }

    /// The numbers that Alice and Bob had before the switch.
    const ALICE_OWNER: &str = "user:11";
    const BOB_OWNER: &str = "user:12";
    const BOB: &str = "00000000-0000-0000-0000-000000000012";
    const TOOLKIT_NUMBER: &str = "41";

    impl Harness {
        /// Gives the memory points of [`PROJECT_A`] that `owner` holds the owner
        /// `old_owner`, and the toolkit's number.
        async fn make_owner_old(&self, owner: &str, old_owner: &str) {
            let mut payload = Payload::new();
            payload.insert("owner", old_owner.to_owned());
            payload.insert("toolkit_id", TOOLKIT_NUMBER.to_owned());
            self.qdrant
                .set_payload(
                    SetPayloadPointsBuilder::new(self.collection(), payload)
                        .points_selector(Filter::must([
                            Condition::matches("project_guid", guid(PROJECT_A)),
                            Condition::matches("source", "memory".to_owned()),
                            Condition::matches("owner", owner.to_owned()),
                        ]))
                        .wait(true),
                )
                .await
                .expect("the old owner");
        }

        /// The memory groups of a project number, by owner.
        async fn memory_groups(&mut self, number: &str) -> BTreeMap<String, pb::OldKeyGroup> {
            let listed = self
                .admin
                .list_old_key_groups(pb::ListOldKeyGroupsRequest {
                    project_number: number.to_owned(),
                })
                .await
                .expect("groups")
                .into_inner();
            assert!(!listed.truncated);
            listed
                .groups
                .into_iter()
                .filter(|group| group.source == pb::Source::Memory as i32)
                .map(|group| (group.owner.clone(), group))
                .collect()
        }

        /// One call for a memory group, which goes to [`NAMESPACE_M2`].
        async fn move_memory(
            &mut self,
            number: &str,
            group: &pb::OldKeyGroup,
            user_guid: &str,
            check_only: bool,
        ) -> Result<pb::RewriteKeysResponse, tonic::Status> {
            self.admin
                .rewrite_keys(pb::RewriteKeysRequest {
                    project_number: number.to_owned(),
                    project_guid: guid(PROJECT_A),
                    group: Some(group.clone()),
                    new_namespace_id: NAMESPACE_M2.to_owned(),
                    toolkit_number: TOOLKIT_NUMBER.to_owned(),
                    toolkit_guid: guid(TOOLKIT_M),
                    user_guid: user_guid.to_owned(),
                    check_only,
                    ..pb::RewriteKeysRequest::default()
                })
                .await
                .map(tonic::Response::into_inner)
        }

        /// The texts of the memories that `token` finds in [`NAMESPACE_M2`].
        async fn moved_texts(&mut self, token: &str, scope: i32) -> Vec<String> {
            self.memory_search(token, scope, NAMESPACE_M2)
                .await
                .expect("search")
                .into_iter()
                .map(|point| point.text)
                .collect()
        }
    }

    /// Alice's, Bob's and the project's memory as the release before the switch
    /// wrote them; the project number they are under.
    async fn old_memory(h: &mut Harness) -> String {
        h.seed_memory().await;
        let number = unique_number();
        h.make_owner_old(&format!("user:{ALICE}"), ALICE_OWNER)
            .await;
        h.make_owner_old(&format!("user:{BOB}"), BOB_OWNER).await;
        h.make_owner_old("project", "project").await;
        h.make_old(PROJECT_A, "memory", &number).await;
        number
    }

    #[tokio::test]
    async fn a_person_finds_their_personal_memory_after_the_move_and_nobody_else_does() {
        let _ = require_qdrant!();
        let mut h = harness().await.expect("harness");
        let number = old_memory(&mut h).await;
        let groups = h.memory_groups(&number).await;
        assert_eq!(
            groups.keys().map(String::as_str).collect::<Vec<_>>(),
            ["project", ALICE_OWNER, BOB_OWNER],
            "one group per owner"
        );

        // Only Alice's is moved: she finds it, and Bob finds nothing.
        let alice = &groups[ALICE_OWNER];
        let moved = h
            .move_memory(&number, alice, ALICE, false)
            .await
            .expect("alice's");
        assert_eq!(moved.written, 1);
        assert_eq!(
            h.moved_texts(TOKEN_ALICE, PERSONAL).await,
            ["alice private pasta"]
        );
        assert_eq!(
            h.moved_texts(TOKEN_BOB, PERSONAL).await,
            Vec::<String>::new()
        );
        assert_eq!(
            h.moved_texts(TOKEN_BOB, PROJECT).await,
            Vec::<String>::new()
        );

        // The others follow, and each finds their own.
        for (owner, user_guid) in [(BOB_OWNER, BOB), ("project", "")] {
            h.move_memory(&number, &groups[owner], user_guid, false)
                .await
                .expect(owner);
        }
        for (token, scope, text) in [
            (TOKEN_ALICE, PERSONAL, "alice private pasta"),
            (TOKEN_BOB, PERSONAL, "bob private pasta"),
            (TOKEN_BOB, PROJECT, "team shared pasta"),
        ] {
            assert_eq!(h.moved_texts(token, scope).await, [text], "{token}");
        }

        // A second run writes the same points, and the counts are equal.
        for (owner, user_guid) in [(ALICE_OWNER, ALICE), (BOB_OWNER, BOB), ("project", "")] {
            h.move_memory(&number, &groups[owner], user_guid, false)
                .await
                .expect("again");
            let counts = h
                .move_memory(&number, &groups[owner], user_guid, true)
                .await
                .expect("counts");
            assert_eq!((counts.old_points, counts.done_points), (1, 1), "{owner}");
        }
        assert_eq!(h.truth_memory(PROJECT_A, None).await, 3);

        // The copy has the id that a write by the same person computes: a new
        // write of the key replaces it.
        h.memory_upsert(
            TOKEN_ALICE,
            PERSONAL,
            NAMESPACE_M2,
            vec![memory_point("k", 1, "alice again", [1.0, 0.0, 0.0, 0.0])],
        )
        .await
        .expect("a write after the move");
        assert_eq!(h.moved_texts(TOKEN_ALICE, PERSONAL).await, ["alice again"]);
        assert_eq!(h.old_truth(&number, "memory").await, 3, "the old ones stay");
    }

    #[tokio::test]
    async fn an_owner_that_is_not_mapped_or_cannot_be_read_is_refused_and_shown_to_nobody() {
        let _ = require_qdrant!();
        let mut h = harness().await.expect("harness");
        let number = old_memory(&mut h).await;
        // Bob's point loses its owner in one way, Alice's in another.
        h.qdrant
            .delete_payload(
                DeletePayloadPointsBuilder::new(h.collection(), vec!["owner".to_owned()])
                    .points_selector(Filter::must([
                        Condition::matches("project_id", number.clone()),
                        Condition::matches("owner", BOB_OWNER.to_owned()),
                    ]))
                    .wait(true),
            )
            .await
            .expect("no owner");
        let groups = h.memory_groups(&number).await;
        assert_eq!(
            groups
                .iter()
                .map(|(owner, group)| (owner.as_str(), group.points))
                .collect::<Vec<_>>(),
            [("", 1), ("project", 1), (ALICE_OWNER, 1)],
            "the point without an owner is listed as such"
        );
        let unreadable = pb::OldKeyGroup {
            owner: "user:alice".to_owned(),
            ..groups[ALICE_OWNER].clone()
        };
        for (group, user_guid) in [
            (&groups[ALICE_OWNER], ""),
            (&groups[ALICE_OWNER], "11"),
            (&groups[""], ""),
            (&groups[""], ALICE),
            (&unreadable, ALICE),
        ] {
            let status = h
                .move_memory(&number, group, user_guid, false)
                .await
                .expect_err("refused");
            assert_eq!(status.code(), Code::InvalidArgument, "{user_guid:?}");
        }
        assert_eq!(
            h.truth_memory(PROJECT_A, None).await,
            0,
            "nothing is copied"
        );
        for (token, scope) in [
            (TOKEN_ALICE, PERSONAL),
            (TOKEN_BOB, PERSONAL),
            (TOKEN_BOB, PROJECT),
        ] {
            assert!(h.moved_texts(token, scope).await.is_empty(), "{token}");
        }
    }

    #[tokio::test]
    async fn a_request_that_does_not_fit_its_source_is_refused_before_anything_is_read() {
        let _ = require_qdrant!();
        let mut h = harness().await.expect("harness");
        let group = pb::OldKeyGroup {
            space: Some(h.space()),
            source: pb::Source::Deepwiki as i32,
            namespace_id: NAMESPACE_A.to_owned(),
            ..pb::OldKeyGroup::default()
        };
        let refused = [
            // A wiki needs its new namespace.
            pb::RewriteKeysRequest {
                project_number: "7".to_owned(),
                project_guid: guid(PROJECT_A),
                group: Some(group.clone()),
                ..pb::RewriteKeysRequest::default()
            },
            // A number is no GUID.
            pb::RewriteKeysRequest {
                project_number: "7".to_owned(),
                project_guid: "7".to_owned(),
                group: Some(group),
                new_namespace_id: NAMESPACE_B.to_owned(),
                ..pb::RewriteKeysRequest::default()
            },
        ];
        for request in refused {
            let status = h.admin.rewrite_keys(request).await.expect_err("refused");
            assert_eq!(status.code(), Code::InvalidArgument);
        }
    }
}
