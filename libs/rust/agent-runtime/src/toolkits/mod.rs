//! Native toolkit families, Streamable HTTP MCP, tool admission policy and
//! the flat tool namespace (ADR-0029 decision 2, stage 3 of `EXTRACTION.md`).
//!
//! Main freezes toolkit identity and redeems schema-declared secrets before a
//! host receives the turn, so nothing here redeems a credential or holds a
//! claim: a family is built from already-materialised settings
//! (`materialize`), and the one family that writes to the platform itself
//! (`artifact`) goes through the host's [`crate::host::PlatformWriter`]. The
//! cloud worker passes the settings its claim redeemed; the desktop host
//! never passes a credentialed family (it reaches those through
//! `RemoteToolkit`, ADR-0029 decision 3) but uses the MCP client and the
//! policy as they are.
//!
//! The `sql` family needs `sqlx` with its `postgres` and `mysql` drivers and is
//! compiled only with the `toolkit-sql` feature; without it a `sql` toolkit
//! is skipped as unsupported, like any family a runtime cannot serve. The
//! `delta_lake` family (delta-kernel-rs and Arrow over S3) is likewise behind
//! `toolkit-delta-lake`, which only the cloud worker enables.
//!
//! The per-family behaviour suites and the SDK conformance gate
//! (`sdk_conformance`, test-only, which reads elitea-main's toolkit schema snapshots)
//! live here, beside the code they test, so the families keep the
//! crate-private visibility they had in the worker. The worker re-exports
//! this module at its old path (`crate::toolkits`) and keeps the two modules
//! that still parse the gRPC input (`direct_request`, `direct_runtime`) and
//! the suites that compose a family with worker transport (`artifact`,
//! `openapi` in a pipeline); `families`, `families::artifact` and
//! `families::openapi` are public only under `test-support` for those.

// The test fixtures (`test-support`, never in a production build) panic, so
// this fires in some feature sets and targets and not others.
#![allow(clippy::missing_panics_doc)]
#![expect(
    clippy::missing_errors_doc,
    clippy::must_use_candidate,
    clippy::result_unit_err,
    reason = "moved verbatim from the worker, where these items were crate-private; \
              each error type documents its codes, and per-function sections \
              follow when the module's public API is reviewed"
)]

pub(crate) mod delegated_auth;
pub mod direct_execution;
pub mod governed;
// Public only to the worker's composition suites (`test-support`).
#[cfg(any(test, feature = "test-support"))]
pub mod families;
#[cfg(not(any(test, feature = "test-support")))]
pub(crate) mod families;
mod family_error;
mod git_receive_pack;
pub(crate) mod invocation;
pub(crate) mod materialize;
pub(crate) mod mcp;
pub(crate) mod mcp_assertion;
pub(crate) mod mcp_error;
pub(crate) mod mcp_internal;
pub(crate) mod mcp_pin;
pub(crate) mod mcp_tool_cache;
pub(crate) mod policy;
pub mod snapshot;
pub(crate) mod target_scope;
pub use target_scope::index_target_refusal;
pub mod tool_binding;
pub(crate) mod toolkit_access;
pub mod workspace_pull_request;

#[cfg(test)]
mod ado_boards_scope_tests;
#[cfg(test)]
mod ado_boards_tests;
#[cfg(test)]
mod ado_plans_tests;
#[cfg(test)]
mod ado_repos_tests;
#[cfg(test)]
mod ado_search_tests;
#[cfg(test)]
mod ado_targets_tests;
#[cfg(test)]
mod ado_test_support;
#[cfg(test)]
mod ado_wiki_tests;
#[cfg(test)]
mod aha_tests;
#[cfg(test)]
mod artifact_binary_tests;
#[cfg(test)]
mod artifact_extra_tests;
#[cfg(test)]
mod attachment_test_support;
#[cfg(test)]
mod azure_search_tests;
#[cfg(test)]
mod azure_tests;
#[cfg(test)]
mod bigquery_tests;
#[cfg(test)]
mod bitbucket_tests;
#[cfg(test)]
mod carrier_reports_tests;
#[cfg(test)]
mod carrier_tests;
#[cfg(test)]
mod category_drift_tests;
#[cfg(test)]
mod confluence_attachment_tests;
#[cfg(test)]
mod confluence_tests;
#[cfg(test)]
mod console_assistant_tests;
#[cfg(all(test, feature = "toolkit-data-analysis"))]
mod data_analysis_tests;
#[cfg(all(test, feature = "toolkit-delta-lake"))]
mod delta_lake_tests;
#[cfg(test)]
mod direct_execution_tests;
#[cfg(all(test, feature = "toolkit-office"))]
mod docx_tests;
#[cfg(test)]
mod egress_tests;
#[cfg(test)]
mod elastic_tests;
#[cfg(test)]
mod figma_tests;
#[cfg(test)]
mod gcp_tests;
#[cfg(test)]
mod github_checks_tests;
#[cfg(test)]
mod github_issue_comments_tests;
#[cfg(test)]
mod github_listing_tests;
#[cfg(test)]
mod github_tests;
#[cfg(test)]
mod github_wait_tests;
#[cfg(test)]
mod github_writes_tests;
#[cfg(test)]
mod gitlab_org_tests;
#[cfg(test)]
mod gitlab_tests;
#[cfg(test)]
mod google_places_tests;
#[cfg(test)]
mod governed_github_wait_tests;
#[cfg(test)]
mod governed_synthetic_tests;
#[cfg(test)]
mod governed_tests;
#[cfg(test)]
mod imagegen_tests;
#[cfg(test)]
mod index_tools_tests;
#[cfg(test)]
mod invocation_tests;
#[cfg(test)]
mod jira_attachment_tests;
#[cfg(test)]
mod jira_tests;
#[cfg(test)]
mod keycloak_tests;
#[cfg(test)]
mod kubernetes_tests;
#[cfg(test)]
mod mcp_governed_tests;
#[cfg(test)]
mod mcp_tests;
#[cfg(test)]
mod memory_tests;
#[cfg(test)]
mod microsoft_graph_common_tests;
#[cfg(test)]
mod microsoft_mock;
#[cfg(all(test, feature = "toolkit-office"))]
mod office_test_support;
#[cfg(test)]
mod onedrive_tests;
#[cfg(test)]
mod openapi_bounds_tests;
#[cfg(test)]
mod openapi_tests;
#[cfg(test)]
mod outlook_calendar_tests;
#[cfg(test)]
mod outlook_tests;
#[cfg(test)]
mod policy_signal_coverage_tests;
#[cfg(test)]
mod policy_tests;
#[cfg(test)]
mod postman_tests;
#[cfg(all(test, feature = "toolkit-office"))]
mod pptx_tests;
#[cfg(test)]
mod provider_tests;
#[cfg(test)]
mod qtest_tests;
#[cfg(test)]
mod rally_tests;
#[cfg(test)]
mod report_portal_tests;
#[cfg(test)]
mod run_caps_invocation_tests;
#[cfg(test)]
mod salesforce_tests;
/// The SDK schema gate (ADR-0027 decision 8). Test-only: the worker's
/// artifact suite (`test-support`) asserts the same contract.
#[cfg(any(test, feature = "test-support"))]
pub mod sdk_conformance;
#[cfg(test)]
mod service_now_tests;
#[cfg(test)]
mod sharepoint_content_tests;
#[cfg(test)]
mod sharepoint_files_tests;
#[cfg(test)]
mod sharepoint_tests;
#[cfg(test)]
mod slack_tests;
#[cfg(test)]
mod snapshot_tests;
#[cfg(test)]
mod sonar_tests;
#[cfg(all(test, feature = "toolkit-sql"))]
mod sql_tests;
#[cfg(test)]
mod tavily_tests;
#[cfg(test)]
mod teams_tests;
#[cfg(test)]
mod testio_tests;
#[cfg(test)]
mod testrail_tests;
#[cfg(test)]
mod web_real_use_tests;
#[cfg(test)]
mod web_test_support;
#[cfg(test)]
mod web_tests;
#[cfg(test)]
mod workspace_push_tests;
#[cfg(all(test, feature = "toolkit-office"))]
mod xlsx_tests;
#[cfg(test)]
mod xray_cloud_tests;
#[cfg(test)]
mod yagmail_tests;
#[cfg(test)]
mod zephyr_enterprise_tests;
#[cfg(test)]
mod zephyr_essential_tests;
#[cfg(test)]
mod zephyr_rest_tests;
#[cfg(test)]
mod zephyr_scale_tests;
#[cfg(test)]
mod zephyr_squad_tests;
#[cfg(test)]
mod zephyr_tests;

#[cfg(any(test, feature = "test-support"))]
pub use delegated_auth::delegated_authorization_error_fixture;
pub use delegated_auth::{
    DELEGATED_AUTHORIZATION_METADATA_KEY, DELEGATED_AUTHORIZATION_SCOPE_KEY,
    DelegatedAuthorizationCatalog, DelegatedAuthorizationRequirement,
    bind_authorization_model_tools, decode_declined_authorization_scope,
    decode_delegated_authorization_requirement, delegated_authorization_declined_result,
    delegated_authorization_granted_result, delegated_authorization_requirement,
    encode_delegated_authorization_requirement, hide_model_tools,
};
pub use elitea_egress_guard::{
    Allowlist as DbEgressAllowlist, Allowlist as WebEgressAllowlist,
    AllowlistError as DbEgressAllowlistError, AllowlistError as WebEgressAllowlistError,
    PermitSet as DbEgressPermitSet,
};
pub use families::artifact::ArtifactToolAuthority;
pub use families::browser::{
    BrowserBudget, BrowserLimits, BrowserRun, BrowserSession, BrowserToolHost, BrowserToolsetError,
    Classified, ENGINE_AUTO as BROWSER_ENGINE_AUTO, ENGINE_FULL as BROWSER_ENGINE_FULL,
    ENGINE_LITE as BROWSER_ENGINE_LITE, ENGINES as BROWSER_ENGINES,
    Escalation as BrowserEscalation, Focus as BrowserFocus, MAX_SUBMIT_HOSTS,
    METERED_OPERATION as BROWSER_METERED_OPERATION, METERED_PROVIDER as BROWSER_METERED_PROVIDER,
    RunOrigin, SessionAnswer, SessionError, SessionImage, TOOLKIT_TYPE as BROWSER_TOOLKIT_TYPE,
    browser_tool_names, classify as classify_browser_call,
    classify_with_focus as classify_browser_call_with_focus,
    contract_name as browser_contract_name, offered_browser_toolset,
};
pub use families::console_assistant::{
    CONSOLE_ASSISTANT_TOOLS, CONSOLE_ASSISTANT_TOOLSET, ConsoleAssistantFailure,
    ConsoleAssistantHost, console_assistant_toolset,
};
#[cfg(feature = "toolkit-data-analysis")]
pub use families::data_analysis::code::{
    AnalysisCodeError, AnalysisCodeFailure, AnalysisCodeRequest, AnalysisCodeRunner,
    AnalysisLanguage, CapturedRun, MAX_ANALYSIS_RESULT_BYTES,
};
#[cfg(feature = "toolkit-data-analysis")]
pub use families::data_analysis::sandbox_tool::{
    CODE_SANDBOX_TOOL, CodeSandboxAuthority, CodeSandboxToolsetError, RUN_CODE_TOOL_NAME,
    build_code_sandbox_toolset,
};
#[cfg(feature = "toolkit-data-analysis")]
pub use families::data_analysis::tools::{
    AnalysisGate, AttachmentBucketError, AttachmentBucketResolver, DataAnalysisAuthority,
    DataAnalysisToolsetError, FileStager, build_data_analysis_toolset, close_analysis_gate,
};
pub use families::github::external_wait::{
    AdmittedWait, ExternalWaitAuthority, ExternalWaitState, ONE_WAIT_PER_RESPONSE, WAIT_FOR_CI,
};
pub use families::imagegen::{
    IMAGE_GENERATION_TOOL, ImageArtifactBucket, ImageBucketError, ImageFamily,
    ImageGenToolsetError, ImageGenerationAuthority, MAX_IMAGES_PER_CALL, MODEL_NOT_FOUND_REASON,
    build_image_generation_toolset,
};
pub use families::index_tools::{
    INDEXES_KEY, IndexCatalog, IndexCatalogEntry, IndexToolAuthority, IndexToolCall,
    IndexToolFailure, IndexToolHost, IndexToolName, IndexToolSupport, IndexToolsWithheld,
    SharedIndexCatalog, is_index_family, is_sdk_index_tool_name,
};
pub use families::memory::{
    MAX_NAMESPACE_BYTES, MEMORY_TOOLKIT_TYPE, MemoryScope, MemoryToolCall, MemoryToolName,
    memory_namespace,
};
pub use families::office_host::{
    ImageEditInput, ImageEditRequest, ImageGenerateRequest, MAX_IMAGE_EDIT_INPUT_BYTES,
    MAX_IMAGES_PER_REQUEST, MAX_OFFICE_OBJECT_BYTES, OfficeBucketCreated, OfficeFailure,
    OfficeHostError, OfficeModelRequest, OfficeObjectWritten, OfficeToolHost, SharedOfficeToolHost,
    TOOLKIT_BUDGET_REASON, TOOLKIT_BUDGET_SENTENCE, TextExtractionFailure, valid_upload_file_name,
};
pub use families::provider::{PROVIDER_TOOLKIT_TYPES, ProviderToolHost, is_provider_toolkit_type};
pub use families::sharepoint::tools::{
    sharepoint_tool_names, sharepoint_tool_reads_text, sharepoint_tool_uses_office_host,
};
#[cfg(feature = "toolkit-sql")]
pub use families::sql::db_action_driver::{
    DbActionSqlClient, DbConnectionLimits, DbConnectionPermit, DbReadOutcome, DbReconcileOutcome,
    DbWriteOutcome,
};
pub use families::web::meter as web_meter;
pub use families::web::{WebToolHost, provider_egress_entries};
pub use materialize::{
    ConfiguredToolsets, LeftOutReason, LeftOutToolkit, MAX_NOTICE_LABEL_BYTES,
    ToolsetMaterializationError, ToolsetMaterializationErrorCode, bounded_label,
    capped_notice_lines, file_store_tools, left_out_toolkits_notice_text,
    materialize_configured_toolsets_leaving_out_unusable,
    materialize_configured_toolsets_reporting_refusals,
    materialize_configured_toolsets_reporting_refusals_governed,
    materialize_configured_toolsets_with_artifact_authority,
    materialize_configured_toolsets_with_authorities,
    materialize_configured_toolsets_with_authorities_governed,
    materialize_configured_toolsets_with_tokens_and_authorization, round_robin_take,
    tool_needs_file_store, toolkit_needs_file_store,
};
pub use mcp::{
    AdkHttpMcpConnector, GovernedMcpToolsets, INTERNAL_TOOLS_ORIGIN, InternalOboMcpConnector,
    McpConnector, McpFailureCause, McpMaterializationError, McpMaterializationErrorCode,
    RETIRED_SSE_MESSAGE, authorization_required_toolset, materialize_governed_mcp_toolsets,
    materialize_mcp_toolsets_with_tokens_and_authorization,
};
#[cfg(any(test, feature = "test-support"))]
pub use mcp::{RemoteMcpConfig, mcp_authorization_required_fixture};
pub use policy::{
    SensitiveToolPolicy, ToolAdmissionDecision, ToolAdmissionPolicy, ToolAdmissionPolicyError,
    ToolAdmissionPolicyErrorCode,
};
pub use snapshot::{
    AdmittedToolSnapshot, FrozenToolKind, FrozenToolSnapshot, FrozenToolSnapshotError,
    FrozenToolSnapshotErrorCode,
};
pub use target_scope::CallTargets;
pub use tool_binding::{
    FrozenToolset, MAX_PROVIDER_TOOL_NAME_LENGTH, ToolBindingError, ToolBindingPlan,
    bind_frozen_toolsets, bind_toolsets, freeze_toolsets,
};

/// Identity header names an edge used to project for Main. No edge projects
/// them any more (#1359 removed that plane), but they stay reserved so a
/// toolkit can never forge one toward a deployment that still trusts them.
/// Exact names, not an `x-auth-` prefix: third-party APIs use `X-Auth-Token`,
/// `X-Auth-Key` and similar names for their own credentials.
const RESERVED_PLATFORM_HEADER_NAMES: [&str; 10] = [
    "x-auth-type",
    "x-auth-id",
    "x-auth-user-id",
    "x-auth-reference",
    "x-auth-signature",
    "x-auth-avatar",
    "x-auth-avatar-state",
    "x-auth-session-id",
    "x-auth-session-name",
    "x-auth-session-endpoint",
];

/// Header-name prefix owned by the platform for its signed identity and
/// execution context.
const RESERVED_PLATFORM_HEADER_PREFIX: &str = "x-elitea-";

/// Whether `name` (compared ASCII case-insensitively) is a platform-owned
/// header that user-configured toolkit headers must not carry.
#[must_use]
pub(crate) fn is_reserved_platform_header(name: &str) -> bool {
    RESERVED_PLATFORM_HEADER_NAMES
        .iter()
        .any(|reserved| name.eq_ignore_ascii_case(reserved))
        || name
            .as_bytes()
            .get(..RESERVED_PLATFORM_HEADER_PREFIX.len())
            .is_some_and(|head| {
                head.eq_ignore_ascii_case(RESERVED_PLATFORM_HEADER_PREFIX.as_bytes())
            })
}

#[cfg(test)]
mod reserved_header_tests {
    use super::is_reserved_platform_header;

    #[test]
    fn platform_identity_names_match_case_insensitively() {
        for name in [
            "x-auth-id",
            "X-Auth-Type",
            "X-AUTH-USER-ID",
            "X-Auth-Signature",
            "X-Auth-Avatar-State",
            "X-Elitea-Project-Id",
            "x-elitea-execution-id",
        ] {
            assert!(is_reserved_platform_header(name), "{name}");
        }
        for name in [
            "x-authz",
            "x-auth",
            "X-Authorization-Hint",
            "X-Custom",
            "x-elitea",
            "X-Auth-Token",
            "X-Auth-Key",
            "X-Auth-Email",
            "x-auth-id-extra",
            "",
        ] {
            assert!(!is_reserved_platform_header(name), "{name}");
        }
    }
}
