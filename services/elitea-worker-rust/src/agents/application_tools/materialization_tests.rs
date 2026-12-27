//! Frozen-version materialization entry fixtures. No presentation catalog is supplied.

use super::*;
use crate::agents::assembly_tests::ordinary_request;
use crate::agents::model_scope::ModelScopeBackend;
use crate::agents::request::AgentExecutionKind;
use crate::protocol::control::test_runtime_context_authority;
use crate::transport::input_content::content_fake::{
    ContextAnswer, ContextCall, ContextRoutes, Routes,
};
use crate::transport::openai_compatible_facade::{
    CapturedModelRequests, TestModelGatewayOutcome, test_model_gateway_client,
    test_model_gateway_config, test_model_gateway_response,
};
use crate::transport::runtime_context::{RuntimeContextClient, RuntimeContextConfig};
use adk_rust::graph::Checkpointer as _;
use bytes::Bytes;
use elitea_object_ids::{DelegationGrantId, ToolkitId};
use http::Response;
use http_body_util::Full;
use std::sync::Mutex as StdMutex;
use std::time::Duration;
use tonic::body::Body;

const THREAD: &str = "materialization-thread";
const STATIC_GRAPH: &str = "interrupt_after: [tick]\nstate: {input: str, messages: list, count: {type: int, value: 0}, answer: str}\nentry_point: tick\nnodes:\n  - id: tick\n    type: state_modifier\n    template: '{{ count + 1 }}'\n    input: [count]\n    output: [count]\n    transition: report\n  - id: report\n    type: state_modifier\n    template: 'COUNT {{ count }}'\n    input: [count]\n    output: [answer]\n    transition: END\n";
const PLAIN_GRAPH: &str = "state: {input: str, messages: list, answer: str}\nentry_point: report\nnodes:\n  - id: report\n    type: state_modifier\n    template: 'DONE {{ input }}'\n    input: [input]\n    output: [answer]\n    transition: END\n";
const DELEGATE_GRAPH: &str = "state: {input: str, messages: list, answer: str}\nentry_point: delegate\nnodes:\n  - id: delegate\n    type: agent\n    tool: worker\n    input_mapping: {task: {type: variable, value: input}}\n    output: [answer]\n    transition: END\n";

type Identity = (u64, u64);

/// The test number a GUID of `from_test_number` carries: its last twelve digits.
fn test_number(guid: &str) -> Option<u64> {
    if !guid
        .parse::<ApplicationId>()
        .is_ok_and(ApplicationId::is_valid)
    {
        return None;
    }
    guid.get(24..)?.parse::<u64>().ok()
}

struct FrozenVersions {
    versions: BTreeMap<Identity, Value>,
    fingerprints: BTreeMap<Identity, String>,
    data_classes: BTreeMap<Identity, Vec<&'static str>>,
    reads: Arc<StdMutex<Vec<Identity>>>,
}
#[tonic::async_trait]
impl ContextRoutes for FrozenVersions {
    async fn answer(&self, call: ContextCall) -> Result<ContextAnswer, tonic::Status> {
        let path = call.route;
        let value = if path == "elitea-client-token" {
            json!({"schema_version":"elitea.runtime.elitea-client-token.v1", "project_id": "00000000-0000-0000-0000-000000000017", "token":"fixture-materialization-token"})
        } else {
            let parts = path.split('/').collect::<Vec<_>>();
            let identity = parts
                .get(parts.len() - 3)
                .and_then(|v| test_number(v))
                .zip(parts.last().and_then(|v| test_number(v)))
                .ok_or_else(|| tonic::Status::unavailable("fixture route"))?;
            self.reads.lock().unwrap().push(identity);
            let version = self
                .versions
                .get(&identity)
                .ok_or_else(|| tonic::Status::unavailable("fixture version"))?;
            let mut value = json!({"schema_version":"elitea.runtime.application-version.v1", "project_id": "00000000-0000-0000-0000-000000000017",
                "application_id":ApplicationId::from_test_number(u128::from(identity.0)),
                "version_id":ApplicationVersionId::from_test_number(u128::from(identity.1)),"version_details":version});
            if let Some(fingerprint) = self.fingerprints.get(&identity) {
                value["frozen_definition_sha256"] = json!(fingerprint);
            }
            if let Some(classes) = self.data_classes.get(&identity) {
                value["data_classes"] = json!(classes);
            }
            value
        };
        Ok(ContextAnswer::from(&value))
    }
}
fn reference(identity: Identity, kind: &str, alias: &str) -> Value {
    json!({"id":ToolkitId::from_test_number(u128::from(identity.0)),"type":"application","name":alias,"toolkit_name":alias,
        "agent_type":kind,"author_id":"00000000-0000-0000-0000-000000000011","settings":{
            "application_id":ApplicationId::from_test_number(u128::from(identity.0)),
            "application_version_id":ApplicationVersionId::from_test_number(u128::from(identity.1))},
        "meta":{},"variables":[],"is_pinned":false,"created_at":"2026-08-21T10:00:00Z"})
}
fn version(kind: &str, instructions: &str, tools: Vec<Value>) -> Value {
    json!({"agent_type":kind,"instructions":instructions,"meta":{},"variables":[],"tools":Value::Array(tools),
        "llm_settings":{"model_name":"child-model","model_project_id": "00000000-0000-0000-0000-000000000023","max_tokens":2048,
            "reasoning_effort":null,"temperature":0.2,"openai_compatible":true}})
}
fn tool_call_response() -> Response<Body> {
    let raw = concat!(
        "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"inner-call\",\"type\":\"function\",\"function\":{\"name\":\"elitea_agent_9ab319ba14f3ad33742e9bd7\",\"arguments\":\"{\\\"task\\\":\\\"inner work\\\"}\"}}]},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n",
        "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n"
    );
    test_model_gateway_response(Body::new(Full::<Bytes>::from(raw)))
}
struct Fixture {
    platform: PlatformClient,
    facade: Arc<ModelFacade>,
    reads: Arc<StdMutex<Vec<Identity>>>,
    models: CapturedModelRequests,
}
impl Fixture {
    fn new(versions: BTreeMap<Identity, Value>) -> Self {
        Self::with_outcome(versions, tool_call_response())
    }
    fn with_outcome(versions: BTreeMap<Identity, Value>, response: Response<Body>) -> Self {
        Self::with_outcomes(versions, vec![response])
    }
    fn with_outcomes(versions: BTreeMap<Identity, Value>, responses: Vec<Response<Body>>) -> Self {
        Self::with_outcomes_and_fingerprints(versions, responses, BTreeMap::new())
    }
    fn with_outcomes_and_fingerprints(
        versions: BTreeMap<Identity, Value>,
        responses: Vec<Response<Body>>,
        fingerprints: BTreeMap<Identity, String>,
    ) -> Self {
        Self::with_registry(versions, responses, fingerprints, BTreeMap::new())
    }
    /// Versions whose envelopes declare registry data classes (ADR-0044
    /// decision 3).
    fn with_data_classes(
        versions: BTreeMap<Identity, Value>,
        data_classes: BTreeMap<Identity, Vec<&'static str>>,
    ) -> Self {
        Self::with_registry(versions, vec![], BTreeMap::new(), data_classes)
    }
    fn with_registry(
        versions: BTreeMap<Identity, Value>,
        responses: Vec<Response<Body>>,
        fingerprints: BTreeMap<Identity, String>,
        data_classes: BTreeMap<Identity, Vec<&'static str>>,
    ) -> Self {
        let reads = Arc::new(StdMutex::new(Vec::new()));
        let rpc = RuntimeContextClient::with_rpc(
            Routes(FrozenVersions {
                versions,
                fingerprints,
                data_classes,
                reads: reads.clone(),
            }),
            RuntimeContextConfig {
                origin: "https://content.internal".to_owned(),
                deadline: Duration::from_secs(1),
                max_response_bytes: 32 * 1024,
                max_application_response_bytes: 1024 * 1024,
                max_attachment_response_bytes: 1024 * 1024,
                max_artifact_response_bytes: 2 * 1024 * 1024,
            },
        )
        .unwrap();
        let (gateway, models) = test_model_gateway_client(
            responses
                .into_iter()
                .map(TestModelGatewayOutcome::Response)
                .collect(),
            test_model_gateway_config(),
        )
        .unwrap();
        Self {
            platform: PlatformClient::new(Arc::new(rpc)),
            facade: Arc::new(ModelFacade::from_gateway(gateway)),
            reads,
            models,
        }
    }
    async fn build(
        &self,
        root: Value,
    ) -> Result<
        (
            Option<MaterializedApplicationRuntime>,
            Vec<SkippedApplicationChild>,
        ),
        NativeAgentAssemblyError,
    > {
        self.build_continuing(root, ApplicationContinuation::Scoped)
            .await
    }
    async fn build_continuing(
        &self,
        root: Value,
        continuation: ApplicationContinuation,
    ) -> Result<
        (
            Option<MaterializedApplicationRuntime>,
            Vec<SkippedApplicationChild>,
        ),
        NativeAgentAssemblyError,
    > {
        // These fixtures test composition bounds, which reach deeper than
        // the default delegation depth (6): they run under the highest one.
        let deepest = elitea_agent_runtime::delegation::DelegationPolicy::new(
            elitea_agent_runtime::delegation::MAX_MAX_DEPTH,
            elitea_agent_runtime::delegation::NarrowingMode::Enforce,
            [],
        )
        .unwrap();
        self.build_delegated(
            root,
            continuation,
            DelegationScope::root(Arc::new(deepest), GrantSet::unconstrained()),
        )
        .await
    }
    /// Build under the caller's delegation `scope` (ADR-0044 decision 3).
    async fn build_delegated(
        &self,
        root: Value,
        continuation: ApplicationContinuation,
        scope: DelegationScope,
    ) -> Result<
        (
            Option<MaterializedApplicationRuntime>,
            Vec<SkippedApplicationChild>,
        ),
        NativeAgentAssemblyError,
    > {
        let authority = test_runtime_context_authority();
        let context = Arc::new(
            self.platform
                .redeem_elitea_context(&authority)
                .await
                .unwrap(),
        );
        let root_version = version("agent", "Root", vec![root]);
        let frozen =
            FrozenToolSnapshot::from_version_details(root_version.as_object().unwrap()).unwrap();
        let policy = Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).unwrap());
        let profile =
            OrdinaryNoToolProfile::validate(&ordinary_request(AgentExecutionKind::Application))
                .unwrap();
        let model_sessions = ModelScopeSessions::new(
            ModelScopeBackend::Local(Arc::new(adk_rust::session::InMemorySessionService::new())),
            "execution-materialization".to_owned(),
            1,
            [1; 32],
        );
        // Test the same internal entry path without changing production admission.
        materialize_application_runtime(
            &frozen.apply_policy(&policy),
            &self.platform,
            &authority,
            context,
            &profile,
            ApplicationToolDependencies::new(
                self.facade.clone(),
                policy,
                Arc::new(crate::toolkits::AdkHttpMcpConnector::new()),
                &Map::new(),
            )
            .with_model_scopes(model_sessions)
            .with_conversation_thread(THREAD.to_owned())
            .with_materialization(ApplicationMaterializationPath::new(continuation))
            .with_delegation(scope),
            None,
        )
        .await
    }
    async fn saved_tool_runtimes(
        &self,
    ) -> (
        crate::agents::graph::compiler::PipelineDefinition,
        crate::agents::graph::compiler::PipelineNodeRuntimes,
    ) {
        self.saved_tool_runtimes_for((31, 41)).await
    }
    async fn saved_tool_runtimes_for(
        &self,
        application: (u64, u64),
    ) -> (
        crate::agents::graph::compiler::PipelineDefinition,
        crate::agents::graph::compiler::PipelineNodeRuntimes,
    ) {
        let authority = test_runtime_context_authority();
        let context = Arc::new(
            self.platform
                .redeem_elitea_context(&authority)
                .await
                .unwrap(),
        );
        let policy = Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).unwrap());
        let fallback =
            OrdinaryNoToolProfile::validate(&ordinary_request(AgentExecutionKind::Application))
                .unwrap();
        let model_sessions = ModelScopeSessions::new(
            ModelScopeBackend::Local(Arc::new(adk_rust::session::InMemorySessionService::new())),
            "execution-materialization".to_owned(),
            1,
            [1; 32],
        );
        let (sender, _receiver) = pipeline_node_event_channel();
        let (definition, actual, _, _, _) = materialize_saved_pipeline_tool(
            &self.platform,
            &authority,
            context,
            self.facade.clone(),
            &(Arc::new(crate::toolkits::AdkHttpMcpConnector::new()) as Arc<dyn McpConnector>),
            &Map::new(),
            policy,
            &fallback,
            sender,
            (
                ApplicationId::from_test_number(u128::from(application.0)),
                ApplicationVersionId::from_test_number(u128::from(application.1)),
            ),
            None,
            model_sessions,
            None,
            THREAD.to_owned(),
            ApplicationMaterializationPath::default(),
            None,
            crate::agents::pipeline::NestedPipelineCapabilities::default(),
        )
        .await
        .unwrap()
        .expect("the default delegation scope admits the pipeline");
        (definition, actual)
    }
}
struct Context {
    invocation: &'static str,
    content: Content,
    actions: StdMutex<adk_rust::EventActions>,
}
#[async_trait]
impl ReadonlyContext for Context {
    fn invocation_id(&self) -> &str {
        self.invocation
    }
    fn agent_name(&self) -> &'static str {
        "root-agent"
    }
    fn user_id(&self) -> &'static str {
        "user-1"
    }
    fn app_name(&self) -> &'static str {
        "elitea-agent-v1"
    }
    fn session_id(&self) -> &str {
        THREAD
    }
    fn branch(&self) -> &str {
        APPLICATION_BRANCH_ROOT
    }
    fn user_content(&self) -> &Content {
        &self.content
    }
}
#[async_trait]
impl CallbackContext for Context {
    fn artifacts(&self) -> Option<Arc<dyn Artifacts>> {
        None
    }
}
#[async_trait]
impl ToolContext for Context {
    fn function_call_id(&self) -> &'static str {
        "root-call"
    }
    fn actions(&self) -> adk_rust::EventActions {
        self.actions.lock().unwrap().clone()
    }
    fn set_actions(&self, actions: adk_rust::EventActions) {
        *self.actions.lock().unwrap() = actions;
    }
    async fn search_memory(&self, _query: &str) -> adk_rust::Result<Vec<adk_rust::MemoryEntry>> {
        Ok(Vec::new())
    }
}
async fn execute(runtime: &MaterializedApplicationRuntime) -> (Value, Vec<Event>) {
    let entry = &runtime.tools[0];
    let mut original = Event::new("original-turn");
    original.id = "original-batch".to_owned();
    original.author = "root-agent".to_owned();
    original.branch = APPLICATION_BRANCH_ROOT.to_owned();
    original.llm_response.content = Some(Content {
        role: "model".to_owned(),
        parts: vec![Part::FunctionCall {
            name: entry.tool.name().to_owned(),
            args: json!({"task":"root work"}),
            id: Some("root-call".to_owned()),
            thought_signature: None,
        }],
    });
    runtime
        .resume
        .observe_call_lineage(&original)
        .await
        .unwrap();
    let result = runtime.tools[0]
        .tool
        .execute(
            Arc::new(Context {
                invocation: "original-turn",
                content: Content::new("user"),
                actions: StdMutex::default(),
            }),
            json!({"task":"root work"}),
        )
        .await
        .unwrap();
    let mut receiver = runtime.events.take().await.unwrap();
    let mut events = vec![original];
    while let Ok(signal) = receiver.try_recv() {
        events.push(application_signal_event(signal).unwrap());
    }
    runtime.events.restore(receiver).await.unwrap();
    (result, events)
}
fn versions() -> BTreeMap<Identity, Value> {
    BTreeMap::from([
        (
            (31, 41),
            version(
                "pipeline",
                DELEGATE_GRAPH,
                vec![reference((32, 42), "agent", "worker")],
            ),
        ),
        (
            (32, 42),
            version(
                "agent",
                "Call the saved graph.",
                vec![reference((33, 43), "pipeline", "inner")],
            ),
        ),
        ((33, 43), version("pipeline", STATIC_GRAPH, vec![])),
    ])
}

#[tokio::test]
async fn saved_agent_materialization_retains_sealed_identity_and_definition_digest() {
    let fixture = Fixture::with_outcomes_and_fingerprints(
        BTreeMap::from([((32, 42), version("agent", "Frozen task", vec![]))]),
        vec![],
        BTreeMap::from([((32, 42), "12".repeat(32))]),
    );
    let (materialized, skipped) = fixture
        .build(reference((32, 42), "agent", "worker alias"))
        .await
        .unwrap();
    assert_eq!(skipped, []);
    let runtime = materialized.unwrap();
    assert_eq!(runtime.tools.len(), 1);
    assert_eq!(runtime.tools[0].alias, "worker alias");
    let fingerprint = runtime.tools[0].saved_agent_fingerprint.unwrap();
    assert_eq!(
        fingerprint.application_id(),
        ApplicationId::from_test_number(32)
    );
    assert_eq!(
        fingerprint.version_id(),
        ApplicationVersionId::from_test_number(42)
    );
    assert_eq!(fingerprint.definition_digest(), [0x12; 32]);
    assert_eq!(*fixture.reads.lock().unwrap(), vec![(32, 42)]);
    assert!(fixture.models.lock().unwrap().is_empty());
}

#[tokio::test]
async fn saved_agent_alias_does_not_replace_immutable_resolved_identity() {
    let mut fingerprints = Vec::new();
    for alias in ["worker", "renamed worker"] {
        let fixture = Fixture::with_outcomes_and_fingerprints(
            BTreeMap::from([((32, 42), version("agent", "Frozen task", vec![]))]),
            vec![],
            BTreeMap::from([((32, 42), "12".repeat(32))]),
        );
        let (runtime, _) = fixture
            .build(reference((32, 42), "agent", alias))
            .await
            .unwrap();
        fingerprints.push(runtime.unwrap().tools[0].saved_agent_fingerprint.unwrap());
        assert_eq!(*fixture.reads.lock().unwrap(), vec![(32, 42)]);
        assert!(fixture.models.lock().unwrap().is_empty());
    }
    assert!(fingerprints[0] == fingerprints[1]);
}

#[tokio::test]
async fn same_agent_alias_retains_distinct_saved_versions_and_definitions() {
    let mut fingerprints = Vec::new();
    for (identity, instructions, digest) in [
        ((32, 42), "First definition", "12".repeat(32)),
        ((32, 43), "Second definition", "34".repeat(32)),
    ] {
        let fixture = Fixture::with_outcomes_and_fingerprints(
            BTreeMap::from([(identity, version("agent", instructions, vec![]))]),
            vec![],
            BTreeMap::from([(identity, digest)]),
        );
        let (runtime, _) = fixture
            .build(reference(identity, "agent", "worker"))
            .await
            .unwrap();
        let fingerprint = runtime.unwrap().tools[0].saved_agent_fingerprint.unwrap();
        assert_eq!(
            fingerprint.application_id(),
            ApplicationId::from_test_number(u128::from(identity.0))
        );
        assert_eq!(
            fingerprint.version_id(),
            ApplicationVersionId::from_test_number(u128::from(identity.1))
        );
        fingerprints.push(fingerprint);
        assert!(fixture.models.lock().unwrap().is_empty());
    }
    assert!(fingerprints[0] != fingerprints[1]);
    assert_ne!(
        fingerprints[0].definition_digest(),
        fingerprints[1].definition_digest()
    );
}

#[tokio::test]
async fn legacy_saved_agent_materialization_retains_no_editable_fingerprint_authority() {
    let mut child = version("agent", "Frozen task", vec![]);
    child["meta"]["frozen_definition_sha256"] = json!("12".repeat(32));
    let fixture = Fixture::with_outcomes(BTreeMap::from([((32, 42), child)]), vec![]);
    let (runtime, _) = fixture
        .build(reference((32, 42), "agent", "worker"))
        .await
        .unwrap();
    assert!(runtime.unwrap().tools[0].saved_agent_fingerprint.is_none());
    assert_eq!(*fixture.reads.lock().unwrap(), vec![(32, 42)]);
    assert!(fixture.models.lock().unwrap().is_empty());
}

#[tokio::test]
async fn saved_graph_entry_builds_descendant_catalog_and_real_nested_static_tool() {
    let fixture = Fixture::new(versions());
    let (runtime, skipped) = fixture
        .build(reference((31, 41), "pipeline", "outer"))
        .await
        .unwrap();
    assert_eq!(skipped, []);
    let runtime = runtime.unwrap();
    let graph = runtime
        .presentations
        .child_tools("elitea_agent_b8da75fd4ad41254fab02070")
        .unwrap();
    let agent = graph
        .child_tools("elitea_agent_2fff8df93d84de7cd81251b2")
        .unwrap();
    assert!(agent.contains_runtime_tool("elitea_agent_9ab319ba14f3ad33742e9bd7"));
    let (result, events) = execute(&runtime).await;
    assert_eq!(nested_application_interrupt_ids(&result).unwrap().len(), 1);
    let leaf = events
        .iter()
        .find(|event| static_pipeline_tool_pause(event).unwrap().is_some())
        .unwrap();
    let pause = static_pipeline_tool_pause(leaf).unwrap().unwrap();
    assert!(pause.thread_id.starts_with(THREAD));
    assert!(
        leaf.provider_metadata
            .contains_key(crate::agents::application_pipeline::BOUNDARY_LEDGER_KEY)
    );
    let requests = fixture.models.lock().unwrap();
    assert_eq!(requests.len(), 1);
    let body: Value = serde_json::from_slice(&requests[0].body).unwrap();
    assert_eq!(
        body["tools"][0]["function"]["name"],
        "elitea_agent_9ab319ba14f3ad33742e9bd7"
    );
    assert_eq!(
        *fixture.reads.lock().unwrap(),
        vec![(31, 41), (32, 42), (33, 43)]
    );
}
#[tokio::test]
async fn ordinary_agent_entry_materializes_its_frozen_pipeline_attachments() {
    let fixture = Fixture::new(versions());
    let (runtime, skipped) = fixture
        .build(reference((32, 42), "agent", "worker"))
        .await
        .unwrap();
    assert_eq!(skipped, []);
    let runtime = runtime.unwrap();
    assert!(
        runtime
            .presentations
            .child_tools("elitea_agent_2fff8df93d84de7cd81251b2")
            .unwrap()
            .contains_runtime_tool("elitea_agent_9ab319ba14f3ad33742e9bd7")
    );
    let (result, events) = execute(&runtime).await;
    assert_eq!(nested_application_interrupt_ids(&result).unwrap().len(), 1);
    let pause = events
        .iter()
        .find_map(|event| static_pipeline_tool_pause(event).unwrap())
        .unwrap();
    assert!(pause.thread_id.starts_with(THREAD));
    assert_eq!(fixture.models.lock().unwrap().len(), 1);
}
#[tokio::test]
async fn saved_graph_entry_keeps_actual_descendant_presentations_across_graph_wrappers() {
    let mut input = versions();
    input.insert(
        (30, 40),
        version(
            "pipeline",
            DELEGATE_GRAPH,
            vec![reference((31, 41), "pipeline", "worker")],
        ),
    );
    let fixture = Fixture::new(input);
    let (runtime, skipped) = fixture
        .build(reference((30, 40), "pipeline", "outer"))
        .await
        .unwrap();
    assert_eq!(skipped, []);
    let runtime = runtime.unwrap();
    let catalog = runtime
        .presentations
        .child_tools("elitea_agent_4b4b06847b009a26ebb78693")
        .unwrap()
        .child_tools("worker")
        .unwrap()
        .child_tools("elitea_agent_2fff8df93d84de7cd81251b2")
        .unwrap();
    assert!(catalog.contains_runtime_tool("elitea_agent_9ab319ba14f3ad33742e9bd7"));
    assert!(fixture.models.lock().unwrap().is_empty());
}
#[tokio::test]
async fn mixed_graph_agent_cycle_is_refused_before_provider_effects() {
    let mut input = versions();
    input.insert(
        (32, 42),
        version(
            "agent",
            "Cycle",
            vec![reference((31, 41), "pipeline", "cycle")],
        ),
    );
    let fixture = Fixture::new(input);
    assert_refused_as_composition_bound(
        fixture
            .build(reference((31, 41), "pipeline", "outer"))
            .await,
        super::bound::CYCLE,
    );
    assert!(fixture.models.lock().unwrap().is_empty());
    assert_eq!(
        *fixture.reads.lock().unwrap(),
        vec![(31, 41), (32, 42), (31, 41)]
    );
}
/// FU-244: a bound violation (cycle, graph depth, ordinary-scope budget) deep inside a saved
/// pipeline is an authoring error of the composition. It is refused with the typed composition
/// cause before any model call, never dropped as one edge or skipped as an unavailable tool.
fn assert_refused_as_composition_bound(
    result: Result<
        (
            Option<MaterializedApplicationRuntime>,
            Vec<SkippedApplicationChild>,
        ),
        NativeAgentAssemblyError,
    >,
    detail: &str,
) {
    let Err(error) = result else {
        panic!("a composition bound violation must be refused");
    };
    assert!(super::is_composition_bound(&error), "{error:?}");
    assert_eq!(
        error
            .cause()
            .and_then(elitea_agent_runtime::assembly_error::NativeAgentAssemblyCause::detail),
        Some(detail)
    );
}
fn two_scope_versions() -> BTreeMap<Identity, Value> {
    let mut input = versions();
    input.insert(
        (33, 43),
        version(
            "pipeline",
            DELEGATE_GRAPH,
            vec![reference((34, 44), "agent", "worker")],
        ),
    );
    input.insert(
        (34, 44),
        version(
            "agent",
            "Call the final saved graph.",
            vec![reference((35, 45), "pipeline", "final")],
        ),
    );
    input.insert((35, 45), version("pipeline", STATIC_GRAPH, vec![]));
    input
}
fn final_tool_call_response() -> Response<Body> {
    let delta = json!({"choices":[{"delta":{"tool_calls":[{"index":0,"id":"final-call","type":"function","function":{"name":"elitea_agent_4bcd02bb57a2e6339352f2d6","arguments":"{\"task\":\"final work\"}"}}]},"finish_reason":null}]}).to_string();
    let raw = format!(
        "data: {delta}\n\ndata: {{\"choices\":[{{\"delta\":{{}},\"finish_reason\":\"tool_calls\"}}]}}\n\ndata: [DONE]\n\n"
    );
    test_model_gateway_response(Body::new(Full::<Bytes>::from(raw)))
}
#[tokio::test]
async fn second_ordinary_graph_scope_produces_bounded_exact_activation_chain() {
    let fixture = Fixture::with_outcomes(
        two_scope_versions(),
        vec![tool_call_response(), final_tool_call_response()],
    );
    let (runtime, skipped) = fixture
        .build(reference((31, 41), "pipeline", "outer"))
        .await
        .unwrap();
    assert_eq!(skipped, []);
    let runtime = runtime.unwrap();
    let (paused, events) = execute(&runtime).await;
    assert_eq!(nested_application_interrupt_ids(&paused).unwrap().len(), 1);
    let pause = events
        .iter()
        .find_map(|event| static_pipeline_tool_pause(event).unwrap())
        .unwrap();
    let activations =
        crate::agents::pipeline::scoped_applications::activations_for_event(&pause.event).unwrap();
    assert_eq!(activations.len(), 2);
    let mut projected = pause.event.clone();
    crate::agents::events::strip_descendant_private_metadata(&mut projected);
    assert!(
        !projected
            .provider_metadata
            .contains_key(crate::agents::pipeline::scoped_applications::ACTIVATION_CHAIN_KEY)
    );
    assert!(
        !projected
            .provider_metadata
            .contains_key(crate::agents::application_pipeline::BOUNDARY_LEDGER_KEY)
    );
    assert_ne!(activations[0].call_id(), activations[1].call_id());
    let ledger =
        crate::agents::application_pipeline::projected_outer_boundaries(&pause.event).unwrap();
    assert_eq!(ledger.len(), 2);
    assert_ne!(ledger[0].thread, ledger[1].thread);
    let boundary = pipeline_application_boundary(&events, &pause.event)
        .unwrap()
        .unwrap();
    assert_eq!(
        boundary.scope_route.application_call_id,
        activations[1].call_id()
    );
    assert_eq!(
        *fixture.reads.lock().unwrap(),
        vec![(31, 41), (32, 42), (33, 43), (34, 44), (35, 45)]
    );
    assert_eq!(fixture.models.lock().unwrap().len(), 2);
}
#[tokio::test]
async fn fifth_ordinary_graph_scope_admits_and_sixth_is_refused_before_provider_effects() {
    let mut input = two_scope_versions();
    input.insert(
        (35, 45),
        version(
            "pipeline",
            DELEGATE_GRAPH,
            vec![reference((36, 46), "agent", "worker")],
        ),
    );
    input.insert(
        (36, 46),
        version(
            "agent",
            "Scope3",
            vec![reference((37, 47), "pipeline", "inner")],
        ),
    );
    input.insert(
        (37, 47),
        version(
            "pipeline",
            DELEGATE_GRAPH,
            vec![reference((38, 48), "agent", "worker")],
        ),
    );
    input.insert(
        (38, 48),
        version(
            "agent",
            "Scope4",
            vec![reference((39, 49), "pipeline", "inner")],
        ),
    );
    input.insert(
        (39, 49),
        version(
            "pipeline",
            DELEGATE_GRAPH,
            vec![reference((40, 50), "agent", "worker")],
        ),
    );
    input.insert(
        (40, 50),
        version(
            "agent",
            "Scope5",
            vec![reference((41, 51), "pipeline", "inner")],
        ),
    );
    input.insert((41, 51), version("pipeline", STATIC_GRAPH, vec![]));
    let five_fixture = Fixture::new(input.clone());
    let (runtime, skipped) = five_fixture
        .build(reference((31, 41), "pipeline", "outer"))
        .await
        .expect("five ordinary graph scopes (six tiers) must assemble");
    assert!(runtime.is_some());
    assert_eq!(skipped, []);

    input.insert(
        (41, 51),
        version(
            "pipeline",
            DELEGATE_GRAPH,
            vec![reference((42, 52), "agent", "worker")],
        ),
    );
    input.insert((42, 52), version("agent", "Leaf", vec![]));
    let six_fixture = Fixture::new(input);
    assert_refused_as_composition_bound(
        six_fixture
            .build(reference((31, 41), "pipeline", "outer"))
            .await,
        super::bound::AGENT_TIERS,
    );
    assert!(six_fixture.models.lock().unwrap().is_empty());
    assert!(!six_fixture.reads.lock().unwrap().contains(&(42, 52)));
}
#[test]
fn ordinary_graph_scope_budget_refuses_seventh_scope() {
    let mut path = ApplicationMaterializationPath::default();
    for _ in 0..6 {
        path = path
            .for_graph_agent()
            .expect("six ordinary graph scopes fit the scope budget");
    }
    let Err(error) = path.for_graph_agent() else {
        panic!("a seventh ordinary graph scope must be refused");
    };
    assert!(super::is_composition_bound(&error), "{error:?}");
    assert_eq!(
        error
            .cause()
            .and_then(elitea_agent_runtime::assembly_error::NativeAgentAssemblyCause::detail),
        Some(super::bound::ORDINARY_GRAPH_SCOPES)
    );
}
#[tokio::test]
async fn second_scope_mixed_cycle_is_refused_before_provider_effects() {
    let mut input = two_scope_versions();
    input.insert(
        (34, 44),
        version(
            "agent",
            "Cycle",
            vec![reference((31, 41), "pipeline", "cycle")],
        ),
    );
    let fixture = Fixture::new(input);
    assert_refused_as_composition_bound(
        fixture
            .build(reference((31, 41), "pipeline", "outer"))
            .await,
        super::bound::CYCLE,
    );
    assert!(fixture.models.lock().unwrap().is_empty());
    assert_eq!(fixture.reads.lock().unwrap().last(), Some(&(31, 41)));
}
#[tokio::test]
async fn mixed_graph_depth_past_six_is_refused_before_provider_effects() {
    let mut input = two_scope_versions();
    // Chain 6 more pipelines above (31, 41): (25, 35) -> ... -> (30, 40) -> (31, 41) -> ...
    // Total pipeline depth reaches > MAX_PIPELINE_COMPOSITION_DEPTH (6).
    for step in 0..6_u64 {
        let id = (25 + step, 35 + step);
        let next = (26 + step, 36 + step);
        input.insert(
            id,
            version(
                "pipeline",
                DELEGATE_GRAPH,
                vec![reference(next, "pipeline", "worker")],
            ),
        );
    }
    let fixture = Fixture::new(input);
    assert_refused_as_composition_bound(
        fixture
            .build(reference((25, 35), "pipeline", "outer"))
            .await,
        super::bound::PIPELINE_DEPTH,
    );
    assert!(fixture.models.lock().unwrap().is_empty());
}
#[tokio::test]
async fn direct_graph_ask_user_remains_refused_under_scoped_materialization() {
    let mut graph = version(
        "pipeline",
        "state: {answer: str, messages: list}\nentry_point: ask\nnodes:\n  - id: ask\n    type: llm\n    output: [answer, messages]\n    transition: END\n",
        vec![],
    );
    graph["meta"] = json!({"internal_tools":["ask_user"]});
    let fixture = Fixture::new(BTreeMap::from([((33, 43), graph)]));
    let (runtime, skipped) = fixture
        .build(reference((33, 43), "pipeline", "ask"))
        .await
        .unwrap();
    assert!(runtime.is_none());
    assert_eq!(skipped.len(), 1);
    assert!(fixture.models.lock().unwrap().is_empty());
}
#[tokio::test]
async fn a_conversation_an_older_worker_paused_keeps_its_plain_saved_graph_without_scoped_activation()
 {
    let fixture = Fixture::new(BTreeMap::from([(
        (33, 43),
        version("pipeline", PLAIN_GRAPH, vec![]),
    )]));
    let (runtime, skipped) = fixture
        .build_continuing(
            reference((33, 43), "pipeline", "plain"),
            ApplicationContinuation::LegacyUnscoped,
        )
        .await
        .unwrap();
    assert_eq!(skipped, []);
    assert!(runtime.is_some());
    assert!(fixture.models.lock().unwrap().is_empty());
}

fn text_response(text: &str) -> Response<Body> {
    let delta = json!({"choices":[{"delta":{"content":text},"finish_reason":null}]}).to_string();
    let raw = format!(
        "data: {delta}\n\ndata: {{\"choices\":[{{\"delta\":{{}},\"finish_reason\":\"stop\"}}]}}\n\ndata: [DONE]\n\n"
    );
    test_model_gateway_response(Body::new(Full::<Bytes>::from(raw)))
}

#[tokio::test]
async fn rebuilt_saved_graph_entry_consumes_real_static_family_without_replaying_tick() {
    let original_fixture = Fixture::new(versions());
    let (runtime, skipped) = original_fixture
        .build(reference((31, 41), "pipeline", "outer"))
        .await
        .unwrap();
    assert_eq!(skipped, []);
    let (paused, events) = execute(&runtime.unwrap()).await;
    let ids = nested_application_interrupt_ids(&paused).unwrap();
    let pause = events
        .iter()
        .find_map(|event| static_pipeline_tool_pause(event).unwrap())
        .unwrap();
    let unchanged = serde_json::to_vec(&events).unwrap();
    let meta = Map::from_iter([(
        "pipeline_static_tool_resume_v1".to_owned(),
        json!({"revision":1,"decisions":[{
            "pause_id":pause.pause_id,"child_thread_id":pause.thread_id,"tool_call_id":pause.parent_call_id,"action":"continue","value":"finish once"
        }]}),
    )]);
    let decisions = crate::agents::graph::static_tool_pause::parse_static_tool_decisions(&meta)
        .unwrap()
        .unwrap();
    let replacement = Fixture::with_outcome(versions(), text_response("ordinary resumed"));
    let (runtime, skipped) = replacement
        .build(reference((31, 41), "pipeline", "outer"))
        .await
        .unwrap();
    assert_eq!(skipped, []);
    let runtime = runtime.unwrap();
    install_static_application_resume(&events, decisions, &runtime.presentations, &runtime.resume)
        .await
        .unwrap();
    let boundary = pipeline_application_boundary(&events, &pause.event)
        .unwrap()
        .unwrap();
    assert_real_scope_proof(&replacement, &events, &boundary).await;
    let mut replay = events[0].clone();
    replay.id = "replayed-batch".to_owned();
    replay.invocation_id = "resumed-turn".to_owned();
    replay.llm_response.provider_metadata = Some(json!({"elitea.application.replay_batch.v1":{
        "event_id":events[0].id,"interrupt_ids":ids,"call_ordinals":{"root-call":1}
    }}));
    runtime.resume.observe_call_lineage(&replay).await.unwrap();
    let result = runtime.tools[0]
        .tool
        .execute(
            Arc::new(Context {
                invocation: "resumed-turn",
                content: Content::new("user"),
                actions: StdMutex::default(),
            }),
            json!({"task":"root work"}),
        )
        .await
        .unwrap();
    assert!(nested_application_interrupt_ids(&result).is_none());
    assert!(result.to_string().contains("ordinary resumed"));
    let requests = replacement.models.lock().unwrap();
    assert_eq!(requests.len(), 1);
    let body: Value = serde_json::from_slice(&requests[0].body).unwrap();
    let messages = body["messages"].to_string();
    assert!(messages.contains("COUNT 1"));
    assert!(!messages.contains("COUNT 2"));
    assert_eq!(serde_json::to_vec(&events).unwrap(), unchanged);
}

#[tokio::test]
#[allow(clippy::too_many_lines)] // Keep the original family, fresh builder, and no-effect assertions in one ordered fixture.
async fn second_scope_fresh_builder_resumes_exact_static_leaf_and_reuses_completed_tick() {
    let original_fixture = Fixture::with_outcomes(
        two_scope_versions(),
        vec![tool_call_response(), final_tool_call_response()],
    );
    let (runtime, skipped) = original_fixture
        .build(reference((31, 41), "pipeline", "outer"))
        .await
        .unwrap();
    assert_eq!(skipped, []);
    let (paused, events) = execute(&runtime.unwrap()).await;
    let ids = nested_application_interrupt_ids(&paused).unwrap();
    let pause = events
        .iter()
        .find_map(|event| static_pipeline_tool_pause(event).unwrap())
        .unwrap();
    let unchanged = serde_json::to_vec(&events).unwrap();
    let meta = Map::from_iter([(
        "pipeline_static_tool_resume_v1".to_owned(),
        json!({"revision":1,"decisions":[{
            "pause_id":pause.pause_id,"child_thread_id":pause.thread_id,"tool_call_id":pause.parent_call_id,"action":"continue","value":"finish once"
        }]}),
    )]);
    let decisions = crate::agents::graph::static_tool_pause::parse_static_tool_decisions(&meta)
        .unwrap()
        .unwrap();
    let replacement = Fixture::with_outcomes(
        two_scope_versions(),
        vec![
            text_response("inner ordinary resumed"),
            text_response("outer ordinary resumed"),
        ],
    );
    let (runtime, skipped) = replacement
        .build(reference((31, 41), "pipeline", "outer"))
        .await
        .unwrap();
    assert_eq!(skipped, []);
    let runtime = runtime.unwrap();
    install_static_application_resume(&events, decisions, &runtime.presentations, &runtime.resume)
        .await
        .unwrap();
    let boundary = pipeline_application_boundary(&events, &pause.event)
        .unwrap()
        .unwrap();
    assert_real_scope_proof(&replacement, &events, &boundary).await;
    let mut replay = events[0].clone();
    replay.id = "second-scope-replayed-batch".to_owned();
    replay.invocation_id = "resumed-turn".to_owned();
    replay.llm_response.provider_metadata = Some(json!({"elitea.application.replay_batch.v1":{
        "event_id":events[0].id,"interrupt_ids":ids,"call_ordinals":{"root-call":1}
    }}));
    runtime.resume.observe_call_lineage(&replay).await.unwrap();
    let result = runtime.tools[0]
        .tool
        .execute(
            Arc::new(Context {
                invocation: "resumed-turn",
                content: Content::new("user"),
                actions: StdMutex::default(),
            }),
            json!({"task":"root work"}),
        )
        .await
        .unwrap();
    assert!(nested_application_interrupt_ids(&result).is_none());
    assert!(
        result.to_string().contains("outer ordinary resumed"),
        "{result}"
    );
    let requests = replacement.models.lock().unwrap();
    assert_eq!(requests.len(), 2);
    let bodies = requests
        .iter()
        .map(|request| serde_json::from_slice::<Value>(&request.body).unwrap())
        .collect::<Vec<_>>();
    assert!(bodies[0]["messages"].to_string().contains("COUNT 1"));
    assert!(
        !bodies
            .iter()
            .any(|body| body["messages"].to_string().contains("COUNT 2"))
    );
    assert_eq!(serde_json::to_vec(&events).unwrap(), unchanged);
}

#[tokio::test]
#[allow(clippy::too_many_lines)] // Keep the original family, fresh builder, and no-effect assertions in one ordered fixture.
async fn second_scope_proof_refuses_changed_start_child_edge_and_frame_order() {
    use crate::agents::graph::static_tool_pause::PipelineCheckpointFamilyView as _;
    let fixture = Fixture::with_outcomes(
        two_scope_versions(),
        vec![tool_call_response(), final_tool_call_response()],
    );
    let (runtime, skipped) = fixture
        .build(reference((31, 41), "pipeline", "outer"))
        .await
        .unwrap();
    assert_eq!(skipped, []);
    let (_, events) = execute(&runtime.unwrap()).await;
    let before = serde_json::to_vec(&events).unwrap();
    let pause = events
        .iter()
        .find_map(|event| static_pipeline_tool_pause(event).unwrap())
        .unwrap();
    let boundary = pipeline_application_boundary(&events, &pause.event)
        .unwrap()
        .unwrap();
    let family =
        crate::agents::application_pipeline::decoded_pipeline_tool_family(&boundary.pending_event)
            .unwrap();
    let checkpoints = adk_rust::graph::MemoryCheckpointer::new();
    checkpoints.save(family.root()).await.unwrap();
    for path in family.catalog().unwrap().descendants.keys() {
        checkpoints
            .save(
                family
                    .checkpoint(&format!("{}/{path}", boundary.checkpoint_thread_id))
                    .unwrap(),
            )
            .await
            .unwrap();
    }
    let replacement = Fixture::new(two_scope_versions());
    let (_, rebuilt) = replacement.saved_tool_runtimes().await;
    let lineage =
        crate::agents::application_pipeline::PipelineToolCallLineage::from_call(&events[0], 0)
            .unwrap();
    let key = "elitea.pipeline.application-chain.v1";
    for (field, changed) in [
        ("original_start_event_id", json!("foreign-graph-start")),
        ("original_start_digest", json!(vec![7; 32])),
        ("child_application_call_id", json!("foreign-child-call")),
    ] {
        let mut corrupt = events.clone();
        let leaf = corrupt
            .iter_mut()
            .find(|event| event.id == pause.event.id)
            .unwrap();
        let mut raw: Value = serde_json::from_str(&leaf.provider_metadata[key]).unwrap();
        raw["outer"][0][field] = changed;
        leaf.provider_metadata
            .insert(key.to_owned(), raw.to_string());
        let selected = leaf.clone();
        if let Ok(Some(candidate)) = pipeline_application_boundary(&corrupt, &selected) {
            assert!(
                rebuilt
                    .application_scopes()
                    .unwrap()
                    .validate_saved_tool_continuation(
                        &candidate.checkpoint_thread_id,
                        &checkpoints,
                        &candidate.scope_route,
                        &candidate.scope_events,
                        &lineage
                    )
                    .await
                    .is_err(),
                "changed {field} must fail exact parent proof"
            );
        }
    }
    let mut duplicate = pause.event.clone();
    let mut raw: Value = serde_json::from_str(&duplicate.provider_metadata[key]).unwrap();
    let frame = raw["outer"][0].clone();
    raw["outer"].as_array_mut().unwrap().push(frame);
    duplicate
        .provider_metadata
        .insert(key.to_owned(), raw.to_string());
    assert!(
        crate::agents::pipeline::scoped_applications::activations_for_event(&duplicate).is_err()
    );
    let mut swapped = pause.event.clone();
    let ledger_key = crate::agents::application_pipeline::BOUNDARY_LEDGER_KEY;
    let mut raw: Value = serde_json::from_str(&swapped.provider_metadata[ledger_key]).unwrap();
    raw["outer"].as_array_mut().unwrap().reverse();
    swapped
        .provider_metadata
        .insert(ledger_key.to_owned(), raw.to_string());
    assert!(crate::agents::application_pipeline::projected_outer_boundaries(&swapped).is_err());
    assert_eq!(serde_json::to_vec(&events).unwrap(), before);
    assert!(replacement.models.lock().unwrap().is_empty());
}

#[tokio::test]
#[allow(clippy::too_many_lines)] // Keep the original family, fresh builder, and no-effect assertions in one ordered fixture.
async fn second_scope_resume_refuses_inner_frozen_graph_drift_before_leaf_execution() {
    use crate::agents::graph::static_tool_pause::PipelineCheckpointFamilyView as _;
    let fixture = Fixture::with_outcomes(
        two_scope_versions(),
        vec![tool_call_response(), final_tool_call_response()],
    );
    let (runtime, skipped) = fixture
        .build(reference((31, 41), "pipeline", "outer"))
        .await
        .unwrap();
    assert_eq!(skipped, []);
    let (paused, events) = execute(&runtime.unwrap()).await;
    let ids = nested_application_interrupt_ids(&paused).unwrap();
    let pause = events
        .iter()
        .find_map(|event| static_pipeline_tool_pause(event).unwrap())
        .unwrap();
    let meta = Map::from_iter([(
        "pipeline_static_tool_resume_v1".to_owned(),
        json!({"revision":1,"decisions":[{
            "pause_id":pause.pause_id,"child_thread_id":pause.thread_id,"tool_call_id":pause.parent_call_id,"action":"continue","value":"finish once"
        }]}),
    )]);
    let decisions = crate::agents::graph::static_tool_pause::parse_static_tool_decisions(&meta)
        .unwrap()
        .unwrap();
    let mut changed = two_scope_versions();
    let instructions = DELEGATE_GRAPH.replace("transition: END", "transition: finish")
        + "  - id: finish\n    type: state_modifier\n    template: 'changed {{ answer }}'\n    input: [answer]\n    output: [answer]\n    transition: END\n";
    changed.get_mut(&(33, 43)).unwrap()["instructions"] = json!(instructions);
    let replacement = Fixture::with_outcomes(changed, vec![text_response("refusal observed")]);
    let recorded = events
        .iter()
        .find_map(|event| {
            let family =
                crate::agents::application_pipeline::decoded_pipeline_tool_family(event).ok()?;
            (family
                .catalog()
                .and_then(|catalog| catalog.root.as_ref())
                .is_some_and(|revision| {
                    revision.application_id == ApplicationId::from_test_number(33)
                }))
            .then_some(family)
        })
        .unwrap();
    let (_, rebuilt) = replacement.saved_tool_runtimes_for((33, 43)).await;
    assert!(rebuilt.checkpoint_catalog() != recorded.catalog());
    let (runtime, skipped) = replacement
        .build(reference((31, 41), "pipeline", "outer"))
        .await
        .unwrap();
    assert_eq!(skipped, []);
    let runtime = runtime.unwrap();
    install_static_application_resume(&events, decisions, &runtime.presentations, &runtime.resume)
        .await
        .unwrap();
    let mut replay = events[0].clone();
    replay.id = "drift-replayed-batch".to_owned();
    replay.invocation_id = "resumed-turn".to_owned();
    replay.llm_response.provider_metadata = Some(json!({"elitea.application.replay_batch.v1":{
        "event_id":events[0].id,"interrupt_ids":ids,"call_ordinals":{"root-call":1}
    }}));
    runtime.resume.observe_call_lineage(&replay).await.unwrap();
    let result = runtime.tools[0]
        .tool
        .execute(
            Arc::new(Context {
                invocation: "resumed-turn",
                content: Content::new("user"),
                actions: StdMutex::default(),
            }),
            json!({"task":"root work"}),
        )
        .await
        .unwrap();
    assert!(result.to_string().contains("refusal observed"));
    let requests = replacement.models.lock().unwrap();
    assert_eq!(
        requests.len(),
        1,
        "only the unchanged outer Agent may complete"
    );
    let body: Value = serde_json::from_slice(&requests[0].body).unwrap();
    let messages = body["messages"].to_string();
    assert!(messages.contains("tool.invalid_input"));
    assert!(!messages.contains("COUNT 1"));
}

async fn assert_real_scope_proof(
    replacement: &Fixture,
    events: &[Event],
    boundary: &PipelineApplicationBoundary,
) {
    use crate::agents::graph::static_tool_pause::PipelineCheckpointFamilyView as _;
    let family =
        crate::agents::application_pipeline::decoded_pipeline_tool_family(&boundary.pending_event)
            .unwrap();
    let root_checkpoint = family.root().clone();
    let recorded_catalog = family.catalog().unwrap().clone();
    let descendant_checkpoints = recorded_catalog
        .descendants
        .keys()
        .filter_map(|path| {
            family
                .checkpoint(&format!("{}/{path}", root_checkpoint.thread_id))
                .cloned()
        })
        .collect::<Vec<_>>();
    let receipt = crate::agents::pipeline::scope_receipts::receipt_for_node(
        &root_checkpoint,
        &boundary.scope_route.leaf_node_name,
    )
    .unwrap()
    .unwrap();
    assert_eq!(
        root_checkpoint.step,
        receipt.activation().step(),
        "real family step differs from its original activation"
    );
    let (definition, actual) = replacement.saved_tool_runtimes().await;
    let registry = actual.application_scopes().unwrap();
    registry
        .validate_catalog(&definition, actual.checkpoint_catalog().unwrap())
        .unwrap();
    assert!(
        actual.checkpoint_catalog() == Some(&recorded_catalog),
        "rebuilt catalog differs from the real persisted family"
    );
    let checkpoints = adk_rust::graph::MemoryCheckpointer::new();
    checkpoints.save(&root_checkpoint).await.unwrap();
    for checkpoint in &descendant_checkpoints {
        checkpoints.save(checkpoint).await.unwrap();
    }
    let lineage =
        crate::agents::application_pipeline::PipelineToolCallLineage::from_call(&events[0], 0)
            .unwrap();
    let start = boundary
        .scope_events
        .iter()
        .find(|event| {
            event
                .tool_calls()
                .iter()
                .any(|call| call.call_id == Some(boundary.scope_route.application_call_id.as_str()))
        })
        .unwrap();
    assert_static_receipt_edges(
        start,
        receipt.original_start(),
        &boundary.checkpoint_thread_id,
        &lineage,
    );
    assert!(
        registry
            .validate_continuation(
                &boundary.checkpoint_thread_id,
                &checkpoints,
                &boundary.scope_route,
                &boundary.scope_events
            )
            .await
            .is_err(),
        "a native-root installer must refuse the outer transport receipt"
    );
    registry
        .validate_saved_tool_continuation(
            &boundary.checkpoint_thread_id,
            &checkpoints,
            &boundary.scope_route,
            &boundary.scope_events,
            &lineage,
        )
        .await
        .expect("actual rebuilt registry must prove the real original scope family");
}

fn assert_static_receipt_edges(
    event: &Event,
    original: &Event,
    thread: &str,
    lineage: &crate::agents::application_pipeline::PipelineToolCallLineage,
) {
    use crate::agents::application_pipeline::{
        STATIC_TOOL_THREAD_METADATA_KEY, validate_static_thread_for_saved_start,
    };
    assert!(
        event
            .provider_metadata
            .contains_key(STATIC_TOOL_THREAD_METADATA_KEY)
    );
    assert!(
        !original
            .provider_metadata
            .contains_key(STATIC_TOOL_THREAD_METADATA_KEY)
    );
    validate_static_thread_for_saved_start(event, thread, lineage).unwrap();
    let raw = event
        .provider_metadata
        .get(STATIC_TOOL_THREAD_METADATA_KEY)
        .unwrap();
    for (field, value) in [
        ("original_batch_event_id", json!("foreign-batch")),
        ("original_ordinal", json!(2)),
        (
            "arguments_digest",
            json!(format!("sha256:{}", "0".repeat(64))),
        ),
    ] {
        let mut encoded: Value = serde_json::from_str(raw).unwrap();
        encoded["lineage"][field] = value;
        let mut forged = event.clone();
        forged.provider_metadata.insert(
            STATIC_TOOL_THREAD_METADATA_KEY.to_owned(),
            encoded.to_string(),
        );
        assert!(validate_static_thread_for_saved_start(&forged, thread, lineage).is_err());
    }
    let mut forged = event.clone();
    forged.provider_metadata.insert(
        DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(),
        format!("{thread}-foreign"),
    );
    assert!(validate_static_thread_for_saved_start(&forged, thread, lineage).is_err());
    assert!(
        validate_static_thread_for_saved_start(event, &format!("{thread}-foreign"), lineage)
            .is_err()
    );
}

/// FU-244: the composition bounds and the registered refusal are the shared contract
/// `libs/proto/contracts/application-composition-limits-v1.json`, which Main's save check
/// asserts too, so the save never refuses what this Worker runs (or the other way round).
#[test]
fn composition_bounds_match_the_shared_contract() {
    let path = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../libs/proto/contracts/application-composition-limits-v1.json");
    let text = std::fs::read_to_string(path).expect("the composition contract is readable");
    let contract: Value = serde_json::from_str(&text).expect("the composition contract is JSON");
    let limit = |key: &str| {
        usize::try_from(contract[key].as_u64().expect("a numeric limit")).expect("a usize limit")
    };
    assert_eq!(limit("max_agent_tiers"), super::MAX_AGENT_TIERS);
    assert_eq!(
        limit("max_pipeline_depth"),
        crate::agents::pipeline::composition::MAX_PIPELINE_COMPOSITION_DEPTH
    );
    assert_eq!(
        limit("max_ordinary_graph_scopes"),
        crate::agents::pipeline::scoped_applications::MAX_ORDINARY_GRAPH_SCOPES
    );
    assert_eq!(limit("max_application_hops"), super::MAX_APPLICATION_HOPS);
    assert_eq!(limit("max_edge_traversals"), super::MAX_EDGE_TRAVERSALS);
    assert_eq!(
        limit("max_checkpoint_paths"),
        crate::agents::pipeline::composition::MAX_PIPELINE_CHECKPOINT_PATHS
    );
    assert_eq!(
        limit("max_version_bytes"),
        super::MAX_MATERIALIZATION_VERSION_BYTES
    );
    assert_eq!(
        contract["runtime_message"],
        crate::protocol::output::APPLICATION_COMPOSITION_INVALID_MESSAGE
    );
    assert_eq!(
        contract["size_runtime_message"],
        crate::protocol::output::APPLICATION_COMPOSITION_TOO_LARGE_MESSAGE
    );
}

// ADR-0044 decision 3 (#1501): delegation narrows and is bounded.

fn toolkit(id: u128, kind: &str, name: &str, settings: &Value) -> Value {
    json!({"id":ToolkitId::from_test_number(id),"type":kind,"name":name,"toolkit_name":name,"settings":settings,"meta":{}})
}

fn caller_scope(tools: &[Value], classes: &[&str]) -> DelegationScope {
    let policy = elitea_agent_runtime::delegation::DelegationPolicy::new(
        4,
        elitea_agent_runtime::delegation::NarrowingMode::Enforce,
        classes.iter().map(|class| (*class).to_owned()),
    )
    .unwrap();
    DelegationScope::root(Arc::new(policy), GrantSet::from_tools(tools))
}

/// Call the one refused tool, as the model would: its refusal and the
/// evidence its step records.
async fn call_refused(fixture: &Fixture, scope: DelegationScope) -> (Value, Value) {
    let (runtime, skipped) = fixture
        .build_delegated(
            reference((32, 42), "agent", "worker"),
            ApplicationContinuation::Scoped,
            scope,
        )
        .await
        .expect("a refused delegation is offered, never an assembly failure");
    assert_eq!(skipped, []);
    let runtime = runtime.unwrap();
    let entry = &runtime.tools[0];
    assert_eq!(entry.model_name, REFUSED_DELEGATION_MODEL);
    let evidence = runtime
        .presentations
        .delegation_of(entry.tool.name())
        .expect("the refusal is the delegation step's evidence")
        .clone();
    assert_eq!(evidence.depth, 1);
    assert!(evidence.enforced);
    let result = entry
        .tool
        .execute(
            Arc::new(Context {
                invocation: "delegation-turn",
                content: Content::new("user"),
                actions: StdMutex::default(),
            }),
            json!({"task":"work"}),
        )
        .await
        .expect("the refusal is a tool result the model reads");
    assert!(
        fixture.models.lock().unwrap().is_empty(),
        "the child never ran"
    );
    let refusal = result["delegation_refusal"].clone();
    assert_eq!(result["failure"]["code"], refusal["code"]);
    assert!(
        result["error"]
            .as_str()
            .unwrap()
            .starts_with(refusal["code"].as_str().unwrap())
    );
    (
        refusal,
        json!(evidence.refusal.map(|refusal| refusal.to_value())),
    )
}

/// The ADR's verification: a sub-agent whose definition grants a toolkit its
/// caller lacks gets a refusal naming the toolkit.
#[tokio::test]
async fn a_delegated_agent_needing_a_toolkit_its_caller_lacks_is_refused_naming_it() {
    let child = version(
        "agent",
        "Child",
        vec![toolkit(7, "github", "Team GitHub", &json!({}))],
    );
    let fixture = Fixture::with_outcomes(BTreeMap::from([((32, 42), child)]), vec![]);
    let (refusal, evidence) = call_refused(&fixture, caller_scope(&[], &[])).await;
    assert_eq!(
        refusal,
        json!({"code":"DELEGATION_GRANT_MISSING","kind":"toolkit","name":"Team GitHub"})
    );
    assert_eq!(evidence, refusal);
}

#[tokio::test]
async fn a_delegated_agent_needing_a_tool_its_caller_lacks_is_refused_naming_it() {
    let child = version(
        "agent",
        "Child",
        vec![toolkit(
            7,
            "github",
            "Team GitHub",
            &json!({"selected_tools":["get_issue","create_issue"]}),
        )],
    );
    let fixture = Fixture::with_outcomes(BTreeMap::from([((32, 42), child)]), vec![]);
    let caller = [toolkit(
        7,
        "github",
        "Team GitHub",
        &json!({"selected_tools":["get_issue"]}),
    )];
    let (refusal, _) = call_refused(&fixture, caller_scope(&caller, &[])).await;
    assert_eq!(
        refusal,
        json!({"code":"DELEGATION_GRANT_MISSING","kind":"tool","name":"create_issue","toolkit":"Team GitHub"})
    );
}

#[tokio::test]
async fn a_delegated_agent_using_a_credential_outside_the_callers_set_is_refused() {
    let child = version(
        "agent",
        "Child",
        vec![toolkit(
            7,
            "github",
            "Team GitHub",
            &json!({"credential_reference_id":"cred-admin"}),
        )],
    );
    let fixture = Fixture::with_outcomes(BTreeMap::from([((32, 42), child)]), vec![]);
    let caller = [toolkit(
        7,
        "github",
        "Team GitHub",
        &json!({"credential_reference_id":"cred-reader"}),
    )];
    let (refusal, _) = call_refused(&fixture, caller_scope(&caller, &[])).await;
    assert_eq!(refusal["kind"], "credential");
    assert_eq!(refusal["name"], "cred-admin");
    assert_eq!(refusal["toolkit"], "Team GitHub");
}

#[tokio::test]
async fn a_delegated_agent_declaring_a_data_class_outside_the_roots_is_refused() {
    let fixture = Fixture::with_data_classes(
        BTreeMap::from([((32, 42), version("agent", "Child", vec![]))]),
        BTreeMap::from([((32, 42), vec!["pii"])]),
    );
    let (refusal, _) = call_refused(&fixture, caller_scope(&[], &["public"])).await;
    assert_eq!(
        refusal,
        json!({"code":"DELEGATION_GRANT_MISSING","kind":"data_class","name":"pii"})
    );
}

#[tokio::test]
async fn a_permitted_delegation_records_its_depth_and_effective_grant_digest() {
    let fixture = Fixture::with_data_classes(
        BTreeMap::from([((32, 42), version("agent", "Child", vec![]))]),
        BTreeMap::from([((32, 42), vec!["public"])]),
    );
    let (runtime, _) = fixture
        .build_delegated(
            reference((32, 42), "agent", "worker"),
            ApplicationContinuation::Scoped,
            caller_scope(&[], &["public"]),
        )
        .await
        .unwrap();
    let runtime = runtime.unwrap();
    let entry = &runtime.tools[0];
    assert_ne!(entry.model_name, REFUSED_DELEGATION_MODEL);
    let evidence = runtime
        .presentations
        .delegation_of(entry.tool.name())
        .unwrap();
    assert_eq!(evidence.depth, 1);
    assert_eq!(evidence.refusal, None);
    assert_eq!(evidence.effective_grant_digest.len(), 64);
    let summary = evidence.summary();
    assert_eq!(summary[0], ("delegation_depth", json!(1)));
    assert_eq!(summary[1].0, "effective_grant_digest");
}

#[tokio::test]
async fn delegation_past_the_administrators_depth_is_refused() {
    // root -> worker (depth 1) -> inner (depth 2), under a maximum of 1.
    let fixture = Fixture::with_outcomes(
        BTreeMap::from([
            (
                (32, 42),
                version(
                    "agent",
                    "Call the inner agent.",
                    vec![reference((33, 43), "agent", "inner")],
                ),
            ),
            ((33, 43), version("agent", "Inner", vec![])),
        ]),
        vec![],
    );
    let policy = elitea_agent_runtime::delegation::DelegationPolicy::new(
        1,
        elitea_agent_runtime::delegation::NarrowingMode::Enforce,
        [],
    )
    .unwrap();
    let authority = test_runtime_context_authority().with_delegation_policy_for_test(policy);
    let root = version(
        "agent",
        "Root",
        vec![reference((32, 42), "agent", "worker")],
    );
    let frozen = FrozenToolSnapshot::from_version_details(root.as_object().unwrap()).unwrap();
    let admission = ToolAdmissionPolicy::new(&[], &BTreeMap::new()).unwrap();
    let scope = root_delegation_scope(
        &authority,
        AgentExecutionKind::Application,
        &frozen.apply_policy(&admission),
    );
    let (runtime, _) = fixture
        .build_delegated(
            reference((32, 42), "agent", "worker"),
            ApplicationContinuation::Scoped,
            scope,
        )
        .await
        .unwrap();
    let runtime = runtime.unwrap();
    let worker = runtime.tools[0].tool.name();
    assert_eq!(
        runtime.presentations.delegation_of(worker).unwrap().depth,
        1
    );
    let inner = runtime
        .presentations
        .child_tools(worker)
        .unwrap()
        .delegation_of("elitea_agent_9ab319ba14f3ad33742e9bd7")
        .expect("the refused inner agent carries its evidence");
    assert_eq!(
        inner.refusal.as_ref().map(DelegationRefusal::to_value),
        Some(json!({"code":"DELEGATION_DEPTH_EXCEEDED","depth":2,"max_depth":1}))
    );
}

/// Call the root's one tool and return its delegation refusal.
async fn refusal_of(runtime: &MaterializedApplicationRuntime) -> Value {
    let result = runtime.tools[0]
        .tool
        .execute(
            Arc::new(Context {
                invocation: "delegation-turn",
                content: Content::new("user"),
                actions: StdMutex::default(),
            }),
            json!({"task":"work"}),
        )
        .await
        .unwrap();
    result["delegation_refusal"].clone()
}

#[tokio::test]
async fn a_saved_pipeline_tool_outside_the_callers_data_classes_is_refused() {
    let fixture = Fixture::with_data_classes(
        BTreeMap::from([((33, 43), version("pipeline", PLAIN_GRAPH, vec![]))]),
        BTreeMap::from([((33, 43), vec!["pii"])]),
    );
    let (runtime, skipped) = fixture
        .build_delegated(
            reference((33, 43), "pipeline", "inner"),
            ApplicationContinuation::Scoped,
            caller_scope(&[], &["public"]),
        )
        .await
        .unwrap();
    assert_eq!(skipped, []);
    let runtime = runtime.unwrap();
    assert_eq!(runtime.tools[0].agent_type, "pipeline");
    assert_eq!(runtime.tools[0].model_name, REFUSED_DELEGATION_MODEL);
    assert_eq!(
        refusal_of(&runtime).await,
        json!({"code":"DELEGATION_GRANT_MISSING","kind":"data_class","name":"pii"})
    );
    assert!(fixture.models.lock().unwrap().is_empty());
}

#[tokio::test]
async fn a_saved_pipeline_nested_in_a_pipeline_tool_is_refused_by_name() {
    // root -> outer pipeline -> its node runs the saved pipeline `worker`.
    let fixture = Fixture::with_data_classes(
        BTreeMap::from([
            (
                (31, 41),
                version(
                    "pipeline",
                    DELEGATE_GRAPH,
                    vec![reference((33, 43), "pipeline", "worker")],
                ),
            ),
            ((33, 43), version("pipeline", PLAIN_GRAPH, vec![])),
        ]),
        BTreeMap::from([((33, 43), vec!["pii"])]),
    );
    let (runtime, skipped) = fixture
        .build_delegated(
            reference((31, 41), "pipeline", "outer"),
            ApplicationContinuation::Scoped,
            caller_scope(&[], &["public"]),
        )
        .await
        .unwrap();
    assert_eq!(skipped, []);
    let runtime = runtime.unwrap();
    assert_eq!(runtime.tools[0].model_name, REFUSED_DELEGATION_MODEL);
    let evidence = runtime
        .presentations
        .delegation_of(runtime.tools[0].tool.name())
        .unwrap();
    assert_eq!(evidence.depth, 2, "the nested pipeline is one level deeper");
    assert_eq!(
        refusal_of(&runtime).await,
        json!({"code":"DELEGATION_GRANT_MISSING","kind":"data_class","name":"pii"})
    );
}

/// FU-335: a pipeline offered as a tool whose Agent node runs a refused
/// saved agent is itself offered as that refusal. A graph node cannot answer
/// a refusal as a tool result, so the refusal stays scoped to the pipeline
/// tool: its call answers it by name, and an uncalled tool fails nothing.
#[tokio::test]
async fn a_pipeline_tool_whose_agent_node_is_refused_is_offered_as_the_refusal() {
    // root -> outer pipeline -> its node runs the saved agent `worker`.
    let fixture = Fixture::with_data_classes(
        BTreeMap::from([
            (
                (31, 41),
                version(
                    "pipeline",
                    DELEGATE_GRAPH,
                    vec![reference((32, 42), "agent", "worker")],
                ),
            ),
            ((32, 42), version("agent", "Child", vec![])),
        ]),
        BTreeMap::from([((32, 42), vec!["pii"])]),
    );
    let (runtime, skipped) = fixture
        .build_delegated(
            reference((31, 41), "pipeline", "outer"),
            ApplicationContinuation::Scoped,
            caller_scope(&[], &["public"]),
        )
        .await
        .unwrap();
    assert_eq!(skipped, []);
    let runtime = runtime.unwrap();
    assert_eq!(runtime.tools[0].agent_type, "pipeline");
    assert_eq!(runtime.tools[0].model_name, REFUSED_DELEGATION_MODEL);
    let evidence = runtime
        .presentations
        .delegation_of(runtime.tools[0].tool.name())
        .unwrap();
    assert_eq!(
        evidence.depth, 2,
        "the refused agent node is one level below"
    );
    assert_eq!(
        refusal_of(&runtime).await,
        json!({"code":"DELEGATION_GRANT_MISSING","kind":"data_class","name":"pii"})
    );
    assert!(fixture.models.lock().unwrap().is_empty());
}

/// This process's resident set in bytes (`ps`, no unsafe code).
fn resident_bytes() -> usize {
    let output = std::process::Command::new("ps")
        .args(["-o", "rss=", "-p", &std::process::id().to_string()])
        .output()
        .expect("ps");
    String::from_utf8_lossy(&output.stdout)
        .trim()
        .parse::<usize>()
        .expect("rss in KiB")
        * 1_024
}

/// T-2A3 per-item cost: one Map item's own invocation of a saved Agent is a
/// fresh event channel, receiver and tool over the one shared built Agent.
/// Holding 6,400 bound members alive measures the bytes each one adds; the
/// built Agent (model, toolsets, catalogs) is never copied.
#[tokio::test]
async fn a_member_invocation_of_a_saved_agent_costs_a_small_constant() {
    const MEMBERS: usize = 6_400;
    let fixture = Fixture::with_outcomes_and_fingerprints(
        BTreeMap::from([((32, 42), version("agent", "Frozen task", vec![]))]),
        vec![],
        BTreeMap::from([((32, 42), "12".repeat(32))]),
    );
    let (materialized, _) = fixture
        .build(reference((32, 42), "agent", "worker alias"))
        .await
        .unwrap();
    let runtime = materialized.unwrap();
    let member = runtime.tools[0]
        .member
        .clone()
        .expect("a saved Agent binds members");
    let presentations = runtime.presentations.clone();
    let before = resident_bytes();
    let started = std::time::Instant::now();
    let mut slowest = std::time::Duration::ZERO;
    let bound = (0..MEMBERS)
        .map(|_| {
            let one = std::time::Instant::now();
            let bound = member.bind(presentations.clone(), runtime.resume.clone());
            slowest = slowest.max(one.elapsed());
            bound
        })
        .collect::<Vec<_>>();
    let elapsed = started.elapsed();
    let after = resident_bytes();
    let per_member = after.saturating_sub(before) / MEMBERS;
    eprintln!(
        "T2A3_MEMBER_BYTES per_member={per_member} members={MEMBERS} before={before} after={after} mean_bind_us={:.2} slowest_bind_us={}",
        elapsed.as_secs_f64() * 1e6 / 6_400.0,
        slowest.as_micros()
    );
    assert!(
        slowest < std::time::Duration::from_millis(30),
        "a member bind took {slowest:?}"
    );
    assert_eq!(bound.len(), MEMBERS);
    // The same members over an empty presentation catalog: the difference is
    // what the catalog clone adds per member.
    let before_empty = resident_bytes();
    let empty = (0..MEMBERS)
        .map(|_| {
            member.bind(
                ApplicationToolPresentationCatalog::default(),
                runtime.resume.clone(),
            )
        })
        .collect::<Vec<_>>();
    let per_member_empty = resident_bytes().saturating_sub(before_empty) / MEMBERS;
    eprintln!("T2A3_MEMBER_BYTES without_catalog={per_member_empty}");
    assert_eq!(empty.len(), MEMBERS);
    assert!(
        per_member < 100 * 1_024,
        "per-member invocation costs {per_member} bytes"
    );
}

async fn materialize_diamond_root(
    fixture: &Fixture,
    root_tools: Vec<Value>,
    scope: DelegationScope,
) -> MaterializedApplicationRuntime {
    let root_version = version("agent", "Root", root_tools);
    let frozen =
        FrozenToolSnapshot::from_version_details(root_version.as_object().unwrap()).unwrap();
    let tool_policy = Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).unwrap());
    let profile =
        OrdinaryNoToolProfile::validate(&ordinary_request(AgentExecutionKind::Application))
            .unwrap();
    let authority = test_runtime_context_authority();
    let context = Arc::new(
        fixture
            .platform
            .redeem_elitea_context(&authority)
            .await
            .unwrap(),
    );
    let model_sessions = ModelScopeSessions::new(
        ModelScopeBackend::Local(Arc::new(adk_rust::session::InMemorySessionService::new())),
        "asymmetric-diamond".to_owned(),
        1,
        [1; 32],
    );
    let (materialized, _) = materialize_application_runtime(
        &frozen.apply_policy(&tool_policy),
        &fixture.platform,
        &authority,
        context,
        &profile,
        ApplicationToolDependencies::new(
            fixture.facade.clone(),
            tool_policy,
            Arc::new(crate::toolkits::AdkHttpMcpConnector::new()),
            &Map::new(),
        )
        .with_model_scopes(model_sessions)
        .with_conversation_thread(THREAD.to_owned())
        .with_materialization(ApplicationMaterializationPath::new(
            ApplicationContinuation::Scoped,
        ))
        .with_delegation(scope),
        None,
    )
    .await
    .unwrap();
    materialized.unwrap()
}

#[tokio::test]
async fn asymmetric_agent_diamond_deduplicates_hops_without_double_charging() {
    use elitea_agent_runtime::delegation::{DelegationPolicy, NarrowingMode};
    let mut versions = BTreeMap::new();
    let mut leaf_refs = Vec::new();
    for index in 0_u64..20 {
        let id = (10 + index, 100 + index);
        versions.insert(id, version("agent", "Leaf", vec![]));
        leaf_refs.push(reference(id, "agent", &format!("leaf_{index}")));
    }
    versions.insert((7, 8), version("agent", "Shared", leaf_refs));
    versions.insert(
        (5, 6),
        version("agent", "Mid", vec![reference((7, 8), "agent", "shared")]),
    );
    versions.insert(
        (1, 2),
        version("agent", "Left", vec![reference((7, 8), "agent", "shared")]),
    );
    versions.insert(
        (3, 4),
        version("agent", "Right", vec![reference((5, 6), "agent", "mid")]),
    );

    let fixture = Fixture::new(versions);
    let policy = DelegationPolicy::new(6, NarrowingMode::Enforce, []).unwrap();
    let root_tools = vec![
        reference((1, 2), "agent", "left"),
        reference((3, 4), "agent", "right"),
    ];
    let materialized = materialize_diamond_root(
        &fixture,
        root_tools,
        DelegationScope::root(Arc::new(policy), GrantSet::unconstrained()),
    )
    .await;
    assert_eq!(materialized.tools.len(), 2);
    // 24 unique versions (Left, Right, Mid, Shared, 20 leaves) vs 44 un-memoized hops.
    assert_eq!(fixture.reads.lock().unwrap().len(), 24);
}

#[tokio::test]
async fn agent_diamond_isolates_differing_narrowed_grants() {
    use elitea_agent_runtime::delegation::{
        DelegationGrant, DelegationPolicy, EdgeKey, EdgeKind, NarrowingMode,
    };
    let versions = BTreeMap::from([
        ((7, 8), version("agent", "Shared", vec![])),
        (
            (1, 2),
            version("agent", "Left", vec![reference((7, 8), "agent", "shared")]),
        ),
        (
            (3, 4),
            version("agent", "Right", vec![reference((7, 8), "agent", "shared")]),
        ),
    ]);
    let edge = |id: u64, caller: u64, classes: &[&str]| {
        let class_set = classes
            .iter()
            .map(|c| (*c).to_owned())
            .collect::<BTreeSet<_>>();
        let grants = GrantSet::from_callee(&[], &class_set);
        (
            EdgeKey {
                caller: ApplicationId::from_test_number(u128::from(caller)),
                callee: ApplicationId::from_test_number(7),
                kind: EdgeKind::AgentTool,
            },
            DelegationGrant::new(
                DelegationGrantId::from_test_number(u128::from(id)),
                grants.digest(),
                grants,
            )
            .unwrap(),
        )
    };
    let policy = DelegationPolicy::new(6, NarrowingMode::Enforce, ["public".to_owned()])
        .unwrap()
        .with_grants(
            Some(ApplicationId::from_test_number(99)),
            [edge(1, 1, &["pii"])],
        )
        .unwrap();
    let fixture = Fixture::with_data_classes(versions, BTreeMap::from([((7, 8), vec!["pii"])]));
    let root_grants = GrantSet::from_callee(&[], &BTreeSet::from(["public".to_owned()]));
    let materialized = materialize_diamond_root(
        &fixture,
        vec![
            reference((1, 2), "agent", "left"),
            reference((3, 4), "agent", "right"),
        ],
        DelegationScope::root(Arc::new(policy), root_grants),
    )
    .await;
    assert_eq!(fixture.reads.lock().unwrap().len(), 3);
    let left_ev = materialized.tools[0]
        .child_tools
        .delegation_of("elitea_agent_0e82efb7b93bb9c8974344cc")
        .unwrap();
    let right_ev = materialized.tools[1]
        .child_tools
        .delegation_of("elitea_agent_0e82efb7b93bb9c8974344cc")
        .unwrap();
    assert!(left_ev.refusal.is_none());
    assert!(right_ev.refusal.is_some());
    assert_ne!(
        left_ev.effective_grant_digest,
        right_ev.effective_grant_digest
    );
}

#[tokio::test]
async fn pipeline_diamond_bind_avoids_exceeding_edge_traversal_cap() {
    let mut versions = BTreeMap::new();
    let mut shared_yaml =
        String::from("state: {input: str, messages: list, answer: str}\nentry_point: n0\nnodes:\n");
    let mut shared_tools = Vec::new();
    for i in 0_u64..24 {
        let leaf_id = (100 + i, 200 + i);
        versions.insert(leaf_id, version("pipeline", PLAIN_GRAPH, vec![]));
        let alias = format!("leaf_{i}");
        shared_tools.push(reference(leaf_id, "pipeline", &alias));
        let next = if i + 1 == 24 {
            "END".to_owned()
        } else {
            format!("n{}", i + 1)
        };
        let _ = std::fmt::Write::write_fmt(
            &mut shared_yaml,
            format_args!(
                "  - id: n{i}\n    type: agent\n    tool: {alias}\n    input_mapping: {{task: {{type: variable, value: input}}}}\n    output: [answer]\n    transition: {next}\n"
            ),
        );
    }
    versions.insert((10, 11), version("pipeline", &shared_yaml, shared_tools));
    let mut root_yaml =
        String::from("state: {input: str, messages: list, answer: str}\nentry_point: b0\nnodes:\n");
    let mut root_tools = Vec::new();
    for branch in 0_u64..3 {
        let branch_id = (2 + branch, 3 + branch);
        let branch_yaml = "state: {input: str, messages: list, answer: str}\nentry_point: call_shared\nnodes:\n  - id: call_shared\n    type: agent\n    tool: shared\n    input_mapping: {task: {type: variable, value: input}}\n    output: [answer]\n    transition: END\n";
        versions.insert(
            branch_id,
            version(
                "pipeline",
                branch_yaml,
                vec![reference((10, 11), "pipeline", "shared")],
            ),
        );
        let alias = format!("branch_{branch}");
        root_tools.push(reference(branch_id, "pipeline", &alias));
        let next = if branch + 1 == 3 {
            "END".to_owned()
        } else {
            format!("b{}", branch + 1)
        };
        let _ = std::fmt::Write::write_fmt(
            &mut root_yaml,
            format_args!(
                "  - id: b{branch}\n    type: agent\n    tool: {alias}\n    input_mapping: {{task: {{type: variable, value: input}}}}\n    output: [answer]\n    transition: {next}\n"
            ),
        );
    }
    versions.insert((1, 2), version("pipeline", &root_yaml, root_tools));
    let fixture = Fixture::new(versions);
    let (def, _runtimes) = fixture.saved_tool_runtimes_for((1, 2)).await;
    assert_eq!(def.application_nodes().count(), 3);
    assert_eq!(fixture.reads.lock().unwrap().len(), 29);
}
