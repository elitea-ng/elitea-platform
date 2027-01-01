use elitea_object_ids::{ApplicationId, ApplicationVersionId, ProjectId};
use std::future::pending;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use tonic::{Code, Status};

use super::input_content::content_fake::{ContextAnswer, ContextCall, ContextRoutes, Routes};
use super::runtime_context::{
    AgentMemoryForgetRequest, AgentMemoryRecallRequest, AgentMemoryRememberRequest,
    ArtifactDeleteRequest, ArtifactListRequest, ArtifactReadRequest, ArtifactWriteRequest,
    DiscoveryCallPhase, DiscoveryCallRequest, DiscoveryCallVerdict, ProposeAgentProfile,
    ProposeAgentRequest, ProposeAgentSeed, RuntimeContextClient, RuntimeContextConfig,
    RuntimeContextError, WebhookGrantUseRequest,
};
use crate::agents::runtime::{NativeAgentAssemblyError, NativeAgentAssemblyErrorCode};
use crate::protocol::control::test_runtime_context_authority;

const TOKEN: &str = "ephemeral-fixture-token";

/// Answers every call with one fixed reply and records what it was asked.
struct FakeRpc {
    captured: Arc<Mutex<Vec<ContextCall>>>,
    reply: Mutex<Option<Result<Vec<u8>, Status>>>,
    hangs: bool,
}

#[tonic::async_trait]
impl ContextRoutes for FakeRpc {
    async fn answer(&self, call: ContextCall) -> Result<ContextAnswer, Status> {
        self.captured
            .lock()
            .expect("captured runtime-context calls")
            .push(call);
        if self.hangs {
            return pending().await;
        }
        self.reply
            .lock()
            .expect("runtime-context reply")
            .take()
            .expect("one runtime-context reply")
            .map(ContextAnswer::Json)
    }
}

fn config(deadline: Duration, max_response_bytes: usize) -> RuntimeContextConfig {
    RuntimeContextConfig {
        origin: "https://CONTENT.internal:443".to_owned(),
        deadline,
        max_response_bytes,
        max_application_response_bytes: 1024 * 1024,
        max_attachment_response_bytes: 1024 * 1024,
        max_artifact_response_bytes: 2 * 1024 * 1024,
    }
}

/// The canonical GUID text of test object number `n`.
fn guid_text(n: u128) -> String {
    format!("00000000-0000-0000-0000-{n:012}")
}

fn body(project_id: u128, token: &str) -> String {
    serde_json::json!({
        "schema_version": "elitea.runtime.elitea-client-token.v1",
        "project_id": guid_text(project_id),
        "token": token,
    })
    .to_string()
}

fn application_body(project_id: u128, application_id: u128, version_id: u128) -> String {
    serde_json::json!({
        "schema_version": "elitea.runtime.application-version.v1",
        "project_id": guid_text(project_id),
        "application_id": guid_text(application_id),
        "version_id": guid_text(version_id),
        "version_details": {
            "agent_type": "agent",
            "instructions": "Use the configured tools.",
            "llm_settings": {"model_name": "gpt-4o-mini"},
            "tools": []
        }
    })
    .to_string()
}

#[allow(
    clippy::unnecessary_wraps,
    reason = "a fixture reply is the Result the fake service answers with"
)]
fn ok(raw: &str) -> Result<Vec<u8>, Status> {
    Ok(raw.as_bytes().to_vec())
}

/// The call the default authority makes on `route`, as the service sees it.
fn expected_call(route: &str, accept_fields: &[&str]) -> ContextCall {
    ContextCall {
        route: route.to_owned(),
        execution_id: "execution-one".to_owned(),
        generation: 2,
        claim: "claim-1".to_owned(),
        fence: vec![b'f'; 32],
        body: Vec::new(),
        accept_fields: accept_fields
            .iter()
            .map(|field| (*field).to_owned())
            .collect(),
    }
}

fn fake_client(
    reply: Result<Vec<u8>, Status>,
    deadline: Duration,
    max_response_bytes: usize,
) -> (RuntimeContextClient, Arc<Mutex<Vec<ContextCall>>>) {
    let captured = Arc::new(Mutex::new(Vec::new()));
    let client = RuntimeContextClient::with_rpc(
        Routes(FakeRpc {
            captured: Arc::clone(&captured),
            reply: Mutex::new(Some(reply)),
            hangs: false,
        }),
        config(deadline, max_response_bytes),
    )
    .expect("runtime-context client");
    (client, captured)
}

fn idle_rpc() -> Routes<FakeRpc> {
    Routes(FakeRpc {
        captured: Arc::new(Mutex::new(Vec::new())),
        reply: Mutex::new(None),
        hangs: false,
    })
}

#[tokio::test(flavor = "current_thread")]
async fn authorized_claim_redeems_under_its_scope_and_claim_metadata() {
    let raw = body(17, TOKEN);
    let (client, captured) = fake_client(ok(&raw), Duration::from_secs(1), 32 * 1_024);

    let context = client
        .redeem(&test_runtime_context_authority())
        .await
        .expect("claim-scoped runtime context");

    assert_eq!(context.project_id(), ProjectId::from_test_number(17));
    assert_eq!(context.token(), TOKEN);
    assert_eq!(
        *captured.lock().expect("captured call"),
        [expected_call(
            "elitea-client-token",
            &[
                "workspace",
                "browser",
                "internal-run-token",
                "console-assistant-grant"
            ]
        )]
    );
}

#[tokio::test(flavor = "current_thread")]
async fn exact_child_identity_uses_the_claim_bound_platform_call_once() {
    let raw = application_body(17, 31, 41);
    let (client, captured) = fake_client(ok(&raw), Duration::from_secs(1), 32 * 1_024);
    let authority = test_runtime_context_authority();

    let resolved = client
        .load_application_version(
            &authority,
            ApplicationId::from_test_number(31),
            ApplicationVersionId::from_test_number(41),
        )
        .await
        .expect("claim-bound child version");

    assert_eq!(
        resolved.application_id(),
        ApplicationId::from_test_number(31)
    );
    assert_eq!(
        resolved.version_id(),
        ApplicationVersionId::from_test_number(41)
    );
    assert!(resolved.saved_agent_fingerprint().is_none());
    assert_eq!(
        resolved
            .into_version_details()
            .get("agent_type")
            .and_then(serde_json::Value::as_str),
        Some("agent")
    );
    assert_eq!(
        *captured.lock().expect("captured call"),
        [expected_call(
            "applications/00000000-0000-0000-0000-000000000031/versions/00000000-0000-0000-0000-000000000041",
            &[]
        )]
    );
}

#[tokio::test(flavor = "current_thread")]
async fn runtime_context_parses_valid_internal_run_token_and_rejects_malformed() {
    let valid_raw = serde_json::json!({
        "schema_version": "elitea.runtime.elitea-client-token.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "token": TOKEN,
        "internal_run_token": "eio1.payload.sig"
    })
    .to_string();
    let (client, _) = fake_client(ok(&valid_raw), Duration::from_secs(1), 32 * 1_024);
    let context = client
        .redeem(&test_runtime_context_authority())
        .await
        .expect("valid internal_run_token should redeem");
    assert_eq!(
        context
            .internal_run_token()
            .expect("internal_run_token")
            .expose(),
        "eio1.payload.sig"
    );

    let invalid_raw = serde_json::json!({
        "schema_version": "elitea.runtime.elitea-client-token.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "token": TOKEN,
        "internal_run_token": "not-an-eio1-token"
    })
    .to_string();
    let (bad_client, _) = fake_client(ok(&invalid_raw), Duration::from_secs(1), 32 * 1_024);
    let err = bad_client
        .redeem(&test_runtime_context_authority())
        .await
        .err()
        .expect("non-eio1 internal_run_token must fail closed");
    assert!(
        matches!(err, RuntimeContextError::AuthorizationFailed(_)),
        "unexpected error: {err:?}"
    );
}

#[tokio::test(flavor = "current_thread")]
async fn saved_agent_fingerprint_uses_only_the_authenticated_top_level_digest() {
    let mut raw: serde_json::Value = serde_json::from_str(&application_body(17, 31, 41)).unwrap();
    raw["frozen_definition_sha256"] = serde_json::json!("12".repeat(32));
    raw["version_details"]["meta"] =
        serde_json::json!({"frozen_definition_sha256":"34".repeat(32)});
    let (client, _) = fake_client(ok(&raw.to_string()), Duration::from_secs(1), 32 * 1_024);
    let loaded = client
        .load_application_version(
            &test_runtime_context_authority(),
            ApplicationId::from_test_number(31),
            ApplicationVersionId::from_test_number(41),
        )
        .await
        .unwrap();
    let fingerprint = loaded.saved_agent_fingerprint().unwrap();
    assert_eq!(
        fingerprint.application_id(),
        ApplicationId::from_test_number(31)
    );
    assert_eq!(
        fingerprint.version_id(),
        ApplicationVersionId::from_test_number(41)
    );
    assert_eq!(fingerprint.definition_digest(), [0x12; 32]);
}

#[tokio::test(flavor = "current_thread")]
async fn legacy_response_cannot_mint_fingerprint_from_editable_version_metadata() {
    let mut raw: serde_json::Value = serde_json::from_str(&application_body(17, 31, 41)).unwrap();
    raw["version_details"]["frozen_definition_sha256"] = serde_json::json!("12".repeat(32));
    raw["version_details"]["meta"] =
        serde_json::json!({"frozen_definition_sha256":"34".repeat(32)});
    let (client, _) = fake_client(ok(&raw.to_string()), Duration::from_secs(1), 32 * 1_024);
    let loaded = client
        .load_application_version(
            &test_runtime_context_authority(),
            ApplicationId::from_test_number(31),
            ApplicationVersionId::from_test_number(41),
        )
        .await
        .unwrap();
    assert!(loaded.saved_agent_fingerprint().is_none());
}

#[tokio::test(flavor = "current_thread")]
async fn present_saved_agent_fingerprint_requires_exact_lowercase_hex() {
    for digest in [
        serde_json::Value::Null,
        serde_json::json!(42),
        serde_json::json!([]),
        serde_json::json!(""),
        serde_json::json!("12".repeat(31)),
        serde_json::json!("12".repeat(33)),
        serde_json::json!("AB".repeat(32)),
        serde_json::json!("gg".repeat(32)),
        serde_json::json!(format!(" {}", "12".repeat(32))),
        serde_json::json!(format!("sha256:{}", "12".repeat(32))),
        serde_json::json!("é".repeat(32)),
    ] {
        let mut raw: serde_json::Value =
            serde_json::from_str(&application_body(17, 31, 41)).unwrap();
        raw["frozen_definition_sha256"] = digest;
        let (client, _) = fake_client(ok(&raw.to_string()), Duration::from_secs(1), 32 * 1_024);
        assert!(matches!(
            client
                .load_application_version(
                    &test_runtime_context_authority(),
                    ApplicationId::from_test_number(31),
                    ApplicationVersionId::from_test_number(41)
                )
                .await,
            Err(RuntimeContextError::InvalidResponse(_))
        ));
    }
}

#[tokio::test(flavor = "current_thread")]
async fn saved_agent_fingerprint_preserves_opaque_digest_across_credential_redemption() {
    let mut observed = Vec::new();
    for credential in ["first-fixture-token", "refreshed-fixture-token"] {
        let mut raw: serde_json::Value =
            serde_json::from_str(&application_body(17, 31, 41)).unwrap();
        raw["frozen_definition_sha256"] = serde_json::json!("12".repeat(32));
        raw["version_details"]["tools"] = serde_json::json!([
            {"settings":{"headers":{"Authorization":credential}}}
        ]);
        let (client, _) = fake_client(ok(&raw.to_string()), Duration::from_secs(1), 32 * 1_024);
        let loaded = client
            .load_application_version(
                &test_runtime_context_authority(),
                ApplicationId::from_test_number(31),
                ApplicationVersionId::from_test_number(41),
            )
            .await
            .unwrap();
        observed.push(loaded.saved_agent_fingerprint().unwrap());
    }
    assert!(observed[0] == observed[1]);
}

#[tokio::test(flavor = "current_thread")]
async fn saved_agent_fingerprint_keeps_claim_bound_identity_validation() {
    for (project, application, version) in [(18, 31, 41), (17, 32, 41), (17, 31, 42)] {
        let mut raw: serde_json::Value =
            serde_json::from_str(&application_body(project, application, version)).unwrap();
        raw["frozen_definition_sha256"] = serde_json::json!("12".repeat(32));
        let (client, _) = fake_client(ok(&raw.to_string()), Duration::from_secs(1), 32 * 1_024);
        assert!(matches!(
            client
                .load_application_version(
                    &test_runtime_context_authority(),
                    ApplicationId::from_test_number(31),
                    ApplicationVersionId::from_test_number(41)
                )
                .await,
            Err(RuntimeContextError::AuthorizationFailed(_))
        ));
    }
}

#[tokio::test(flavor = "current_thread")]
async fn saved_agent_fingerprint_accepts_the_main_public_definition_vector() {
    #[derive(serde::Deserialize)]
    #[serde(deny_unknown_fields)]
    struct Fixture {
        schema_version: String,
        domain_utf8: String,
        project_id: String,
        application_id: ApplicationId,
        version_id: ApplicationVersionId,
        frozen_pre_redemption_json: String,
        frozen_pre_redemption_length: usize,
        frozen_definition_sha256: String,
    }
    let fixture: Fixture = serde_json::from_str(include_str!(concat!(
        env!("CARGO_MANIFEST_DIR"),
        "/tests/fixtures/saved-agent-fingerprint-v1.json"
    )))
    .unwrap();
    assert_eq!(
        fixture.schema_version,
        "elitea.runtime.application-definition-digest.fixture.v1"
    );
    assert_eq!(
        fixture.domain_utf8,
        "elitea.runtime.application-definition.v2\0"
    );
    assert_eq!(
        fixture.frozen_pre_redemption_json.len(),
        fixture.frozen_pre_redemption_length
    );
    let details: serde_json::Value =
        serde_json::from_str(&fixture.frozen_pre_redemption_json).unwrap();
    let raw = serde_json::json!({
        "schema_version":"elitea.runtime.application-version.v1",
        "project_id":fixture.project_id,
        "application_id":fixture.application_id,
        "version_id":fixture.version_id,
        "version_details":details,
        "frozen_definition_sha256":fixture.frozen_definition_sha256,
    });
    let (client, _) = fake_client(ok(&raw.to_string()), Duration::from_secs(1), 32 * 1_024);
    let loaded = client
        .load_application_version(
            &test_runtime_context_authority(),
            fixture.application_id,
            fixture.version_id,
        )
        .await
        .unwrap();
    let fingerprint = loaded.saved_agent_fingerprint().unwrap();
    assert_eq!(
        fingerprint.application_id(),
        ApplicationId::from_test_number(31)
    );
    assert_eq!(
        fingerprint.version_id(),
        ApplicationVersionId::from_test_number(41)
    );
    assert_eq!(
        fingerprint.definition_digest(),
        [
            0x78, 0xf8, 0xb1, 0x27, 0x10, 0xe9, 0xd9, 0x4c, 0xbd, 0xbe, 0x52, 0x83, 0xeb, 0x6d,
            0xc2, 0x39, 0x92, 0xb1, 0xe0, 0x77, 0x31, 0x4c, 0x47, 0x91, 0xb3, 0xa7, 0x47, 0x58,
            0x64, 0xaf, 0x9f, 0x8d,
        ]
    );
}

#[tokio::test(flavor = "current_thread")]
async fn syntactically_valid_zero_definition_digest_remains_opaque() {
    let mut raw: serde_json::Value = serde_json::from_str(&application_body(17, 31, 41)).unwrap();
    raw["frozen_definition_sha256"] = serde_json::json!("0".repeat(64));
    let (client, _) = fake_client(ok(&raw.to_string()), Duration::from_secs(1), 32 * 1_024);
    let loaded = client
        .load_application_version(
            &test_runtime_context_authority(),
            ApplicationId::from_test_number(31),
            ApplicationVersionId::from_test_number(41),
        )
        .await
        .unwrap();
    assert_eq!(
        loaded
            .saved_agent_fingerprint()
            .unwrap()
            .definition_digest(),
        [0; 32]
    );
}

#[tokio::test(flavor = "current_thread")]
async fn child_identity_and_materialized_response_are_exact_and_bounded() {
    let authority = test_runtime_context_authority();
    let raw = application_body(17, 31, 41);
    for (application_id, version_id) in [
        (
            ApplicationId::default(),
            ApplicationVersionId::from_test_number(41),
        ),
        (
            ApplicationId::from_test_number(31),
            ApplicationVersionId::default(),
        ),
    ] {
        let (client, captured) = fake_client(ok(&raw), Duration::from_secs(1), 32 * 1_024);
        assert!(
            client
                .load_application_version(&authority, application_id, version_id)
                .await
                .is_err()
        );
        assert!(captured.lock().expect("captured call").is_empty());
    }

    for raw in [
        application_body(18, 31, 41),
        application_body(17, 32, 41),
        application_body(17, 31, 42),
        r#"{"schema_version":"elitea.runtime.application-version.v1","project_id": "00000000-0000-0000-0000-000000000017","application_id": "00000000-0000-0000-0000-000000000031","version_id": "00000000-0000-0000-0000-000000000041","version_details":{},"extra":true}"#.to_owned(),
    ] {
        let (client, _) = fake_client(ok(&raw), Duration::from_secs(1), 32 * 1_024);
        assert!(
            client
                .load_application_version(&authority, ApplicationId::from_test_number(31), ApplicationVersionId::from_test_number(41))
                .await
                .is_err()
        );
    }
}

/// A deleted child version must fail the turn once, not look transient.
///
/// Main answers `NotFound` for an agent/version pair the claim was allowed to
/// read but that no longer exists, and keeps it distinct from the
/// `PermissionDenied` it uses for a rejected claim
/// (`internal/infra/storage/content_server.go`). Collapsing it into
/// `dependency_unavailable` made a DELETED reference retryable, so a parent
/// whose child version was removed spent its whole retry budget on a failure
/// whose reason was already known.
#[tokio::test(flavor = "current_thread")]
async fn a_deleted_nested_application_version_is_terminal_and_not_retryable() {
    let (client, _) = fake_client(
        Err(Status::not_found("deleted")),
        Duration::from_secs(1),
        32 * 1_024,
    );

    let Err(error) = client
        .load_application_version(
            &test_runtime_context_authority(),
            ApplicationId::from_test_number(31),
            ApplicationVersionId::from_test_number(41),
        )
        .await
    else {
        panic!("a nested application version main no longer has must fail")
    };

    assert_eq!(error.code(), "runtime_context.not_found");
    assert!(!error.retryable());
    let mapped = NativeAgentAssemblyError::from(error);
    assert_eq!(mapped.code(), NativeAgentAssemblyErrorCode::InvalidInput);
    assert!(!mapped.retryable());
}

/// An administrator stopped the saved agent: Main refuses to serve its
/// definition (`FailedPrecondition`). That is its own, terminal answer, so the
/// assembly leaves the sub-agent out instead of failing the parent or
/// retrying a refusal that will not change.
#[tokio::test(flavor = "current_thread")]
async fn a_suspended_nested_application_is_refused_and_not_retryable() {
    let (client, _) = fake_client(
        Err(Status::failed_precondition("suspended")),
        Duration::from_secs(1),
        32 * 1_024,
    );

    let Err(error) = client
        .load_application_version(
            &test_runtime_context_authority(),
            ApplicationId::from_test_number(31),
            ApplicationVersionId::from_test_number(41),
        )
        .await
    else {
        panic!("a suspended nested application must be refused")
    };

    assert_eq!(error.code(), "runtime_context.rejected");
    assert!(!error.retryable());
    let mapped = crate::agents::application_tools::definition_read_error(error);
    assert!(crate::agents::application_tools::is_suspended_child(
        &mapped
    ));
    assert!(!mapped.retryable());
}

#[tokio::test(flavor = "current_thread")]
async fn refusals_map_to_the_variants_the_http_statuses_produced() {
    for (code, expected_code, retryable) in [
        (
            Code::Unauthenticated,
            "runtime_context.authorization_failed",
            false,
        ),
        (
            Code::PermissionDenied,
            "runtime_context.authorization_failed",
            false,
        ),
        (Code::NotFound, "runtime_context.not_found", false),
        (Code::Unimplemented, "runtime_context.not_found", false),
        (
            Code::FailedPrecondition,
            "runtime_context.dependency_unavailable",
            true,
        ),
        (
            Code::Aborted,
            "runtime_context.dependency_unavailable",
            true,
        ),
        (
            Code::Internal,
            "runtime_context.dependency_unavailable",
            true,
        ),
        (
            Code::Unavailable,
            "runtime_context.dependency_unavailable",
            true,
        ),
        (Code::DeadlineExceeded, "runtime_context.timeout", true),
    ] {
        let (client, _) = fake_client(
            Err(Status::new(code, "refused")),
            Duration::from_secs(1),
            32 * 1_024,
        );
        let Err(error) = client.redeem(&test_runtime_context_authority()).await else {
            panic!("a refused runtime context must fail")
        };
        assert_eq!(error.code(), expected_code, "{code:?}");
        assert_eq!(error.retryable(), retryable, "{code:?}");
    }
}

#[tokio::test(flavor = "current_thread")]
async fn response_documents_are_bounded() {
    let raw = body(17, TOKEN);
    let (client, _) = fake_client(ok(&raw), Duration::from_secs(1), raw.len() - 1);
    assert!(matches!(
        client.redeem(&test_runtime_context_authority()).await,
        Err(RuntimeContextError::ResourceExhausted(_))
    ));
    let (client, _) = fake_client(ok(""), Duration::from_secs(1), 32 * 1_024);
    assert!(matches!(
        client.redeem(&test_runtime_context_authority()).await,
        Err(RuntimeContextError::ResourceExhausted(_))
    ));
}

#[tokio::test(flavor = "current_thread")]
async fn unique_schema_project_and_secret_shape_are_authoritative() {
    for raw in [
        r#"{"schema_version":"elitea.runtime.elitea-client-token.v1","project_id": "00000000-0000-0000-0000-000000000017","project_id": "00000000-0000-0000-0000-000000000017","token":"fixture"}"#.to_owned(),
        r#"{"schema_version":"elitea.runtime.elitea-client-token.v1","project_id": "00000000-0000-0000-0000-000000000017","token":"fixture","extra":true}"#.to_owned(),
        body(18, TOKEN),
        body(17, "bad\ncredential"),
        r#"{"schema_version":"wrong","project_id": "00000000-0000-0000-0000-000000000017","token":"fixture"}"#.to_owned(),
    ] {
        let (client, _) = fake_client(ok(&raw), Duration::from_secs(1), 32 * 1_024);
        assert!(
            client
                .redeem(&test_runtime_context_authority())
                .await
                .is_err()
        );
    }
}

#[tokio::test(flavor = "current_thread")]
async fn timeout_transport_and_errors_are_bounded_and_redacted() {
    let client = RuntimeContextClient::with_rpc(
        Routes(FakeRpc {
            captured: Arc::new(Mutex::new(Vec::new())),
            reply: Mutex::new(None),
            hangs: true,
        }),
        config(Duration::from_millis(20), 32 * 1_024),
    )
    .expect("runtime-context client");
    let Err(error) = client.redeem(&test_runtime_context_authority()).await else {
        panic!("stalled runtime context must time out")
    };
    assert_eq!(error.code(), "runtime_context.timeout");
    assert!(error.retryable());

    let (client, _) = fake_client(
        Err(Status::unavailable(format!("{TOKEN} ZmZm"))),
        Duration::from_secs(1),
        32 * 1_024,
    );
    let Err(error) = client.redeem(&test_runtime_context_authority()).await else {
        panic!("unavailable runtime context must fail")
    };
    assert_eq!(error.code(), "runtime_context.dependency_unavailable");
    assert!(error.retryable());
    let rendered = format!("{error:?} {error}");
    assert!(!rendered.contains(TOKEN));
    assert!(!rendered.contains("ZmZm"));
}

#[test]
fn configuration_bounds_and_origin_canonicalization_match_worker_policy() {
    for origin in [
        "http://content.internal",
        "https://user@content.internal",
        "https://content.internal/path",
        "https://content.internal?query=1",
    ] {
        let result = RuntimeContextClient::with_rpc(
            idle_rpc(),
            RuntimeContextConfig {
                origin: origin.to_owned(),
                deadline: Duration::from_secs(1),
                max_response_bytes: 32 * 1_024,
                max_application_response_bytes: 1_024 * 1_024,
                max_attachment_response_bytes: 1_024 * 1_024,
                max_artifact_response_bytes: 2 * 1_024 * 1_024,
            },
        );
        assert!(matches!(
            result,
            Err(RuntimeContextError::InvalidConfiguration(_))
        ));
    }

    for (deadline, maximum) in [
        (Duration::ZERO, 1),
        (Duration::from_secs(301), 1),
        (Duration::from_secs(1), 0),
        (Duration::from_secs(1), 32 * 1_024 + 1),
    ] {
        let result = RuntimeContextClient::with_rpc(idle_rpc(), config(deadline, maximum));
        assert!(matches!(
            result,
            Err(RuntimeContextError::InvalidConfiguration(_))
        ));
    }
}

#[test]
fn runtime_context_failures_preserve_terminal_taxonomy() {
    for (error, expected) in [
        (
            RuntimeContextError::InvalidConfiguration("fixture"),
            NativeAgentAssemblyErrorCode::InvalidConfiguration,
        ),
        (
            RuntimeContextError::InvalidResponse("fixture"),
            NativeAgentAssemblyErrorCode::InvalidInput,
        ),
        (
            RuntimeContextError::ResourceExhausted("fixture"),
            NativeAgentAssemblyErrorCode::ResourceExhausted,
        ),
        (
            RuntimeContextError::AuthorizationFailed("fixture"),
            NativeAgentAssemblyErrorCode::AuthorizationFailed,
        ),
        (
            RuntimeContextError::NotFound("fixture"),
            NativeAgentAssemblyErrorCode::InvalidInput,
        ),
        (
            RuntimeContextError::Timeout("fixture"),
            NativeAgentAssemblyErrorCode::DependencyUnavailable,
        ),
    ] {
        let mapped = NativeAgentAssemblyError::from(error);
        assert_eq!(mapped.code(), expected);
    }
}

// ─────────────────────────────────────────────────────────────────────────────
// The `artifact` toolkit family's four calls (#906)
// ─────────────────────────────────────────────────────────────────────────────

fn artifact_read_body(project_id: u128, content: &str, over_limit: bool) -> String {
    serde_json::json!({
        "schema_version": "elitea.runtime.artifact-read.v1",
        "project_id": guid_text(project_id),
        "bucket": "agent-artifacts",
        "name": "reports/one.txt",
        "media_type": "text/plain",
        "byte_length": content.len(),
        "char_length": if over_limit { 300_000 } else { content.chars().count() },
        "total_lines": 4_167,
        "max_chars": 200_000,
        "over_limit": over_limit,
        "content": content,
    })
    .to_string()
}

/// Each of the four operations is its own RPC under one claim contract, and
/// each carries a DOCUMENT — the bucket, the key and the content travel in
/// it, not beside it.
#[tokio::test(flavor = "current_thread")]
async fn artifact_operations_use_one_claim_bound_call_each() {
    let raw = serde_json::json!({
        "schema_version": "elitea.runtime.artifact-list.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "bucket": "agent-artifacts",
        "files": [{
            "name": "reports/one.txt",
            "byte_length": 4,
            "media_type": "text/plain",
            "modified_at": "2026-09-20T10:00:00Z",
        }],
        "truncated": false,
    })
    .to_string();
    let (client, captured) = fake_client(ok(&raw), Duration::from_secs(1), 32 * 1_024);

    let listed = client
        .list_artifacts(
            &test_runtime_context_authority(),
            &ArtifactListRequest {
                bucket: "agent-artifacts".to_owned(),
                prefix: "reports/".to_owned(),
                recursive: true,
                limit: 200,
                bucket_only: false,
            },
        )
        .await
        .expect("claim-bound artifact listing");

    assert_eq!(listed.files.len(), 1);
    assert_eq!(listed.files[0].name, "reports/one.txt");
    let captured = captured.lock().expect("captured call");
    assert_eq!(captured[0].route, "artifacts/list");
    assert_eq!(captured[0].claim, "claim-1");
    let request: serde_json::Value = serde_json::from_slice(&captured[0].body).unwrap();
    assert_eq!(request["bucket"], "agent-artifacts");
    assert_eq!(request["prefix"], "reports/");
}

/// A file over the agent-path cap comes back as a MEASUREMENT on success, and
/// it must carry no content: a refusal that returned the file anyway would
/// have capped nothing.
#[tokio::test(flavor = "current_thread")]
async fn an_over_cap_artifact_read_returns_the_measurement_without_content() {
    let raw = artifact_read_body(17, "", true);
    let (client, _captured) = fake_client(ok(&raw), Duration::from_secs(1), 32 * 1_024);

    let outcome = client
        .read_artifact(
            &test_runtime_context_authority(),
            &ArtifactReadRequest::whole("agent-artifacts", "reports/one.txt"),
        )
        .await
        .expect("claim-bound artifact read");

    assert!(outcome.over_limit);
    assert_eq!(outcome.content, "");
    assert_eq!(outcome.max_chars, 200_000);
    assert_eq!(outcome.char_length, 300_000);
}

/// A response that says "served" and carries nothing — or "refused" and
/// carries the file — is refused rather than believed: either shape would let
/// a refusal reach the model as an empty file, which it answers from as though
/// the file were empty.
#[tokio::test(flavor = "current_thread")]
async fn an_artifact_read_that_contradicts_its_own_verdict_is_refused() {
    for (content, over_limit) in [("", false), ("data", true)] {
        let raw = artifact_read_body(17, content, over_limit);
        let (client, _captured) = fake_client(ok(&raw), Duration::from_secs(1), 32 * 1_024);
        let Err(error) = client
            .read_artifact(
                &test_runtime_context_authority(),
                &ArtifactReadRequest::whole("agent-artifacts", "reports/one.txt"),
            )
            .await
        else {
            panic!("a contradictory artifact read was accepted");
        };
        assert_eq!(error.code(), "runtime_context.invalid_response");
    }
    // A RANGED read may come back empty and not over the cap (#3374): its
    // range selected no line. Content on a refusal is still refused.
    let ranged = ArtifactReadRequest::lines("agent-artifacts", "reports/one.txt", Some(9), None);
    let raw = artifact_read_body(17, "", false);
    let (client, _captured) = fake_client(ok(&raw), Duration::from_secs(1), 32 * 1_024);
    let outcome = client
        .read_artifact(&test_runtime_context_authority(), &ranged)
        .await
        .expect("an empty range is an answer, not a contradiction");
    assert!(!outcome.over_limit && outcome.content.is_empty());
    let raw = artifact_read_body(17, "data", true);
    let (client, _captured) = fake_client(ok(&raw), Duration::from_secs(1), 32 * 1_024);
    let Err(error) = client
        .read_artifact(&test_runtime_context_authority(), &ranged)
        .await
    else {
        panic!("a refusal that carries content was accepted on a ranged read");
    };
    assert_eq!(error.code(), "runtime_context.invalid_response");
}

/// A response naming another project is an authorization failure, not a
/// decoding quirk: two of these four calls CHANGE a bucket, so a silent
/// mismatch would be a write into a tenant this turn never had.
#[tokio::test(flavor = "current_thread")]
async fn an_artifact_write_for_another_project_is_refused() {
    let raw = serde_json::json!({
        "schema_version": "elitea.runtime.artifact-write.v1",
        "project_id": "00000000-0000-0000-0000-000000000018",
        "bucket": "agent-artifacts",
        "name": "reports/one.txt",
        "media_type": "text/plain",
        "byte_length": 4,
    })
    .to_string();
    let (client, _captured) = fake_client(ok(&raw), Duration::from_secs(1), 32 * 1_024);

    let Err(error) = client
        .write_artifact(
            &test_runtime_context_authority(),
            &ArtifactWriteRequest {
                bucket: "agent-artifacts".to_owned(),
                name: "reports/one.txt".to_owned(),
                content: "data".to_owned(),
            },
        )
        .await
    else {
        panic!("a foreign-project artifact write was accepted");
    };
    assert_eq!(error.code(), "runtime_context.authorization_failed");
}

/// `FailedPrecondition` is the DOCUMENT's refusal and it is terminal, never
/// retryable: the tool tells the model to write less instead of sending the
/// identical body again.
#[tokio::test(flavor = "current_thread")]
async fn a_refused_artifact_document_is_terminal() {
    let (client, _captured) = fake_client(
        Err(Status::failed_precondition("too large")),
        Duration::from_secs(1),
        32 * 1_024,
    );

    let Err(error) = client
        .delete_artifact(
            &test_runtime_context_authority(),
            &ArtifactDeleteRequest {
                bucket: "agent-artifacts".to_owned(),
                name: "reports/one.txt".to_owned(),
            },
        )
        .await
    else {
        panic!("a refused artifact document was accepted");
    };
    assert_eq!(error.code(), "runtime_context.rejected");
    assert!(!error.retryable());
}

/// A proposal is bounded by Main's `propose_agent` ceiling (32 KiB), not the
/// agent memory one (8 KiB): 12 KiB of instructions and a few seeds are a
/// valid proposal and reach Main, while one past 32 KiB never leaves the
/// worker.
#[tokio::test(flavor = "current_thread")]
async fn propose_agent_is_bounded_by_its_own_ceiling() {
    let raw = serde_json::json!({
        "schema_version": "elitea.runtime.propose-agent.v1",
        "status": "proposed",
    })
    .to_string();
    let request = |instructions: usize| ProposeAgentRequest {
        ephemeral_agent_id: "a_0123abcd".to_owned(),
        rationale: "r".repeat(2_000),
        instructions: "i".repeat(instructions),
        profile: ProposeAgentProfile {
            label: "researcher".to_owned(),
            display_name: "Researcher".to_owned(),
            soul: "s".repeat(1_000),
            avatar: String::new(),
            tools: None,
            model: String::new(),
        },
        memory_seeds: vec![
            ProposeAgentSeed {
                kind: "fact".to_owned(),
                content: "m".repeat(1_500),
            };
            3
        ],
    };
    let (client, captured) = fake_client(ok(&raw), Duration::from_secs(1), 32 * 1_024);
    let answer = client
        .propose_agent(&test_runtime_context_authority(), &request(12 * 1_024))
        .await
        .expect("a 12 KiB proposal is sent");
    assert_eq!(answer["status"], "proposed");
    assert_eq!(
        captured.lock().expect("captured call")[0].route,
        "agent-proposals/propose"
    );

    let (client, captured) = fake_client(ok(&raw), Duration::from_secs(1), 32 * 1_024);
    let error = client
        .propose_agent(&test_runtime_context_authority(), &request(40 * 1_024))
        .await
        .expect_err("a proposal past Main's ceiling stays in the worker");
    assert!(matches!(error, RuntimeContextError::ResourceExhausted(_)));
    assert!(captured.lock().expect("captured calls").is_empty());
}

/// The agent memory tools (#1607): one claim-bound call each, the entry in
/// the document, and every answer checked against the accepted execution.
#[tokio::test(flavor = "current_thread")]
async fn agent_memory_calls_carry_the_entry_under_the_claim() {
    let raw = serde_json::json!({
        "schema_version": "elitea.runtime.agent-memory-remember.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "entry_id": "42",
        "status": "pending",
    })
    .to_string();
    let (client, captured) = fake_client(ok(&raw), Duration::from_secs(1), 32 * 1_024);
    let remembered = client
        .remember_agent_memory(
            &test_runtime_context_authority(),
            &AgentMemoryRememberRequest {
                kind: "fact".to_owned(),
                content: "The repo uses pnpm.".to_owned(),
                about_user: false,
                from_tool_output: true,
                target_application_id: None,
                target_version_id: None,
            },
        )
        .await
        .expect("claim-bound remember");
    assert_eq!(remembered.entry_id, "42");
    assert_eq!(remembered.status, "pending");
    {
        let captured = captured.lock().expect("captured call");
        assert_eq!(captured[0].route, "agent-memory/remember");
        assert_eq!(captured[0].claim, "claim-1");
        let request: serde_json::Value = serde_json::from_slice(&captured[0].body).unwrap();
        assert_eq!(request["content"], "The repo uses pnpm.");
        assert_eq!(request["from_tool_output"], true);
        // FU-353 version skew: root calls omit target fields so older Main's
        // DisallowUnknownFields decoder accepts them unchanged.
        assert!(request.get("target_application_id").is_none());
        assert!(request.get("target_version_id").is_none());
    }

    let raw = serde_json::json!({
        "schema_version": "elitea.runtime.agent-memory-recall.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "entries": [{"entry_id": "42", "kind": "fact", "content": "The repo uses pnpm.", "pinned": false}],
    })
    .to_string();
    let (client, captured) = fake_client(ok(&raw), Duration::from_secs(1), 32 * 1_024);
    let recalled = client
        .recall_agent_memory(
            &test_runtime_context_authority(),
            &AgentMemoryRecallRequest {
                query: "pnpm".to_owned(),
                limit: 0,
                target_application_id: None,
                target_version_id: None,
            },
        )
        .await
        .expect("claim-bound recall");
    assert_eq!(recalled.entries.len(), 1);
    {
        let captured = captured.lock().expect("captured call");
        let request: serde_json::Value = serde_json::from_slice(&captured[0].body).unwrap();
        assert!(request.get("target_application_id").is_none());
        assert!(request.get("target_version_id").is_none());
    }

    let raw = serde_json::json!({
        "schema_version": "elitea.runtime.agent-memory-forget.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "forgotten": true,
    })
    .to_string();
    let (client, captured) = fake_client(ok(&raw), Duration::from_secs(1), 32 * 1_024);
    let forgotten = client
        .forget_agent_memory(
            &test_runtime_context_authority(),
            &AgentMemoryForgetRequest {
                entry_id: "42".to_owned(),
                target_application_id: None,
                target_version_id: None,
            },
        )
        .await
        .expect("claim-bound forget");
    assert!(forgotten.forgotten);
    {
        let captured = captured.lock().expect("captured call");
        let request: serde_json::Value = serde_json::from_slice(&captured[0].body).unwrap();
        assert!(request.get("target_application_id").is_none());
        assert!(request.get("target_version_id").is_none());
    }
}

/// FU-353 version skew: nested calls serialize both `target_application_id`
/// and `target_version_id`, and an older Main rejecting unknown fields with
/// `InvalidArgument` fails terminally without falling back to root.
#[tokio::test(flavor = "current_thread")]
async fn nested_agent_memory_requests_carry_target_and_handle_old_main_skew() {
    let raw = serde_json::json!({
        "schema_version": "elitea.runtime.agent-memory-remember.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "entry_id": "99",
        "status": "pending",
    })
    .to_string();
    let (client, captured) = fake_client(ok(&raw), Duration::from_secs(1), 32 * 1_024);
    let _ = client
        .remember_agent_memory(
            &test_runtime_context_authority(),
            &AgentMemoryRememberRequest {
                kind: "fact".to_owned(),
                content: "Nested note.".to_owned(),
                about_user: false,
                from_tool_output: false,
                target_application_id: Some(ApplicationId::from_test_number(77)),
                target_version_id: Some(ApplicationVersionId::from_test_number(88)),
            },
        )
        .await
        .expect("nested remember");
    {
        let captured = captured.lock().expect("captured");
        let body: serde_json::Value = serde_json::from_slice(&captured[0].body).unwrap();
        assert_eq!(
            body["target_application_id"],
            ApplicationId::from_test_number(77).to_string()
        );
        assert_eq!(
            body["target_version_id"],
            ApplicationVersionId::from_test_number(88).to_string()
        );
    }

    // Old Main with DisallowUnknownFields answers InvalidArgument; client
    // returns terminal dependency_unavailable (mapped to memory_unavailable by
    // agent_memory_tools::failure) with exactly 1 RPC call and no fallback.
    let (old_main, captured) = fake_client(
        Err(Status::invalid_argument(
            "json: unknown field \"target_application_id\"",
        )),
        Duration::from_secs(1),
        32 * 1_024,
    );
    let Err(error) = old_main
        .recall_agent_memory(
            &test_runtime_context_authority(),
            &AgentMemoryRecallRequest {
                query: "note".to_owned(),
                limit: 5,
                target_application_id: Some(ApplicationId::from_test_number(77)),
                target_version_id: Some(ApplicationVersionId::from_test_number(88)),
            },
        )
        .await
    else {
        panic!("older Main unknown-field rejection must fail closed");
    };
    assert_eq!(error.code(), "runtime_context.dependency_unavailable");
    assert_eq!(captured.lock().expect("captured").len(), 1);
}

/// An answer for another project, or of another schema, is refused; Main's
/// refusal of the entry is terminal.
#[tokio::test(flavor = "current_thread")]
async fn agent_memory_answers_are_checked_and_refusals_are_terminal() {
    let request = AgentMemoryForgetRequest {
        entry_id: "42".to_owned(),
        target_application_id: None,
        target_version_id: None,
    };
    for raw in [
        serde_json::json!({"schema_version": "elitea.runtime.agent-memory-forget.v1", "project_id": "00000000-0000-0000-0000-000000000018", "forgotten": true}),
        serde_json::json!({"schema_version": "elitea.runtime.agent-memory-recall.v1", "project_id": "00000000-0000-0000-0000-000000000017", "forgotten": true}),
    ] {
        let (client, _captured) =
            fake_client(ok(&raw.to_string()), Duration::from_secs(1), 32 * 1_024);
        let Err(error) = client
            .forget_agent_memory(&test_runtime_context_authority(), &request)
            .await
        else {
            panic!("a mismatched agent memory answer was accepted");
        };
        assert_eq!(error.code(), "runtime_context.authorization_failed");
    }
    let (client, _captured) = fake_client(
        Err(Status::failed_precondition("secret")),
        Duration::from_secs(1),
        32 * 1_024,
    );
    let Err(error) = client
        .forget_agent_memory(&test_runtime_context_authority(), &request)
        .await
    else {
        panic!("a refused agent memory call was accepted");
    };
    assert_eq!(error.code(), "runtime_context.rejected");
    assert!(!error.retryable());
}

type RecordedHttpCall = (String, Vec<u8>, Vec<u8>);

struct FakeHttpActionRpc {
    calls: Arc<Mutex<Vec<RecordedHttpCall>>>,
    delay: Duration,
    retryable_header: Option<String>,
    reply: Mutex<Option<Result<Vec<u8>, Status>>>,
}

#[tonic::async_trait]
impl super::input_content::content_fake::ContentFake for FakeHttpActionRpc {
    async fn execute_http_action(
        &self,
        request: tonic::Request<crate::protocol::elitea::runtime::v1::ExecuteHttpActionRequestV1>,
    ) -> Result<
        tonic::Response<crate::protocol::elitea::runtime::v1::ExecuteHttpActionResponseV1>,
        Status,
    > {
        let (claim, fence) = super::input_content::content_fake::claim_of(&request);
        self.calls.lock().expect("http calls").push((
            claim,
            fence,
            request.into_inner().invocation_json,
        ));
        if !self.delay.is_zero() {
            tokio::time::sleep(self.delay).await;
        }
        let body = self
            .reply
            .lock()
            .expect("http reply")
            .take()
            .expect("one http reply")?;
        let mut resp = tonic::Response::new(
            crate::protocol::elitea::runtime::v1::ExecuteHttpActionResponseV1 {
                receipt_json: body,
            },
        );
        if let Some(header) = &self.retryable_header {
            resp.metadata_mut().insert(
                "x-elitea-http-action-retryable",
                header.parse().expect("ascii metadata value"),
            );
        }
        Ok(resp)
    }
}

fn sample_http_invocation(
    inputs_b64: String,
) -> elitea_agent_runtime::graph::http_action::HttpActionInvocationV3 {
    elitea_agent_runtime::graph::http_action::HttpActionInvocationV3 {
        schema_version: elitea_agent_runtime::graph::http_action::HTTP_ACTION_INVOCATION_SCHEMA
            .to_owned(),
        node_id: "fetch_fx".to_owned(),
        thread_id: "thread-1".to_owned(),
        step: 0,
        attempt: 0,
        activation_id: "aa".repeat(32),
        binding_digest: "bb".repeat(32),
        inputs_b64,
        inputs_digest: "cc".repeat(32),
        scope_ref: None,
    }
}

fn sample_http_receipt_bytes() -> Vec<u8> {
    serde_json::json!({
        "schema_version": elitea_agent_runtime::graph::http_action::HTTP_ACTION_RECEIPT_SCHEMA,
        "effect_id": "dd".repeat(32),
        "activation_id": "aa".repeat(32),
        "request_digest": "ee".repeat(32),
        "binding_digest": "bb".repeat(32),
        "state": "completed",
        "result": {
            "status": 200,
            "content_type": "application/json",
            "byte_length": 11,
            "data": { "kind": "json", "value": { "ok": true } }
        }
    })
    .to_string()
    .into_bytes()
}

#[tokio::test(flavor = "current_thread")]
async fn execute_http_action_honors_768kib_invocation_cap_and_30s_timeout_without_15s_clamp() {
    use base64::Engine;
    use elitea_agent_runtime::graph::http_action::{
        MAX_HTTP_INPUTS_BYTES, MAX_HTTP_INVOCATION_BYTES,
    };

    // 256 KiB raw inputs (~350 KiB base64 JSON) must succeed even when config.deadline is tiny (20ms)
    // and the RPC takes 60ms under a 30s call_timeout.
    let big_inputs_b64 =
        base64::engine::general_purpose::STANDARD.encode(vec![b'a'; MAX_HTTP_INPUTS_BYTES]);
    let big_inv = sample_http_invocation(big_inputs_b64);
    let calls = Arc::new(Mutex::new(Vec::new()));
    let client = RuntimeContextClient::with_rpc(
        FakeHttpActionRpc {
            calls: Arc::clone(&calls),
            delay: Duration::from_millis(60),
            retryable_header: Some("true".to_owned()),
            reply: Mutex::new(Some(Ok(sample_http_receipt_bytes()))),
        },
        config(Duration::from_millis(20), 32 * 1024),
    )
    .expect("http client");
    let res = client
        .execute_http_action(
            &test_runtime_context_authority(),
            &big_inv,
            Duration::from_secs(30),
        )
        .await
        .expect("256 KiB inputs under 30s call_timeout must succeed");
    assert!(res.retryable);
    assert_eq!(res.receipt.activation_id, "aa".repeat(32));
    {
        let recorded = calls.lock().expect("calls");
        assert_eq!(recorded.len(), 1);
        assert_eq!(recorded[0].0, "claim-1");
        assert_eq!(recorded[0].1, vec![b'f'; 32]);
    }

    // >768 KiB invocation fails locally with ResourceExhausted without calling server.
    let over_inv = sample_http_invocation("A".repeat(MAX_HTTP_INVOCATION_BYTES + 1));
    let over_calls = Arc::new(Mutex::new(Vec::new()));
    let over_client = RuntimeContextClient::with_rpc(
        FakeHttpActionRpc {
            calls: Arc::clone(&over_calls),
            delay: Duration::ZERO,
            retryable_header: Some("true".to_owned()),
            reply: Mutex::new(Some(Ok(sample_http_receipt_bytes()))),
        },
        config(Duration::from_secs(15), 32 * 1024),
    )
    .expect("over client");
    let err = over_client
        .execute_http_action(
            &test_runtime_context_authority(),
            &over_inv,
            Duration::from_secs(5),
        )
        .await
        .expect_err(">768 KiB invocation must fail locally");
    assert_eq!(
        err,
        super::runtime_context::HttpActionRpcError::ResourceExhausted
    );
    assert!(over_calls.lock().expect("calls").is_empty());
}

#[tokio::test(flavor = "current_thread")]
async fn execute_http_action_retryable_header_fails_closed_and_maps_grpc_statuses() {
    use super::runtime_context::HttpActionRpcError;

    let inv = sample_http_invocation("e30=".to_owned());
    for (header, expected) in [
        (Some("true"), true),
        (Some("false"), false),
        (None, false),
        (Some("TRUE"), false),
        (Some("1"), false),
        (Some("yes"), false),
    ] {
        let client = RuntimeContextClient::with_rpc(
            FakeHttpActionRpc {
                calls: Arc::new(Mutex::new(Vec::new())),
                delay: Duration::ZERO,
                retryable_header: header.map(str::to_owned),
                reply: Mutex::new(Some(Ok(sample_http_receipt_bytes()))),
            },
            config(Duration::from_secs(5), 32 * 1024),
        )
        .expect("retryable client");
        let resp = client
            .execute_http_action(
                &test_runtime_context_authority(),
                &inv,
                Duration::from_secs(5),
            )
            .await
            .expect("ok receipt");
        assert_eq!(
            resp.retryable, expected,
            "header {header:?} retryable mismatch"
        );
    }

    for (code, expected) in [
        (
            Code::Unavailable,
            HttpActionRpcError::Unavailable {
                retry_after_secs: None,
            },
        ),
        (Code::DeadlineExceeded, HttpActionRpcError::Timeout),
        (Code::Aborted, HttpActionRpcError::NondeterministicInputs),
        (Code::InvalidArgument, HttpActionRpcError::InvalidInput),
        (
            Code::ResourceExhausted,
            HttpActionRpcError::ResourceExhausted,
        ),
        (Code::PermissionDenied, HttpActionRpcError::PolicyDenied),
        (
            Code::Unauthenticated,
            HttpActionRpcError::AuthenticationDenied,
        ),
        (Code::Internal, HttpActionRpcError::Internal),
    ] {
        let client = RuntimeContextClient::with_rpc(
            FakeHttpActionRpc {
                calls: Arc::new(Mutex::new(Vec::new())),
                delay: Duration::ZERO,
                retryable_header: None,
                reply: Mutex::new(Some(Err(Status::new(code, "sensitive-secret-msg")))),
            },
            config(Duration::from_secs(5), 32 * 1024),
        )
        .expect("status client");
        let err = client
            .execute_http_action(
                &test_runtime_context_authority(),
                &inv,
                Duration::from_secs(5),
            )
            .await
            .expect_err("status must error");
        assert_eq!(err, expected);
    }
}

#[tokio::test(flavor = "current_thread")]
async fn execute_http_action_parses_bounded_retry_after_on_unavailable() {
    use super::runtime_context::HttpActionRpcError;

    let inv = sample_http_invocation("e30=".to_owned());
    // SEC-5D3-07: bounded ASCII-digit retry-after trailer parsing on Unavailable.
    for (raw_header, expected) in [
        ("1", Some(1)),
        ("3", Some(3)),
        ("99", Some(5)),
        ("0", None),
        ("abc", None),
        ("-1", None),
    ] {
        let mut status = Status::new(Code::Unavailable, "busy");
        status
            .metadata_mut()
            .insert("retry-after", raw_header.parse().expect("ascii header"));
        let client = RuntimeContextClient::with_rpc(
            FakeHttpActionRpc {
                calls: Arc::new(Mutex::new(Vec::new())),
                delay: Duration::ZERO,
                retryable_header: None,
                reply: Mutex::new(Some(Err(status))),
            },
            config(Duration::from_secs(5), 32 * 1024),
        )
        .expect("retry-after status client");
        let err = client
            .execute_http_action(
                &test_runtime_context_authority(),
                &inv,
                Duration::from_secs(5),
            )
            .await
            .expect_err("Unavailable must error");
        assert_eq!(
            err,
            HttpActionRpcError::Unavailable {
                retry_after_secs: expected
            },
            "retry-after {raw_header:?} mismatch"
        );
    }
}

struct FakeRegisterSavedChildScopeRpc {
    reply: Mutex<Option<Result<Vec<u8>, Status>>>,
}

#[async_trait::async_trait]
impl super::input_content::content_fake::ContentFake for FakeRegisterSavedChildScopeRpc {
    async fn register_saved_child_scope(
        &self,
        _request: tonic::Request<
            crate::protocol::elitea::runtime::v1::RegisterSavedChildScopeRequestV1,
        >,
    ) -> Result<
        tonic::Response<crate::protocol::elitea::runtime::v1::RegisterSavedChildScopeResponseV1>,
        Status,
    > {
        let reply = self
            .reply
            .lock()
            .expect("reply")
            .take()
            .expect("scripted reply")?;
        Ok(tonic::Response::new(
            crate::protocol::elitea::runtime::v1::RegisterSavedChildScopeResponseV1 {
                scope_ref_json: reply,
            },
        ))
    }
}

#[tokio::test]
async fn register_saved_child_scope_validates_bounds_and_scope_ref_fail_closed() {
    use super::runtime_context::HttpActionRpcError;

    let valid_ref = serde_json::json!({
        "scope_id": "a".repeat(64),
        "revision": 1,
        "digest_sha256": "b".repeat(64),
    });
    let client = RuntimeContextClient::with_rpc(
        FakeRegisterSavedChildScopeRpc {
            reply: Mutex::new(Some(Ok(serde_json::to_vec(&valid_ref).unwrap()))),
        },
        config(Duration::from_secs(5), 32 * 1024),
    )
    .expect("client");
    let got = client
        .register_saved_child_scope(
            &test_runtime_context_authority(),
            br#"{"schema_version":"v1"}"#.to_vec(),
            Duration::from_secs(5),
        )
        .await
        .expect("valid scope_ref");
    assert_eq!(got.scope_id, "a".repeat(64));
    assert_eq!(got.revision, 1);

    // Malformed revision=2 fails closed as InvalidReceipt
    let bad_ref = serde_json::json!({
        "scope_id": "a".repeat(64),
        "revision": 2,
        "digest_sha256": "b".repeat(64),
    });
    let bad_client = RuntimeContextClient::with_rpc(
        FakeRegisterSavedChildScopeRpc {
            reply: Mutex::new(Some(Ok(serde_json::to_vec(&bad_ref).unwrap()))),
        },
        config(Duration::from_secs(5), 32 * 1024),
    )
    .expect("bad client");
    assert_eq!(
        bad_client
            .register_saved_child_scope(
                &test_runtime_context_authority(),
                b"{}".to_vec(),
                Duration::from_secs(5),
            )
            .await
            .unwrap_err(),
        HttpActionRpcError::InvalidReceipt
    );

    // Oversized registration body fails locally with ResourceExhausted
    assert_eq!(
        bad_client
            .register_saved_child_scope(
                &test_runtime_context_authority(),
                vec![b'x'; 512 * 1024 + 1],
                Duration::from_secs(5),
            )
            .await
            .unwrap_err(),
        HttpActionRpcError::ResourceExhausted
    );

    // PermissionDenied maps to PolicyDenied
    let denied_client = RuntimeContextClient::with_rpc(
        FakeRegisterSavedChildScopeRpc {
            reply: Mutex::new(Some(Err(Status::permission_denied("denied")))),
        },
        config(Duration::from_secs(5), 32 * 1024),
    )
    .expect("denied client");
    assert_eq!(
        denied_client
            .register_saved_child_scope(
                &test_runtime_context_authority(),
                b"{}".to_vec(),
                Duration::from_secs(5),
            )
            .await
            .unwrap_err(),
        HttpActionRpcError::PolicyDenied
    );
}

fn discovery_call_request() -> DiscoveryCallRequest<'static> {
    DiscoveryCallRequest {
        phase: DiscoveryCallPhase::Judge,
        call_id: "call-1",
        toolkit_name: "team-github",
        toolkit_type: "github",
        tool_name: "create_issue",
        call_name: "create_issue_2",
        argument_digest: "sha256:aaaa",
        agent_version_id: "",
        platform_tool: false,
        always_ask: true,
    }
}

/// ADR-0080: one claim-bound call for one call of a found tool, every field of
/// it in the request, and the answer read strictly.
#[tokio::test(flavor = "current_thread")]
async fn the_check_of_a_found_tool_is_one_claim_bound_call_and_reads_the_verdict() {
    for (text, verdict, message) in [
        ("run", DiscoveryCallVerdict::Run, ""),
        ("ask", DiscoveryCallVerdict::Ask, ""),
        (
            "refuse",
            DiscoveryCallVerdict::Refuse,
            "Do not call it again.",
        ),
    ] {
        let raw = serde_json::json!({
            "schema_version": "elitea.runtime.discovery-clearance.v1",
            "verdict": text,
            "message": message,
        })
        .to_string();
        let (client, captured) = fake_client(ok(&raw), Duration::from_secs(1), 32 * 1_024);
        let answer = client
            .check_discovery_call(&test_runtime_context_authority(), &discovery_call_request())
            .await
            .expect("an answer");
        assert_eq!(
            (answer.verdict, answer.message.as_str()),
            (verdict, message)
        );
        let calls = captured.lock().expect("captured call");
        assert_eq!(calls.len(), 1);
        assert_eq!(calls[0].route, "discovery-calls/check");
        let sent: serde_json::Value = serde_json::from_slice(&calls[0].body).expect("a JSON body");
        assert_eq!(
            sent,
            serde_json::json!({
                "phase": "judge",
                "call_id": "call-1",
                "toolkit_name": "team-github",
                "toolkit_type": "github",
                "tool_name": "create_issue",
                "call_name": "create_issue_2",
                "argument_digest": "sha256:aaaa",
                "agent_version_id": "",
                "platform_tool": false,
                "always_ask": true,
            })
        );
    }
}

/// An answer that does not read is an error: nothing in it can be a yes.
#[tokio::test(flavor = "current_thread")]
async fn an_answer_for_a_found_tool_that_does_not_read_is_an_error() {
    for raw in [
        "not json",
        "{}",
        r#"{"schema_version":"elitea.runtime.other.v1","verdict":"run","message":""}"#,
        r#"{"schema_version":"elitea.runtime.discovery-clearance.v1","verdict":"yes"}"#,
        r#"{"schema_version":"elitea.runtime.discovery-clearance.v1","verdict":"run","extra":1}"#,
    ] {
        let (client, _) = fake_client(ok(raw), Duration::from_secs(1), 32 * 1_024);
        let result = client
            .check_discovery_call(&test_runtime_context_authority(), &discovery_call_request())
            .await;
        assert!(
            matches!(result, Err(RuntimeContextError::InvalidResponse(_))),
            "{raw}"
        );
    }
}

fn webhook_grant_request() -> WebhookGrantUseRequest {
    WebhookGrantUseRequest {
        interrupt_id: "webhook_grant_call-1".to_owned(),
        toolkit_name: "github".to_owned(),
        toolkit_type: "github".to_owned(),
        tool_name: "create_issue".to_owned(),
        argument_digest: format!("sha256:{}", "a".repeat(64)),
        target: "acme/service".to_owned(),
    }
}

/// ADR-0069 decision 14.2a: one claim-bound call for one granted call, the
/// call in the request and the answer read strictly.
#[tokio::test(flavor = "current_thread")]
async fn a_webhook_grant_check_is_one_claim_bound_call_and_reads_the_answer() {
    for (allowed, reason) in [(true, ""), (false, "limit_reached")] {
        let raw = serde_json::json!({
            "schema_version": "elitea.runtime.webhook-grant-use.v1",
            "allowed": allowed,
            "reason": reason,
        })
        .to_string();
        let (client, captured) = fake_client(ok(&raw), Duration::from_secs(1), 32 * 1_024);
        let answer = client
            .use_webhook_grant(&test_runtime_context_authority(), &webhook_grant_request())
            .await
            .expect("an answer");
        assert_eq!((answer.allowed, answer.reason.as_str()), (allowed, reason));
        let calls = captured.lock().expect("captured call");
        assert_eq!(calls.len(), 1);
        assert_eq!(calls[0].route, "webhook-grants/use");
        let sent: serde_json::Value = serde_json::from_slice(&calls[0].body).expect("a JSON body");
        assert_eq!(sent["tool_name"], "create_issue");
        assert_eq!(sent["target"], "acme/service");
        assert_eq!(sent["interrupt_id"], "webhook_grant_call-1");
    }
}

/// An answer that does not read, a refusal and a timeout are errors, and an
/// error is never a yes: the caller asks a person.
#[tokio::test(flavor = "current_thread")]
async fn a_webhook_grant_check_that_fails_is_an_error_never_a_yes() {
    let wrong_schema = serde_json::json!({
        "schema_version": "elitea.runtime.other.v1", "allowed": true,
    })
    .to_string();
    let extra_field = serde_json::json!({
        "schema_version": "elitea.runtime.webhook-grant-use.v1", "allowed": true, "grant": "x",
    })
    .to_string();
    for raw in [
        "not json",
        wrong_schema.as_str(),
        extra_field.as_str(),
        "{}",
    ] {
        let (client, _) = fake_client(ok(raw), Duration::from_secs(1), 32 * 1_024);
        let result = client
            .use_webhook_grant(&test_runtime_context_authority(), &webhook_grant_request())
            .await;
        assert!(
            matches!(result, Err(RuntimeContextError::InvalidResponse(_))),
            "{raw}"
        );
    }
    let (client, _) = fake_client(
        Err(Status::unimplemented("UseWebhookGrant")),
        Duration::from_secs(1),
        32 * 1_024,
    );
    assert!(
        client
            .use_webhook_grant(&test_runtime_context_authority(), &webhook_grant_request())
            .await
            .is_err()
    );
    let client = RuntimeContextClient::with_rpc(
        Routes(FakeRpc {
            captured: Arc::new(Mutex::new(Vec::new())),
            reply: Mutex::new(None),
            hangs: true,
        }),
        config(Duration::from_millis(20), 32 * 1_024),
    )
    .expect("runtime-context client");
    assert!(matches!(
        client
            .use_webhook_grant(&test_runtime_context_authority(), &webhook_grant_request())
            .await,
        Err(RuntimeContextError::Timeout(_))
    ));
}
