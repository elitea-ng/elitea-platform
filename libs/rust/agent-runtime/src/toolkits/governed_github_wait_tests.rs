//! A governed run's GitHub toolkit (ADR-0045 Amendment 1, A1.6): one tool,
//! `wait_for_ci`, no credential in the worker, every other tool absent.

use std::collections::BTreeMap;
use std::sync::{Arc, Mutex};

use adk_core::{ReadonlyContext, Tool, ToolContext, Toolset};
use adk_tool::SimpleToolContext;
use async_trait::async_trait;
use elitea_object_ids::ToolkitId;
use serde_json::{Map, Value, json};

use super::families::github::external_wait::{ExternalWaitAuthority, WAIT_FOR_CI};
use super::governed::GovernedError;
use super::governed::github_wait::{WAIT_PROVIDERS, wait_toolset};
use super::policy::ToolAdmissionPolicy;
use crate::host::{ExternalWaitHost, ExternalWaitOutcome, ExternalWaitRequest, HostError};

/// A host that finishes every wait at once and remembers what it was asked.
#[derive(Default)]
struct RecordingHost {
    asked: Mutex<Vec<ExternalWaitRequest>>,
}

#[async_trait]
impl ExternalWaitHost for RecordingHost {
    async fn admit(&self, request: &ExternalWaitRequest) -> Result<ExternalWaitOutcome, HostError> {
        self.asked.lock().expect("asked").push(request.clone());
        Ok(ExternalWaitOutcome::Finished(
            json!({"status": "completed"}),
        ))
    }
}

fn settings(extra: &Value) -> Map<String, Value> {
    let mut settings = json!({
        "repository": "acme/service",
        "github_configuration": {"credential_reference_id": "0192f0aa-0000-7000-8000-000000000004"}
    })
    .as_object()
    .cloned()
    .expect("object");
    for (key, value) in extra.as_object().cloned().unwrap_or_default() {
        settings.insert(key, value);
    }
    settings
}

fn policy() -> Arc<ToolAdmissionPolicy> {
    Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).expect("policy"))
}

fn build(
    settings: &Map<String, Value>,
    host: &Arc<RecordingHost>,
) -> Result<Arc<dyn Toolset>, GovernedError> {
    let authority = ExternalWaitAuthority::new(host.clone());
    wait_toolset(
        "team-github",
        Some(ToolkitId::from_test_number(77)),
        settings,
        &policy(),
        Some(&authority),
    )
}

async fn tools(toolset: &Arc<dyn Toolset>) -> Vec<Arc<dyn Tool>> {
    let readonly: Arc<dyn ReadonlyContext> = Arc::new(SimpleToolContext::new("governed-github"));
    toolset.tools(readonly).await.expect("tools")
}

fn context() -> Arc<dyn ToolContext> {
    Arc::new(
        SimpleToolContext::new("governed-github")
            .with_session_id("session-1")
            .with_function_call_id("call-1"),
    )
}

#[tokio::test]
async fn only_wait_for_ci_is_listed() {
    let toolset =
        build(&settings(&json!({})), &Arc::new(RecordingHost::default())).expect("toolset");
    let names: Vec<String> = tools(&toolset)
        .await
        .iter()
        .map(|tool| tool.name().to_owned())
        .collect();
    assert_eq!(names, vec![WAIT_FOR_CI.to_owned()]);
}

#[tokio::test]
async fn a_tool_the_toolkit_selected_besides_the_wait_does_not_exist() {
    // The model may name any GitHub tool; a governed run has none of them.
    let selected = json!({"selected_tools": [
        "create_pull_request", "create_file", "update_file", "delete_file", "read_file",
        "get_check_runs_for_ref", WAIT_FOR_CI
    ]});
    let toolset =
        build(&settings(&selected), &Arc::new(RecordingHost::default())).expect("toolset");
    let listed = tools(&toolset).await;
    assert_eq!(listed.len(), 1);
    for name in [
        "create_pull_request",
        "create_file",
        "update_file",
        "delete_file",
        "read_file",
        "get_check_runs_for_ref",
        "create_branch",
    ] {
        assert!(
            listed.iter().all(|tool| tool.name() != name),
            "{name} must not exist"
        );
    }
}

#[tokio::test]
async fn another_repository_is_refused_before_the_wait_is_made() {
    let host = Arc::new(RecordingHost::default());
    let toolset = build(&settings(&json!({})), &host).expect("toolset");
    let tool = tools(&toolset).await.remove(0);
    let answer = tool
        .execute(
            context(),
            json!({"pr_number": 3, "repository": "acme/other"}),
        )
        .await
        .expect("an answer");
    assert_eq!(answer["status"], "refused");
    assert_eq!(answer["reason"], "repository_not_allowed");
    assert!(host.asked.lock().expect("asked").is_empty());
    // The toolkit's own repository, spelled in any case, reaches the platform.
    let answer = tool
        .execute(
            context(),
            json!({"pr_number": 3, "repository": "ACME/Service"}),
        )
        .await
        .expect("an answer");
    assert_eq!(answer["status"], "completed");
    assert_eq!(host.asked.lock().expect("asked").len(), 1);
}

#[tokio::test]
async fn the_toolkits_allowed_targets_apply_before_the_wait_is_made() {
    let host = Arc::new(RecordingHost::default());
    let toolset = build(
        &settings(&json!({"allowed_targets": ["acme/service"]})),
        &host,
    )
    .expect("toolset");
    let tool = tools(&toolset).await.remove(0);
    let refused = tool
        .execute(
            context(),
            json!({"pr_number": 3, "repository": "acme/other"}),
        )
        .await;
    assert!(refused.is_err(), "a target outside the list is refused");
    assert!(host.asked.lock().expect("asked").is_empty());
}

#[test]
fn a_toolkit_without_a_credential_reference_is_a_clear_error() {
    let host = Arc::new(RecordingHost::default());
    let mut bare = settings(&json!({}));
    bare.insert(
        "github_configuration".to_owned(),
        json!({"access_token": "x"}),
    );
    assert!(matches!(
        build(&bare, &host),
        Err(GovernedError::InvalidConfiguration)
    ));
    let mut no_repository = settings(&json!({}));
    no_repository.remove("repository");
    assert!(matches!(
        build(&no_repository, &host),
        Err(GovernedError::InvalidConfiguration)
    ));
}

#[test]
fn a_run_without_the_wait_authority_or_selecting_no_wait_is_not_governable() {
    let host = Arc::new(RecordingHost::default());
    assert!(matches!(
        wait_toolset(
            "team-github",
            Some(ToolkitId::from_test_number(77)),
            &settings(&json!({})),
            &policy(),
            None
        ),
        Err(GovernedError::ToolkitNotGovernable)
    ));
    assert!(matches!(
        build(&settings(&json!({"selected_tools": ["read_file"]})), &host),
        Err(GovernedError::ToolkitNotGovernable)
    ));
}

/// The read-only governed providers are named in the shared catalogue under
/// their own key (the Go `Builtin()` list stays the one the mapping tests
/// compare): the same two providers, one read operation each, a static secret.
#[test]
fn the_wait_providers_are_the_catalogues_read_only_governed_providers() {
    let path = concat!(
        env!("CARGO_MANIFEST_DIR"),
        "/../../../testdata/proto/runtime/v1/governed-operations/catalogue.json"
    );
    let catalogue: Value =
        serde_json::from_str(&std::fs::read_to_string(path).expect("catalogue")).expect("JSON");
    let listed = catalogue["read_only_governed_providers"]
        .as_array()
        .expect("read_only_governed_providers");
    assert_eq!(listed.len(), WAIT_PROVIDERS.len());
    for (provider, (name, operation)) in listed.iter().zip(WAIT_PROVIDERS) {
        assert_eq!(provider["provider_type"], name);
        assert_eq!(provider["auth_classes"], json!(["static_secret"]));
        let operations = provider["operations"].as_array().expect("operations");
        assert_eq!(operations.len(), 1, "{name}");
        assert_eq!(operations[0]["id"], operation);
        assert_eq!(operations[0]["class"], "read");
        assert_eq!(operations[0]["resource_kind"], "repository");
    }
    // They are not in `providers`: the worker has no adapter that redeems a
    // credential for them.
    assert!(
        catalogue["providers"]
            .as_array()
            .expect("providers")
            .iter()
            .all(|provider| WAIT_PROVIDERS
                .iter()
                .all(|(name, _)| provider["provider_type"] != *name))
    );
}
