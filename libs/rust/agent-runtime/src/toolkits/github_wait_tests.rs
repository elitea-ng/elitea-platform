//! `wait_for_ci` (ADR-0045 Amendment 1, A1.1) against a scripted wait host:
//! the argument contract, what each platform answer does to the tool, the
//! one-wait-per-response rule and that the tool is only offered to a run
//! that lends the wait authority.

use std::collections::{BTreeMap, VecDeque};
use std::sync::{Arc, Mutex};

use adk_core::{ReadonlyContext, Tool, ToolContext};
use adk_tool::SimpleToolContext;
use async_trait::async_trait;
use elitea_object_ids::ToolkitId;
use serde_json::{Value, json};

use super::families::github::client::{GitHubApi, GitHubClient};
use super::families::github::config::GitHubToolkitConfig;
use super::families::github::external_wait::{
    ExternalWaitAuthority, ONE_WAIT_PER_RESPONSE, WAIT_FOR_CI,
};
use super::families::github::tools::{
    WaitBinding, build_github_toolset, test_build_with_waits, tool_catalog,
};
use super::github_writes_tests::{Script, settings};
use super::policy::ToolAdmissionPolicy;
use crate::host::{
    CI_CHECKS_COMPLETED, ExternalWaitHost, ExternalWaitOutcome, ExternalWaitRequest, HostError,
    HostErrorCode,
};
use crate::tool_category::{ToolCategory, declared_category};

/// A host answering from a script and remembering what it was asked.
#[derive(Default)]
struct ScriptedHost {
    answers: Mutex<VecDeque<Result<ExternalWaitOutcome, HostError>>>,
    asked: Mutex<Vec<ExternalWaitRequest>>,
}

impl ScriptedHost {
    fn answering(answers: Vec<Result<ExternalWaitOutcome, HostError>>) -> Arc<Self> {
        Arc::new(Self {
            answers: Mutex::new(answers.into()),
            asked: Mutex::default(),
        })
    }

    fn asked(&self) -> Vec<ExternalWaitRequest> {
        self.asked.lock().expect("asked").clone()
    }
}

#[async_trait]
impl ExternalWaitHost for ScriptedHost {
    async fn admit(&self, request: &ExternalWaitRequest) -> Result<ExternalWaitOutcome, HostError> {
        self.asked.lock().expect("asked").push(request.clone());
        self.answers
            .lock()
            .expect("answers")
            .pop_front()
            .expect("a scripted answer")
    }
}

/// A host that refuses every wait: for tests that only build the tool.
pub(super) struct NoWaitHost;

#[async_trait]
impl ExternalWaitHost for NoWaitHost {
    async fn admit(
        &self,
        _request: &ExternalWaitRequest,
    ) -> Result<ExternalWaitOutcome, HostError> {
        Err(HostError::new(
            HostErrorCode::AuthorizationFailed,
            "no waits",
        ))
    }
}

fn context(call_id: &str) -> Arc<dyn ToolContext> {
    Arc::new(
        SimpleToolContext::new("github-wait-test")
            .with_session_id("session-1")
            .with_function_call_id(call_id),
    )
}

struct Rig {
    tool: Arc<dyn Tool>,
    authority: ExternalWaitAuthority,
}

async fn rig(host: &Arc<ScriptedHost>) -> Rig {
    let config = GitHubToolkitConfig::parse(&settings(&[])).expect("config");
    let client = Arc::new(
        GitHubClient::test_with_transport(config, Arc::new(Script::default())).expect("client"),
    );
    let api: Arc<dyn GitHubApi> = client;
    let policy = Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).expect("policy"));
    let authority = ExternalWaitAuthority::new(host.clone());
    let waits = WaitBinding {
        toolkit_id: ToolkitId::from_test_number(77),
        authority: authority.clone(),
    };
    let toolset = test_build_with_waits(
        "team-github",
        "EliteaAI/elitea-platform",
        &[WAIT_FOR_CI.to_owned()],
        &policy,
        &api,
        &waits,
    )
    .expect("toolset");
    let readonly: Arc<dyn ReadonlyContext> = Arc::new(SimpleToolContext::new("github-wait-test"));
    let tools = adk_core::Toolset::tools(&toolset, readonly)
        .await
        .expect("tools");
    let tool = tools
        .into_iter()
        .find(|tool| tool.name() == WAIT_FOR_CI)
        .expect("wait_for_ci is offered");
    Rig { tool, authority }
}

impl Rig {
    async fn call(&self, call_id: &str, arguments: Value) -> adk_core::Result<Value> {
        self.tool.execute(context(call_id), arguments).await
    }
}

#[tokio::test]
async fn the_wait_never_writes_but_may_end_the_run() {
    let rig = rig(&ScriptedHost::answering(Vec::new())).await;
    assert!(rig.tool.is_read_only());
    assert!(
        !rig.tool.is_concurrency_safe(),
        "it runs alone, in the model's order"
    );
    assert_eq!(
        declared_category("github", WAIT_FOR_CI),
        Some(ToolCategory::Read)
    );
    let schema = rig.tool.parameters_schema().expect("schema");
    assert_eq!(schema["additionalProperties"], false);
    assert!(
        tool_catalog().iter().any(|(name, _)| *name == WAIT_FOR_CI),
        "the toolkit editor lists it"
    );
}

#[tokio::test]
async fn invalid_arguments_never_reach_the_platform() {
    let host = ScriptedHost::answering(Vec::new());
    let rig = rig(&host).await;
    let too_many: Vec<String> = (0..21).map(|index| format!("check {index}")).collect();
    let long_name = "x".repeat(201);
    // Main accepts a ref of at most 255 bytes.
    let long_ref = "r".repeat(256);
    let cases = [
        ("neither", json!({})),
        ("both", json!({"pr_number": 7, "ref": "main"})),
        ("zero pr", json!({"pr_number": 0})),
        ("text pr", json!({"pr_number": "7"})),
        ("empty ref", json!({"ref": " "})),
        ("256-byte ref", json!({"ref": long_ref})),
        ("unknown key", json!({"pr_number": 7, "poll_seconds": 5})),
        (
            "bad repository",
            json!({"pr_number": 7, "repository": "nope"}),
        ),
        (
            "21 check names",
            json!({"pr_number": 7, "check_names": too_many}),
        ),
        (
            "long check name",
            json!({"pr_number": 7, "check_names": [long_name]}),
        ),
        (
            "empty check name",
            json!({"pr_number": 7, "check_names": [""]}),
        ),
        (
            "text required_only",
            json!({"pr_number": 7, "required_only": "yes"}),
        ),
        (
            "zero timeout",
            json!({"pr_number": 7, "timeout_minutes": 0}),
        ),
        (
            "two days and a minute",
            json!({"pr_number": 7, "timeout_minutes": 2881}),
        ),
        ("not an object", json!([7])),
    ];
    for (label, arguments) in cases {
        assert!(rig.call("call-1", arguments).await.is_err(), "{label}");
    }
    assert_eq!(host.asked().len(), 0);
    assert!(rig.authority.state().admitted().is_none());
}

#[tokio::test]
async fn valid_arguments_are_sent_as_the_spec_without_null_keys() {
    let finished = json!({"status": "finished", "conclusion": "success"});
    let host = ScriptedHost::answering(vec![Ok(ExternalWaitOutcome::Finished(finished.clone()))]);
    let rig = rig(&host).await;
    let answer = rig
        .call(
            "call-7",
            json!({
                "ref": "feature/ci",
                "pr_number": null,
                "repository": "EliteaAI/elitea-platform",
                "check_names": ["CI / fast-gate"],
                "required_only": true,
                "timeout_minutes": 2880
            }),
        )
        .await
        .expect("finished");
    assert_eq!(answer, finished);
    let asked = host.asked();
    assert_eq!(asked.len(), 1);
    assert_eq!(asked[0].toolkit_id, ToolkitId::from_test_number(77));
    assert_eq!(asked[0].tool_call_id, "call-7");
    assert_eq!(asked[0].condition_type, CI_CHECKS_COMPLETED);
    let spec: Value = serde_json::from_slice(&asked[0].spec_json).expect("a JSON spec");
    assert_eq!(
        spec,
        json!({
            "ref": "feature/ci",
            "repository": "EliteaAI/elitea-platform",
            "check_names": ["CI / fast-gate"],
            "required_only": true,
            "timeout_minutes": 2880
        })
    );
    assert!(rig.authority.state().admitted().is_none());
}

#[tokio::test]
async fn a_finished_or_refused_wait_returns_the_result_and_leaves_no_wait() {
    let refused = json!({"status": "refused", "reason": "waits_disabled"});
    let host = ScriptedHost::answering(vec![
        Ok(ExternalWaitOutcome::Refused(refused.clone())),
        Ok(ExternalWaitOutcome::Finished(json!({"status": "finished"}))),
    ]);
    let rig = rig(&host).await;
    assert_eq!(
        rig.call("call-1", json!({"pr_number": 7}))
            .await
            .expect("refused"),
        refused
    );
    assert_eq!(
        rig.call("call-2", json!({"pr_number": 7}))
            .await
            .expect("finished"),
        json!({"status": "finished"})
    );
    assert_eq!(host.asked().len(), 2, "no wait held the run back");
    assert!(rig.authority.state().admitted().is_none());
}

#[tokio::test]
async fn an_admitted_wait_is_recorded_and_a_second_one_is_refused_locally() {
    let host = ScriptedHost::answering(vec![Ok(ExternalWaitOutcome::Admitted {
        wait_id: "0b6f0e0a-1d6e-4a55-9a59-5d5d4d2b6a10".to_owned(),
    })]);
    let rig = rig(&host).await;
    let arguments = json!({"pr_number": 7, "timeout_minutes": 30});
    let answer = rig
        .call("call-1", arguments.clone())
        .await
        .expect("admitted");
    assert_eq!(answer["status"], "waiting");
    let admitted = rig.authority.state().admitted().expect("a wait");
    assert_eq!(admitted.tool_call_id, "call-1");
    assert_eq!(admitted.wait_id, "0b6f0e0a-1d6e-4a55-9a59-5d5d4d2b6a10");
    assert_eq!(admitted.toolkit_name, "team-github");
    assert_eq!(admitted.toolkit_id, ToolkitId::from_test_number(77));
    assert_eq!(admitted.arguments, arguments);

    let second = rig
        .call("call-2", json!({"pr_number": 8}))
        .await
        .expect("a refusal is a result");
    assert_eq!(
        second,
        json!({"status": "refused", "reason": ONE_WAIT_PER_RESPONSE})
    );
    assert_eq!(host.asked().len(), 1, "the second call never reached Main");
    assert_eq!(
        rig.authority
            .state()
            .admitted()
            .expect("still one")
            .tool_call_id,
        "call-1"
    );
}

#[tokio::test]
async fn a_host_failure_is_an_error_the_model_can_read_and_leaves_no_wait() {
    let host = ScriptedHost::answering(vec![Err(HostError::new(
        HostErrorCode::DependencyUnavailable,
        "down",
    ))]);
    let rig = rig(&host).await;
    assert!(rig.call("call-1", json!({"pr_number": 7})).await.is_err());
    assert!(rig.authority.state().admitted().is_none());
}

#[tokio::test]
async fn the_tool_is_not_offered_without_the_wait_authority() {
    let policy = Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).expect("policy"));
    let readonly: Arc<dyn ReadonlyContext> = Arc::new(SimpleToolContext::new("github-wait-test"));
    // Every tool the toolkit serves: no wait.
    let all = build_github_toolset(
        "team-github",
        GitHubToolkitConfig::parse(&settings(&[])).expect("config"),
        &policy,
        None,
        None,
    )
    .expect("toolset");
    let names: Vec<String> = adk_core::Toolset::tools(&all, readonly.clone())
        .await
        .expect("tools")
        .iter()
        .map(|tool| tool.name().to_owned())
        .collect();
    assert_ne!(names.len(), 0);
    assert!(!names.iter().any(|name| name == WAIT_FOR_CI));
    // A selection that names it keeps the tools that are served.
    let selected = build_github_toolset(
        "team-github",
        GitHubToolkitConfig::parse(&settings(&["get_me", WAIT_FOR_CI])).expect("config"),
        &policy,
        None,
        None,
    )
    .expect("toolset");
    let names: Vec<String> = adk_core::Toolset::tools(&selected, readonly.clone())
        .await
        .expect("tools")
        .iter()
        .map(|tool| tool.name().to_owned())
        .collect();
    assert_eq!(names, ["get_me"]);
    // With the authority, the same selection offers it.
    let waits = WaitBinding {
        toolkit_id: ToolkitId::from_test_number(5),
        authority: ExternalWaitAuthority::new(ScriptedHost::answering(Vec::new())),
    };
    let offered = build_github_toolset(
        "team-github",
        GitHubToolkitConfig::parse(&settings(&["get_me", WAIT_FOR_CI])).expect("config"),
        &policy,
        None,
        Some(&waits),
    )
    .expect("toolset");
    let names: Vec<String> = adk_core::Toolset::tools(&offered, readonly)
        .await
        .expect("tools")
        .iter()
        .map(|tool| tool.name().to_owned())
        .collect();
    assert_eq!(names, ["get_me", WAIT_FOR_CI]);
}
