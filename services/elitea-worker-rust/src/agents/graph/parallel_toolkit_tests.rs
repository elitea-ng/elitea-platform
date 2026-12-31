#![allow(
    clippy::disallowed_methods,
    clippy::items_after_statements,
    clippy::too_many_lines,
    clippy::unnecessary_literal_bound,
    reason = "unit and component tests for direct Toolkit fixed Parallel branches"
)]

use std::collections::{BTreeMap, BTreeSet, HashMap, VecDeque};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex as StdMutex};
use std::time::Duration;

use adk_rust::graph::checkpoint::{Checkpointer, MemoryCheckpointer};
use adk_rust::graph::interrupt::Interrupt;
use adk_rust::graph::{Checkpoint, ExecutionConfig, GraphError, State};
use adk_rust::{AdkError, ErrorCategory, ErrorComponent, Tool, ToolContext};
use async_trait::async_trait;
use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use elitea_agent_runtime::graph::http_action::{
    HTTP_ACTION_RECEIPT_SCHEMA, HTTP_ACTION_SNAPSHOT_SCHEMA, HttpActionData, HttpActionError,
    HttpActionFrozenNodeV2, HttpActionFrozenSnapshotV2, HttpActionInvocationV3,
    HttpActionNodeDefinition, HttpActionProjection, HttpActionReceiptState, HttpActionReceiptV2,
    effect_id_v3_hex, frozen_binding_digest,
};
use elitea_agent_runtime::graph::node_recovery::NodeRecoveryPolicy;
use elitea_agent_runtime::graph::node_settings::NodeSettingsRefusal;
use elitea_object_ids::{ApplicationId, ApplicationVersionId};
use ring::digest;
use serde_json::{Value, json};
use tokio::sync::Mutex;

use super::ParallelBranchDefinition;
use super::compiler::{
    ParallelCompilerBinding, PipelineConfigurationError, PipelineDefinition, PipelineNodeRuntimes,
};
use super::direct_tool::{
    DirectToolExecutionError, DirectToolNodeDefinition, DirectToolSelection,
    EFFECT_WRITER_UNAVAILABLE_CODE, PipelineDirectToolResolver, ResolvedDirectTool,
};
use super::fanout_test_ledger::TestLedger;
use super::http_action_runtime::PipelineHttpActionExecutor;
use super::node_events::pipeline_node_event_channel;
use super::node_recovery_runtime::{
    NodeAttemptActivation, NodeAttemptJournal, NodeRecoveryFactory,
};
use super::parallel::{
    BRANCH_MAY_HAVE_STARTED_CODE, ParallelActivation, ParallelCheckpointAppender,
    ParallelCheckpointAuthority, ParallelChildCheckpoint, ParallelChildCheckpointerFactory,
    ParallelChildOrigin,
};
use crate::agents::pipeline::saved_child_http::SavedChildScopeRef;
use crate::agents::pipeline::saved_child_scope_provider::{
    SavedChildRootIdentity, SavedChildScopeRegistrar,
};
use crate::state::TestStateWriterLease;
use crate::toolkits::{SensitiveToolPolicy, ToolAdmissionPolicy};
use crate::transport::runtime_context::{HttpActionRpcError, HttpActionRpcResponse};

const EXEC_ID: &str = "exec-parallel-toolkit";
const GENERATION: u64 = 3;

#[derive(Default)]
struct InMemoryAppender(Mutex<Vec<Checkpoint>>);

fn same_checkpoint(left: &Checkpoint, right: &Checkpoint) -> bool {
    serde_json::to_value(left).ok() == serde_json::to_value(right).ok()
}

#[async_trait]
impl Checkpointer for InMemoryAppender {
    async fn save(&self, checkpoint: &Checkpoint) -> Result<String, GraphError> {
        let mut rows = self.0.lock().await;
        if let Some(existing) = rows
            .iter()
            .find(|row| row.checkpoint_id == checkpoint.checkpoint_id)
        {
            return if same_checkpoint(existing, checkpoint) {
                Ok(existing.checkpoint_id.clone())
            } else {
                Err(GraphError::CheckpointError("immutable conflict".to_owned()))
            };
        }
        rows.push(checkpoint.clone());
        Ok(checkpoint.checkpoint_id.clone())
    }
    async fn load(&self, thread: &str) -> Result<Option<Checkpoint>, GraphError> {
        Ok(self
            .0
            .lock()
            .await
            .iter()
            .rev()
            .find(|row| row.thread_id == thread)
            .cloned())
    }
    async fn load_by_id(&self, id: &str) -> Result<Option<Checkpoint>, GraphError> {
        Ok(self
            .0
            .lock()
            .await
            .iter()
            .find(|row| row.checkpoint_id == id)
            .cloned())
    }
    async fn list(&self, thread: &str) -> Result<Vec<Checkpoint>, GraphError> {
        Ok(self
            .0
            .lock()
            .await
            .iter()
            .filter(|row| row.thread_id == thread)
            .cloned()
            .collect())
    }
    async fn delete(&self, thread: &str) -> Result<(), GraphError> {
        self.0.lock().await.retain(|row| row.thread_id != thread);
        Ok(())
    }
}

#[async_trait]
impl ParallelCheckpointAppender for InMemoryAppender {
    async fn append_after(
        &self,
        expected: Option<&Checkpoint>,
        candidate: &Checkpoint,
    ) -> Result<String, GraphError> {
        let latest = self.load(&candidate.thread_id).await?;
        let matches = match (expected, latest.as_ref()) {
            (Some(expected), Some(latest)) => same_checkpoint(expected, latest),
            (None, None) => true,
            _ => false,
        };
        if !matches
            && latest.as_ref().map(|row| &row.checkpoint_id) != Some(&candidate.checkpoint_id)
        {
            return Err(GraphError::CheckpointError(
                "atomic expected-parent conflict".to_owned(),
            ));
        }
        self.save(candidate).await
    }
}

type OpenedJournalRecord = (String, String, Option<[u8; 32]>, [u8; 32]);

struct PerThreadJournalFactory {
    allowed_prefix: String,
    stores: Mutex<HashMap<String, Arc<InMemoryAppender>>>,
    opened: StdMutex<Vec<OpenedJournalRecord>>,
    lease: StdMutex<Arc<TestStateWriterLease>>,
}

impl PerThreadJournalFactory {
    fn for_thread(thread_id: String) -> Arc<Self> {
        Arc::new(Self {
            allowed_prefix: thread_id,
            stores: Mutex::default(),
            opened: StdMutex::default(),
            lease: StdMutex::new(Arc::new(TestStateWriterLease::current())),
        })
    }

    fn revoke_lease(&self) {
        self.lease.lock().expect("lease").revoke();
    }

    fn restore_lease(&self) {
        *self.lease.lock().expect("lease") = Arc::new(TestStateWriterLease::current());
    }

    fn opened_records(&self) -> Vec<OpenedJournalRecord> {
        self.opened.lock().expect("opened").clone()
    }
}

#[async_trait]
impl NodeRecoveryFactory for PerThreadJournalFactory {
    async fn open(
        &self,
        activation: &NodeAttemptActivation,
        policy: &NodeRecoveryPolicy,
    ) -> Result<NodeAttemptJournal, GraphError> {
        let matches_thread = activation.root_thread_id == self.allowed_prefix
            || activation
                .root_thread_id
                .strip_prefix(&self.allowed_prefix)
                .is_some_and(|rest| rest.starts_with('/'));
        if !self.allowed_prefix.is_empty() && !matches_thread {
            return Err(GraphError::Other(
                "pipeline.node_recovery.invalid_scope".to_owned(),
            ));
        }
        if !self.allowed_prefix.is_empty() && activation.visit.is_none() {
            return Err(GraphError::Other(
                "pipeline.node_recovery.unscoped_child".to_owned(),
            ));
        }
        let mut hash = digest::Context::new(&digest::SHA256);
        hash.update(b"test.parallel_toolkit.node-journal.v1\0");
        hash.update(activation.root_thread_id.as_bytes());
        hash.update(b"\0");
        hash.update(activation.node_id.as_bytes());
        hash.update(&activation.step.to_be_bytes());
        hash.update(&activation.node_digest);
        hash.update(&activation.input_digest);
        if let Some(visit) = &activation.visit {
            hash.update(visit);
        }
        let mut activation_id = [0_u8; 32];
        activation_id.copy_from_slice(hash.finish().as_ref());
        let journal_thread = format!("n1:{}", URL_SAFE_NO_PAD.encode(activation_id));
        let store = Arc::clone(
            self.stores
                .lock()
                .await
                .entry(journal_thread.clone())
                .or_insert_with(|| Arc::new(InMemoryAppender::default())),
        );
        self.opened.lock().expect("opened").push((
            activation.root_thread_id.clone(),
            activation.node_id.clone(),
            activation.visit,
            activation_id,
        ));
        let lease = Arc::clone(&self.lease.lock().expect("lease"));
        Ok(NodeAttemptJournal::bound(
            store,
            lease,
            journal_thread,
            activation_id,
            policy.clone(),
        ))
    }
}

#[derive(Default)]
struct ToolkitFanoutAuthority {
    parent: InMemoryAppender,
    child_stores: Mutex<HashMap<String, Arc<MemoryCheckpointer>>>,
    child_journals: StdMutex<HashMap<String, Arc<PerThreadJournalFactory>>>,
    provide_recovery: Option<bool>,
}

impl ToolkitFanoutAuthority {
    fn without_recovery() -> Arc<Self> {
        Arc::new(Self {
            provide_recovery: Some(false),
            ..Self::default()
        })
    }

    fn recovery_enabled(&self) -> bool {
        self.provide_recovery.unwrap_or(true)
    }

    fn child_journals_snapshot(&self) -> HashMap<String, Arc<PerThreadJournalFactory>> {
        self.child_journals.lock().expect("journals").clone()
    }
}

#[async_trait]
impl Checkpointer for ToolkitFanoutAuthority {
    async fn save(&self, checkpoint: &Checkpoint) -> Result<String, GraphError> {
        self.parent.save(checkpoint).await
    }
    async fn load(&self, thread: &str) -> Result<Option<Checkpoint>, GraphError> {
        self.parent.load(thread).await
    }
    async fn load_by_id(&self, id: &str) -> Result<Option<Checkpoint>, GraphError> {
        self.parent.load_by_id(id).await
    }
    async fn list(&self, thread: &str) -> Result<Vec<Checkpoint>, GraphError> {
        self.parent.list(thread).await
    }
    async fn delete(&self, thread: &str) -> Result<(), GraphError> {
        self.parent.delete(thread).await
    }
}

#[async_trait]
impl ParallelCheckpointAppender for ToolkitFanoutAuthority {
    async fn append_after(
        &self,
        expected: Option<&Checkpoint>,
        candidate: &Checkpoint,
    ) -> Result<String, GraphError> {
        self.parent.append_after(expected, candidate).await
    }
}

#[async_trait]
impl ParallelChildCheckpointerFactory for ToolkitFanoutAuthority {
    fn child_origin(&self, _: &ParallelActivation) -> Result<ParallelChildOrigin, GraphError> {
        Ok(ParallelChildOrigin {
            execution_id: EXEC_ID.to_owned(),
            generation: GENERATION,
        })
    }

    fn branch_thread_id(
        &self,
        activation: &ParallelActivation,
        branch: &ParallelBranchDefinition,
        ordinal: usize,
        input_digest: &[u8; 32],
        origin: &ParallelChildOrigin,
    ) -> Result<String, GraphError> {
        let mut hash = digest::Context::new(&digest::SHA256);
        hash.update(b"p1:");
        hash.update(activation.root_thread_id.as_bytes());
        hash.update(activation.node_id.as_bytes());
        hash.update(&activation.step.to_be_bytes());
        hash.update(branch.id().as_bytes());
        hash.update(branch.node().as_bytes());
        hash.update(&ordinal.to_be_bytes());
        hash.update(input_digest);
        hash.update(origin.execution_id.as_bytes());
        Ok(format!("p1:{}", URL_SAFE_NO_PAD.encode(hash.finish())))
    }

    async fn for_branch(
        &self,
        activation: &ParallelActivation,
        branch: &ParallelBranchDefinition,
        ordinal: usize,
        input_digest: &[u8; 32],
        origin: &ParallelChildOrigin,
    ) -> Result<ParallelChildCheckpoint, GraphError> {
        let thread_id = self.branch_thread_id(activation, branch, ordinal, input_digest, origin)?;
        let store = Arc::clone(
            self.child_stores
                .lock()
                .await
                .entry(thread_id.clone())
                .or_insert_with(|| Arc::new(MemoryCheckpointer::new())),
        );
        let node_recovery = if self.recovery_enabled() {
            Some(Arc::clone(
                self.child_journals
                    .lock()
                    .expect("journals")
                    .entry(thread_id.clone())
                    .or_insert_with(|| PerThreadJournalFactory::for_thread(thread_id.clone())),
            ) as Arc<dyn NodeRecoveryFactory>)
        } else {
            None
        };
        Ok(ParallelChildCheckpoint {
            admitted_threads: BTreeSet::from([thread_id.clone()]),
            thread_id,
            checkpointer: store,
            parallel_authority: None,
            node_recovery,
            tool_pipelines: None,
        })
    }
}

impl ParallelCheckpointAuthority for ToolkitFanoutAuthority {}

fn sha256_hex(bytes: &[u8]) -> String {
    use std::fmt::Write;
    let hash = digest::digest(&digest::SHA256, bytes);
    let mut out = String::with_capacity(64);
    for b in hash.as_ref() {
        let _ = write!(out, "{b:02x}");
    }
    out
}

#[derive(Default)]
struct RecordingScopeRegistrar {
    next_id: AtomicUsize,
}

#[async_trait]
impl SavedChildScopeRegistrar for RecordingScopeRegistrar {
    async fn register_scope(
        &self,
        registration_json: Vec<u8>,
    ) -> Result<SavedChildScopeRef, HttpActionError> {
        let seq = self.next_id.fetch_add(1, Ordering::SeqCst) + 1;
        Ok(SavedChildScopeRef {
            scope_id: sha256_hex(format!("scope-{seq}").as_bytes()),
            revision: 1,
            digest_sha256: sha256_hex(&registration_json),
        })
    }
}

struct ScriptedHttpExecutor {
    calls: StdMutex<Vec<HttpActionInvocationV3>>,
    status: u16,
    data: Value,
}

#[async_trait]
impl PipelineHttpActionExecutor for ScriptedHttpExecutor {
    async fn execute(
        &self,
        invocation: &HttpActionInvocationV3,
        _: Duration,
    ) -> Result<HttpActionRpcResponse, HttpActionRpcError> {
        self.calls.lock().expect("calls").push(invocation.clone());
        let effect_id = effect_id_v3_hex(
            EXEC_ID,
            GENERATION,
            &invocation.activation_id,
            invocation.attempt,
            &invocation.binding_digest,
            &invocation.inputs_digest,
        );
        Ok(HttpActionRpcResponse {
            receipt: HttpActionReceiptV2 {
                schema_version: HTTP_ACTION_RECEIPT_SCHEMA.to_owned(),
                effect_id,
                activation_id: invocation.activation_id.clone(),
                request_digest: "aa".repeat(32),
                binding_digest: invocation.binding_digest.clone(),
                state: HttpActionReceiptState::Completed,
                result: Some(HttpActionProjection {
                    status: self.status,
                    content_type: Some("application/json".to_owned()),
                    byte_length: 24,
                    data: HttpActionData::Json {
                        value: self.data.clone(),
                    },
                }),
                failure_code: None,
            },
            retryable: false,
        })
    }
}

fn snapshot_for_nodes(yaml: &str, nodes: &[(&str, &str)]) -> Arc<HttpActionFrozenSnapshotV2> {
    let instructions_digest = sha256_hex(yaml.as_bytes());
    let mut frozen_nodes = Vec::with_capacity(nodes.len());
    for (node_id, node_yaml) in nodes {
        let def = HttpActionNodeDefinition::from_yaml(node_yaml).expect("parse http node");
        let wire = def.template_wire();
        let template_digest = sha256_hex(&wire);
        frozen_nodes.push(HttpActionFrozenNodeV2 {
            node_id: (*node_id).to_owned(),
            operation: def.operation().to_owned(),
            template_wire_b64: base64::engine::general_purpose::STANDARD.encode(&wire),
            template_digest,
            binding_digest: String::new(),
            output: def.output_keys().to_vec(),
            transition: def.transition().map(str::to_owned),
        });
    }
    let mut snapshot = HttpActionFrozenSnapshotV2 {
        schema_version: HTTP_ACTION_SNAPSHOT_SCHEMA.to_owned(),
        application_id: ApplicationId::from_test_number(31),
        version_id: ApplicationVersionId::from_test_number(41),
        instructions_digest,
        nodes: frozen_nodes,
    };
    for i in 0..snapshot.nodes.len() {
        let digest = frozen_binding_digest(&snapshot, &snapshot.nodes[i]);
        snapshot.nodes[i].binding_digest = digest;
    }
    Arc::new(snapshot)
}

type ToolOutcome = Result<Value, AdkError>;
type ScriptedToolResponse = Box<dyn Fn(&Value) -> ToolOutcome + Send + Sync>;

struct ScriptedToolkitTool {
    name: &'static str,
    read_only: bool,
    calls: Arc<AtomicUsize>,
    seen_args: Arc<StdMutex<Vec<Value>>>,
    responses: StdMutex<VecDeque<ScriptedToolResponse>>,
    on_call: Option<Arc<dyn Fn() + Send + Sync>>,
}

impl ScriptedToolkitTool {
    fn succeeding(
        name: &'static str,
        read_only: bool,
        value: Value,
    ) -> (Arc<Self>, Arc<AtomicUsize>, Arc<StdMutex<Vec<Value>>>) {
        let calls = Arc::new(AtomicUsize::new(0));
        let seen_args = Arc::new(StdMutex::new(Vec::new()));
        let v2 = value.clone();
        let tool = Arc::new(Self {
            name,
            read_only,
            calls: Arc::clone(&calls),
            seen_args: Arc::clone(&seen_args),
            responses: StdMutex::new(VecDeque::from([
                Box::new(move |_: &Value| Ok(value.clone())) as ScriptedToolResponse,
                Box::new(move |_: &Value| Ok(v2.clone())) as ScriptedToolResponse,
            ])),
            on_call: None,
        });
        (tool, calls, seen_args)
    }
}

#[async_trait]
impl Tool for ScriptedToolkitTool {
    fn name(&self) -> &'static str {
        self.name
    }
    fn description(&self) -> &'static str {
        "scripted parallel toolkit tool"
    }
    fn is_read_only(&self) -> bool {
        self.read_only
    }
    async fn execute(&self, _: Arc<dyn ToolContext>, args: Value) -> adk_rust::Result<Value> {
        self.calls.fetch_add(1, Ordering::SeqCst);
        self.seen_args.lock().expect("seen_args").push(args.clone());
        if let Some(hook) = &self.on_call {
            hook();
        }
        let next = self
            .responses
            .lock()
            .expect("responses")
            .pop_front()
            .expect("scripted tool response");
        next(&args)
    }
}

struct MapResolver(BTreeMap<String, ResolvedDirectTool>);

impl PipelineDirectToolResolver for MapResolver {
    fn resolve(
        &self,
        selection: &DirectToolSelection,
    ) -> Result<ResolvedDirectTool, DirectToolExecutionError> {
        self.0
            .get(&format!("{}:{}", selection.alias(), selection.tool()))
            .cloned()
            .ok_or(DirectToolExecutionError::Unavailable)
    }
}

fn sensitive_policy() -> SensitiveToolPolicy {
    let config = json!({
        "toolkit_security": {
            "sensitive_tools": {"etl_artifacts": ["create_file"]},
            "sensitive_action_company_name": "Example Corp"
        }
    });
    ToolAdmissionPolicy::from_runtime_config(config.as_object().expect("runtime policy"))
        .expect("sensitive policy")
        .sensitive_tool("etl_artifacts", "ETL artifacts", "create_file")
        .expect("sensitive action")
}

/// 1. Parallel branch running direct `type: toolkit` alongside `type: http`,
///    mirroring `etl_job.yaml` `publish: write_report || send_webhook`,
///    including builtin `output: [output]` and parsing `etl_job.yaml`'s exact
///    `publish` + `write_report` + `send_webhook` nodes.
#[tokio::test]
async fn parallel_toolkit_alongside_http_and_etl_publish_fixture_execute_cleanly() {
    let etl_job_path = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../scripts/acceptance/etl/pipelines/etl_job.yaml");
    let etl_job_yaml = std::fs::read_to_string(&etl_job_path).expect("read etl_job.yaml");
    let publish_start = etl_job_yaml
        .find("  - id: publish\n")
        .expect("publish node in etl_job.yaml");
    let record_pub_start = etl_job_yaml[publish_start..]
        .find("\n  - id: record_publication\n")
        .map(|offset| publish_start + offset)
        .expect("record_publication after publish");
    let publish_yaml = etl_job_yaml[publish_start..record_pub_start]
        .replace("transition: record_publication", "transition: END");
    let write_report_start = etl_job_yaml
        .find("  - id: write_report\n")
        .expect("write_report node in etl_job.yaml");
    let compose_start = etl_job_yaml[write_report_start..]
        .find("\n  - id: compose_answer\n")
        .map(|offset| write_report_start + offset)
        .expect("compose_answer after send_webhook");
    let branches_yaml = &etl_job_yaml[write_report_start..compose_start];
    let send_webhook_start = etl_job_yaml
        .find("  - id: send_webhook\n")
        .expect("send_webhook node");
    let send_webhook_yaml = etl_job_yaml[send_webhook_start..compose_start]
        .strip_prefix("  - ")
        .expect("list item prefix")
        .replace("\n    ", "\n");
    let send_webhook_node_yaml = {
        let mut out = String::new();
        let mut in_settings = false;
        for line in send_webhook_yaml.lines() {
            if line == "settings:" {
                in_settings = true;
                continue;
            }
            if in_settings && (line.starts_with(' ') || line.starts_with('\t')) {
                continue;
            }
            in_settings = false;
            out.push_str(line);
            out.push('\n');
        }
        out
    };

    let pipeline_yaml = format!(
        "state:\n  run_id: {{type: str}}\n  report_name: {{type: str}}\n  report_json: {{type: str}}\n  webhook_payload: {{type: dict}}\n  publish_results: {{type: list}}\nentry_point: publish\nnodes:\n{publish_yaml}\n{branches_yaml}\n"
    );

    let definition = PipelineDefinition::from_yaml(&pipeline_yaml)
        .expect("etl_job.yaml publish (write_report toolkit || send_webhook http) must compile");

    let (tool, calls, seen_args) = ScriptedToolkitTool::succeeding(
        "create_file",
        false,
        json!("artifact://reports/report-run1.json"),
    );
    let resolver: Arc<dyn PipelineDirectToolResolver> = Arc::new(MapResolver(BTreeMap::from([(
        "ETL artifacts:create_file".to_owned(),
        ResolvedDirectTool::new(tool, None),
    )])));
    let http_executor = Arc::new(ScriptedHttpExecutor {
        calls: StdMutex::new(Vec::new()),
        status: 200,
        data: json!({"accepted": true}),
    });
    let snapshot = snapshot_for_nodes(&pipeline_yaml, &[("send_webhook", &send_webhook_node_yaml)]);
    let authority = Arc::new(ToolkitFanoutAuthority::default());
    let checkpointer: Arc<dyn Checkpointer> = authority.clone();
    let runtimes = PipelineNodeRuntimes::new(None, Some(resolver), None)
        .with_http_action(http_executor.clone(), snapshot)
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_saved_child_registrar(Arc::new(RecordingScopeRegistrar::default()))
        .with_root_source_identity(
            SavedChildRootIdentity::from_source_definition(Some(&json!({
                "application_id": "00000000-0000-0000-0000-000000000031",
                "version_id": "00000000-0000-0000-0000-000000000041",
                "source_definition_sha256": sha256_hex(pipeline_yaml.as_bytes()),
            })))
            .expect("root source identity"),
        )
        .with_node_recovery_authority(PerThreadJournalFactory::for_thread(String::new()))
        .with_parallel(ParallelCompilerBinding::for_tests(
            authority.clone(),
            tokio::time::Instant::now() + Duration::from_secs(30),
            None,
        ));

    let graph = definition
        .compile_with_runtime("etl-publish-root", checkpointer, None, &runtimes)
        .expect("compile etl publish parallel graph");
    let state = State::from([
        ("run_id".to_owned(), json!("run1")),
        ("report_name".to_owned(), json!("reports/report-run1.json")),
        ("report_json".to_owned(), json!("{\"ok\":true}")),
        ("webhook_payload".to_owned(), json!({"run_id": "run1"})),
        ("publish_results".to_owned(), json!([])),
    ]);
    let result = graph
        .invoke(state, ExecutionConfig::new("etl-publish-root"))
        .await
        .expect("publish parallel completes");

    assert_eq!(calls.load(Ordering::SeqCst), 1);
    assert_eq!(http_executor.calls.lock().unwrap().len(), 1);
    let args = seen_args.lock().unwrap();
    // etl_job.yaml maps `filepath` and `bucket_name` as `{type: fixed, value: null}`,
    // and a fixed mapping is forwarded verbatim, so the call carries explicit nulls.
    assert_eq!(
        args[0],
        json!({
            "filepath": null,
            "filename": "reports/report-run1.json",
            "filedata": "{\"ok\":true}",
            "bucket_name": null,
        })
    );
    let results = result["publish_results"]
        .as_array()
        .expect("publish_results list");
    assert_eq!(results.len(), 2);
    assert_eq!(results[0]["branch_id"], "report");
    assert_eq!(results[0]["status"], "succeeded");
    assert_eq!(
        results[0]["outputs"]["output"],
        json!("artifact://reports/report-run1.json")
    );
    assert_eq!(results[1]["branch_id"], "notify");
    assert_eq!(results[1]["status"], "succeeded");
    assert_eq!(results[1]["outputs"]["output"]["status"], json!(200));
}

/// 2. Effectful toolkit branch recovery:
///    - Class R replay after journal commit: 0 repeats
///    - Class C/F `BRANCH_MAY_HAVE_STARTED_CODE` on mid-write crash (lease lost mid-call): 0 repeats
///    - Fail-closed `EFFECT_WRITER_UNAVAILABLE_CODE` when journal absent
#[tokio::test]
async fn effectful_toolkit_branch_recovery_replay_may_have_started_and_writer_unavailable() {
    let yaml = r"
entry_point: gather
state:
  topic: str
  tk_out: str
  llm_out: str
  joined: list
nodes:
  - id: gather
    type: parallel
    branches:
      - {id: tk, node: write_artifact}
      - {id: sib, node: sib_tk}
    max_concurrency: 2
    wait: all
    error_policy: fail_after_drain
    output: [joined]
    transition: END
  - id: write_artifact
    type: toolkit
    toolkit_name: ETL artifacts
    tool: create_file
    input_mapping:
      filename: {type: fstring, value: 'reports/{topic}.json'}
    input: [topic]
    output: [tk_out]
  - id: sib_tk
    type: toolkit
    toolkit_name: Reader
    tool: read_info
    input_mapping:
      q: {type: variable, value: topic}
    output: [llm_out]
";
    let definition = PipelineDefinition::from_yaml(yaml).expect("compile");

    // 2a. Class R replay after journal commit (0 repeats).
    let (effect_tool, effect_calls, effect_args) =
        ScriptedToolkitTool::succeeding("create_file", false, json!("written-ok"));
    let (read_tool, read_calls, _) =
        ScriptedToolkitTool::succeeding("read_info", true, json!("sib-ok"));
    let resolver: Arc<dyn PipelineDirectToolResolver> = Arc::new(MapResolver(BTreeMap::from([
        (
            "ETL artifacts:create_file".to_owned(),
            ResolvedDirectTool::new(effect_tool, None),
        ),
        (
            "Reader:read_info".to_owned(),
            ResolvedDirectTool::new(read_tool, None),
        ),
    ])));

    let authority = Arc::new(ToolkitFanoutAuthority::default());
    let runtimes = PipelineNodeRuntimes::new(None, Some(Arc::clone(&resolver)), None)
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_node_recovery_authority(PerThreadJournalFactory::for_thread(String::new()))
        .with_parallel(ParallelCompilerBinding::for_tests(
            authority.clone(),
            tokio::time::Instant::now() + Duration::from_secs(30),
            None,
        ));
    let graph = definition
        .compile_with_runtime("tk-replay-root", authority.clone(), None, &runtimes)
        .expect("compile");
    let first = graph
        .invoke(
            State::from([
                ("topic".to_owned(), json!("orders")),
                ("joined".to_owned(), json!([])),
            ]),
            ExecutionConfig::new("tk-replay-root"),
        )
        .await
        .expect("first run succeeds");
    assert_eq!(effect_calls.load(Ordering::SeqCst), 1);
    assert_eq!(read_calls.load(Ordering::SeqCst), 1);
    assert_eq!(
        effect_args.lock().unwrap()[0],
        json!({"filename": "reports/orders.json"})
    );
    let joined = first["joined"].as_array().unwrap();
    assert_eq!(joined[0]["outputs"]["tk_out"], json!("written-ok"));

    // Verify a visit-scoped journal was opened ONLY for the effectful child and replay performs 0 repeats.
    let journals = authority.child_journals_snapshot();
    let opened_factories: Vec<(&String, &Arc<PerThreadJournalFactory>)> = journals
        .iter()
        .filter(|(_, factory)| !factory.opened_records().is_empty())
        .collect();
    assert_eq!(
        opened_factories.len(),
        1,
        "only effectful toolkit branch opened a journal"
    );
    let (_branch_thread, branch_factory) = opened_factories[0];
    let opened = branch_factory.opened_records();
    assert_eq!(opened.len(), 1);
    assert!(
        opened[0].2.is_some(),
        "toolkit branch journal must be visit-scoped"
    );

    // Simulate a crash right after the effectful tool committed its journal, before
    // child/parent checkpoints persisted: clear checkpoints while preserving journals,
    // then re-run the Parallel graph -> Class R replay returns the committed result with 0 repeats.
    authority.child_stores.lock().await.clear();
    authority.parent.delete("tk-replay-root").await.unwrap();
    let replayed = graph
        .invoke(
            State::from([
                ("topic".to_owned(), json!("orders")),
                ("joined".to_owned(), json!([])),
            ]),
            ExecutionConfig::new("tk-replay-root"),
        )
        .await
        .expect("replayed Parallel run succeeds from committed journal");
    let replayed_joined = replayed["joined"].as_array().unwrap();
    assert_eq!(replayed_joined[0]["outputs"]["tk_out"], json!("written-ok"));
    assert_eq!(
        effect_calls.load(Ordering::SeqCst),
        1,
        "Class R replay must perform 0 repeats"
    );

    // 2b. Class C/F BRANCH_MAY_HAVE_STARTED_CODE on mid-write crash (lease lost before commit, 0 repeats on recovery).
    let crash_calls = Arc::new(AtomicUsize::new(0));
    let crash_authority = Arc::new(ToolkitFanoutAuthority::default());
    let crash_authority_for_hook = Arc::clone(&crash_authority);
    let crash_tool = Arc::new(ScriptedToolkitTool {
        name: "create_file",
        read_only: false,
        calls: Arc::clone(&crash_calls),
        seen_args: Arc::new(StdMutex::new(Vec::new())),
        responses: StdMutex::new(VecDeque::from([
            Box::new(|_: &Value| Ok(json!("written-once"))) as ScriptedToolResponse,
            Box::new(|_: &Value| -> ToolOutcome {
                panic!("must never repeat after mid-write lease loss")
            }) as ScriptedToolResponse,
        ])),
        on_call: Some(Arc::new(move || {
            for factory in crash_authority_for_hook.child_journals_snapshot().values() {
                factory.revoke_lease();
            }
        })),
    });
    let (sib_tool2, _, _) = ScriptedToolkitTool::succeeding("read_info", true, json!("sib-ok"));
    let crash_resolver: Arc<dyn PipelineDirectToolResolver> =
        Arc::new(MapResolver(BTreeMap::from([
            (
                "ETL artifacts:create_file".to_owned(),
                ResolvedDirectTool::new(crash_tool, None),
            ),
            (
                "Reader:read_info".to_owned(),
                ResolvedDirectTool::new(sib_tool2, None),
            ),
        ])));
    let crash_runtimes = PipelineNodeRuntimes::new(None, Some(crash_resolver), None)
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_node_recovery_authority(PerThreadJournalFactory::for_thread(String::new()))
        .with_parallel(ParallelCompilerBinding::for_tests(
            crash_authority.clone(),
            tokio::time::Instant::now() + Duration::from_secs(30),
            None,
        ));
    let crash_graph = definition
        .compile_with_runtime(
            "tk-crash-root",
            crash_authority.clone(),
            None,
            &crash_runtimes,
        )
        .expect("compile crash graph");
    let first_crash = crash_graph
        .invoke(
            State::from([
                ("topic".to_owned(), json!("orders")),
                ("joined".to_owned(), json!([])),
            ]),
            ExecutionConfig::new("tk-crash-root"),
        )
        .await
        .expect_err("lease loss mid-write must fail branch");
    assert_eq!(crash_calls.load(Ordering::SeqCst), 1);
    assert!(
        first_crash
            .to_string()
            .contains("graph.parallel.branch_failed"),
        "expected branch failure, got: {first_crash}"
    );
    // Simulate a crash before child/parent checkpoints saved, restore healthy writer lease on a
    // second claim, and re-run from the persisted Started journal:
    // branch must fail closed with BRANCH_MAY_HAVE_STARTED_CODE and 0 repeats.
    crash_authority.child_stores.lock().await.clear();
    crash_authority
        .parent
        .delete("tk-crash-root")
        .await
        .unwrap();
    for factory in crash_authority.child_journals_snapshot().values() {
        factory.restore_lease();
    }
    let second_claim = crash_graph
        .invoke(
            State::from([
                ("topic".to_owned(), json!("orders")),
                ("joined".to_owned(), json!([])),
            ]),
            ExecutionConfig::new("tk-crash-root"),
        )
        .await
        .expect_err("recovery from uncommitted Started journal must refuse repeat");
    assert_eq!(
        crash_calls.load(Ordering::SeqCst),
        1,
        "must not repeat uncommitted Started call"
    );
    assert!(
        second_claim
            .to_string()
            .contains(BRANCH_MAY_HAVE_STARTED_CODE),
        "expected {BRANCH_MAY_HAVE_STARTED_CODE}, got: {second_claim}"
    );

    // 2c. Fail-closed EFFECT_WRITER_UNAVAILABLE_CODE when journal is absent.
    let (no_j_tool, no_j_calls, _) =
        ScriptedToolkitTool::succeeding("create_file", false, json!("never"));
    let (sib_tool3, _, _) = ScriptedToolkitTool::succeeding("read_info", true, json!("sib-ok"));
    let no_j_resolver: Arc<dyn PipelineDirectToolResolver> =
        Arc::new(MapResolver(BTreeMap::from([
            (
                "ETL artifacts:create_file".to_owned(),
                ResolvedDirectTool::new(no_j_tool, None),
            ),
            (
                "Reader:read_info".to_owned(),
                ResolvedDirectTool::new(sib_tool3, None),
            ),
        ])));
    let no_j_authority = ToolkitFanoutAuthority::without_recovery();
    let continue_yaml = yaml.replace("error_policy: fail_after_drain", "on_error: continue");
    let continue_def = PipelineDefinition::from_yaml(&continue_yaml).expect("compile continue");
    let no_j_runtimes = PipelineNodeRuntimes::new(None, Some(Arc::clone(&no_j_resolver)), None)
        .with_parallel(ParallelCompilerBinding::for_tests(
            no_j_authority.clone(),
            tokio::time::Instant::now() + Duration::from_secs(30),
            None,
        ));
    let no_j_graph = continue_def
        .compile_with_runtime("tk-no-journal", no_j_authority, None, &no_j_runtimes)
        .expect("compile");
    let no_j_out = no_j_graph
        .invoke(
            State::from([
                ("topic".to_owned(), json!("orders")),
                ("joined".to_owned(), json!([])),
            ]),
            ExecutionConfig::new("tk-no-journal"),
        )
        .await
        .expect("on_error continue preserves sibling output");
    assert_eq!(
        no_j_calls.load(Ordering::SeqCst),
        0,
        "effectful tool never ran without journal"
    );
    let no_j_joined = no_j_out["joined"].as_array().unwrap();
    assert_eq!(no_j_joined[0]["status"], "failed");
    assert_eq!(
        no_j_joined[0]["error"]["code"],
        "graph.fanout.child_tool_unavailable"
    );
    assert_eq!(no_j_joined[1]["status"], "succeeded");
    assert_eq!(no_j_joined[1]["outputs"]["llm_out"], json!("sib-ok"));

    // Also prove the underlying DirectToolNode built without node_recovery emits EFFECT_WRITER_UNAVAILABLE_CODE directly.
    let direct_no_j = super::direct_tool::DirectToolNode::new(
        DirectToolNodeDefinition::from_yaml(
            r"
id: write_artifact
type: toolkit
toolkit_name: ETL artifacts
tool: create_file
input_mapping:
  filename: {type: fstring, value: 'reports/{topic}.json'}
input: [topic]
output: [tk_out]
",
        )
        .expect("direct tool def"),
        continue_def.declared_variable_types(),
        no_j_resolver,
    );
    let direct_err = adk_rust::graph::Node::execute(
        &direct_no_j,
        &adk_rust::graph::NodeContext::new(
            State::from([("topic".to_owned(), json!("orders"))]),
            ExecutionConfig::new("direct-no-j"),
            0,
        ),
    )
    .await
    .err()
    .expect("effectful DirectToolNode without journal must fail closed");
    assert!(
        direct_err
            .to_string()
            .contains(EFFECT_WRITER_UNAVAILABLE_CODE),
        "expected {EFFECT_WRITER_UNAVAILABLE_CODE}, got: {direct_err}"
    );
}

/// 3. Read-only toolkit branch with `settings:` (`retry_on_fail`, `on_error: continue`,
///    `always_output_data`) + C4 isolation (`node_errors` in `input_mapping` refused at
///    compile time, parent `node_errors` stripped at runtime, and `with_events(None)` does
///    not abort parent run on branch failure).
#[tokio::test]
async fn read_only_toolkit_branch_settings_and_c4_node_errors_isolation() {
    let base_yaml = r"
entry_point: gather
state:
  query: str
  a_out: str
  b_out: str
  joined: list
nodes:
  - id: gather
    type: parallel
    branches:
      - {id: a, node: tk_retry}
      - {id: b, node: tk_continue}
    max_concurrency: 2
    wait: all
    output: [joined]
    transition: END
  - id: tk_retry
    type: toolkit
    toolkit_name: Search
    tool: lookup
    input_mapping:
      q: {type: fstring, value: 'find {query}'}
    output: [a_out]
    settings:
      retry_on_fail: true
      max_tries: 2
      wait_between_tries_ms: 100
      on_error: stop
  - id: tk_continue
    type: toolkit
    toolkit_name: Search
    tool: lookup_b
    input_mapping:
      q: {type: variable, value: query}
    output: [b_out]
    settings:
      on_error: continue
      always_output_data: true
";

    // C4 compile-time refusal when owned toolkit maps `node_errors` via `input_mapping`.
    for bad_mapping in [
        "      node_errors: {type: fixed, value: x}\n",
        "      q: {type: variable, value: node_errors}\n",
    ] {
        let bad_yaml = base_yaml.replace(
            "      q: {type: fstring, value: 'find {query}'}\n",
            bad_mapping,
        );
        let err = PipelineDefinition::from_yaml(&bad_yaml)
            .err()
            .expect("owned toolkit mapping node_errors must be refused at compile time");
        assert!(matches!(
            err,
            PipelineConfigurationError::NodeSettings {
                ref node,
                refusal: NodeSettingsRefusal::NodeErrorsNestedMapping,
            } if node == "tk_retry"
        ));
    }

    let definition = PipelineDefinition::from_yaml(base_yaml).expect("valid settings compile");
    let retry_calls = Arc::new(AtomicUsize::new(0));
    let retry_args = Arc::new(StdMutex::new(Vec::new()));
    let retry_tool = Arc::new(ScriptedToolkitTool {
        name: "lookup",
        read_only: true,
        calls: Arc::clone(&retry_calls),
        seen_args: Arc::clone(&retry_args),
        responses: StdMutex::new(VecDeque::from([
            Box::new(|_: &Value| {
                Err(AdkError::new(
                    ErrorComponent::Tool,
                    ErrorCategory::Unavailable,
                    "tool.transient",
                    "transient",
                ))
            }) as _,
            Box::new(|args: &Value| Ok(json!(format!("ok:{}", args["q"].as_str().unwrap())))) as _,
        ])),
        on_call: None,
    });
    let fail_calls = Arc::new(AtomicUsize::new(0));
    let fail_tool = Arc::new(ScriptedToolkitTool {
        name: "lookup_b",
        read_only: true,
        calls: Arc::clone(&fail_calls),
        seen_args: Arc::new(StdMutex::new(Vec::new())),
        responses: StdMutex::new(VecDeque::from([Box::new(|_: &Value| {
            Err(AdkError::new(
                ErrorComponent::Tool,
                ErrorCategory::InvalidInput,
                "tool.bad_input",
                "permanent failure",
            ))
        }) as _])),
        on_call: None,
    });

    // Also include a root node `events` channel + parent_context to prove `.with_events(None)`
    // on the branch prevents a settled/failed branch from emitting root ExecutionFailed!
    struct TestNoState;
    impl adk_rust::State for TestNoState {
        fn get(&self, _: &str) -> Option<Value> {
            None
        }
        fn set(&mut self, _: String, _: Value) {}
        fn all(&self) -> HashMap<String, Value> {
            HashMap::new()
        }
    }
    struct TestNoSession;
    impl adk_rust::Session for TestNoSession {
        fn id(&self) -> &str {
            "session"
        }
        fn app_name(&self) -> &str {
            "app"
        }
        fn user_id(&self) -> &str {
            "user"
        }
        fn state(&self) -> &dyn adk_rust::State {
            &TestNoState
        }
        fn conversation_history(&self) -> Vec<adk_rust::Content> {
            Vec::new()
        }
    }
    struct TestInvocation {
        content: adk_rust::Content,
        config: adk_rust::RunConfig,
    }
    impl adk_rust::ReadonlyContext for TestInvocation {
        fn invocation_id(&self) -> &str {
            "inv"
        }
        fn agent_name(&self) -> &str {
            "agent"
        }
        fn user_id(&self) -> &str {
            "user"
        }
        fn app_name(&self) -> &str {
            "app"
        }
        fn session_id(&self) -> &str {
            "session"
        }
        fn branch(&self) -> &str {
            ""
        }
        fn user_content(&self) -> &adk_rust::Content {
            &self.content
        }
    }
    #[async_trait]
    impl adk_rust::CallbackContext for TestInvocation {
        fn artifacts(&self) -> Option<Arc<dyn adk_rust::Artifacts>> {
            None
        }
    }
    #[async_trait]
    impl adk_rust::InvocationContext for TestInvocation {
        fn agent(&self) -> Arc<dyn adk_rust::Agent> {
            unreachable!("parallel runner never reads parent agent")
        }
        fn memory(&self) -> Option<Arc<dyn adk_rust::Memory>> {
            None
        }
        fn session(&self) -> &dyn adk_rust::Session {
            &TestNoSession
        }
        fn run_config(&self) -> &adk_rust::RunConfig {
            &self.config
        }
        fn end_invocation(&self) {}
        fn ended(&self) -> bool {
            false
        }
        fn is_cancelled(&self) -> bool {
            false
        }
    }

    let (events, _receiver) = pipeline_node_event_channel();

    let resolver: Arc<dyn PipelineDirectToolResolver> = Arc::new(MapResolver(BTreeMap::from([
        (
            "Search:lookup".to_owned(),
            ResolvedDirectTool::new(retry_tool, None),
        ),
        (
            "Search:lookup_b".to_owned(),
            ResolvedDirectTool::new(fail_tool, None),
        ),
    ])));
    let authority = Arc::new(ToolkitFanoutAuthority::default());
    let runtimes = PipelineNodeRuntimes::new(None, Some(resolver), None)
        .with_events(events)
        .with_execution_id(EXEC_ID)
        .with_parallel(ParallelCompilerBinding::for_tests(
            authority.clone(),
            tokio::time::Instant::now() + Duration::from_secs(30),
            None,
        ));
    let graph = definition
        .compile_with_runtime("tk-settings-root", authority.clone(), None, &runtimes)
        .expect("compile");

    let parent_ctx: Arc<dyn adk_rust::InvocationContext> = Arc::new(TestInvocation {
        content: adk_rust::Content::new("user"),
        config: adk_rust::RunConfig::default(),
    });
    // Seed parent `node_errors` to verify C4 runtime stripping from parent_view.
    let result = graph
        .invoke(
            State::from([
                ("query".to_owned(), json!("rust")),
                ("joined".to_owned(), json!([])),
                (
                    "node_errors".to_owned(),
                    json!([{"node": "earlier", "code": "parent.err"}]),
                ),
            ]),
            ExecutionConfig::new("tk-settings-root").with_parent_context(parent_ctx),
        )
        .await
        .expect("parallel completes with retry + continue");

    assert_eq!(retry_calls.load(Ordering::SeqCst), 2, "retried once");
    assert_eq!(fail_calls.load(Ordering::SeqCst), 1);
    assert_eq!(retry_args.lock().unwrap()[0], json!({"q": "find rust"}));
    let joined = result["joined"].as_array().unwrap();
    assert_eq!(joined[0]["outputs"]["a_out"], json!("ok:find rust"));
    assert_eq!(joined[1]["status"], "succeeded");
    assert_eq!(joined[1]["outputs"]["b_out"], json!(""));
    // Parent `node_errors` stays untouched (only its seeded entry, never leaked into/from child).
    assert_eq!(
        result["node_errors"],
        json!([{"node": "earlier", "code": "parent.err"}])
    );
}

/// 4. Sensitive tool HITL pause/approve AND pause/reject (`_pipeline_blocked` string ->
///    `ParallelBranchTerminal::Blocked`, 0 tool calls on reject, 1 call on approve).
#[tokio::test]
async fn sensitive_toolkit_branch_pause_approve_and_reject_blocking() {
    let yaml = r#"
entry_point: gather
state:
  report_name: str
  tk_out: str
  sib_out: str
  joined: list
nodes:
  - id: gather
    type: parallel
    branches:
      - {id: tk, node: guarded_write}
      - {id: sib, node: sib_node}
    max_concurrency: 2
    wait: all
    on_error: stop
    output: [joined]
    transition: END
  - id: guarded_write
    type: toolkit
    toolkit_name: ETL artifacts
    tool: create_file
    input_mapping:
      filename: {type: variable, value: report_name}
    output: [tk_out]
  - id: sib_node
    type: state_modifier
    template: "ok"
    output: [sib_out]
"#;
    // Wait: state_modifier is not a Parallel branch; use a read-only toolkit node for sibling!
    let yaml = yaml.replace(
        "    type: state_modifier\n    template: \"ok\"",
        "    type: toolkit\n    toolkit_name: Reader\n    tool: read_info",
    );
    let definition = PipelineDefinition::from_yaml(&yaml).expect("compile");

    for approve in [true, false] {
        let (guarded_tool, guarded_calls, _) =
            ScriptedToolkitTool::succeeding("create_file", false, json!("created-file"));
        let (sib_tool, sib_calls, _) =
            ScriptedToolkitTool::succeeding("read_info", true, json!("sib-ok"));
        let resolver: Arc<dyn PipelineDirectToolResolver> =
            Arc::new(MapResolver(BTreeMap::from([
                (
                    "ETL artifacts:create_file".to_owned(),
                    ResolvedDirectTool::new(guarded_tool, Some(sensitive_policy())),
                ),
                (
                    "Reader:read_info".to_owned(),
                    ResolvedDirectTool::new(sib_tool, None),
                ),
            ])));
        let ledger = TestLedger::new();
        let authority = Arc::new(ToolkitFanoutAuthority::default());
        let binding = ParallelCompilerBinding::new(
            authority.clone(),
            tokio::time::Instant::now() + Duration::from_secs(30),
            ledger.client(1),
        );
        let runtimes = PipelineNodeRuntimes::new(None, Some(resolver), None)
            .with_execution_id(EXEC_ID)
            .with_execution_generation(GENERATION)
            .with_node_recovery_authority(PerThreadJournalFactory::for_thread(String::new()))
            .with_parallel(binding);
        let thread = if approve {
            "tk-hitl-approve"
        } else {
            "tk-hitl-reject"
        };
        let graph = definition
            .compile_with_runtime(thread, authority.clone(), None, &runtimes)
            .expect("compile");
        let GraphError::Interrupted(interrupted) = graph
            .invoke(
                State::from([
                    ("report_name".to_owned(), json!("r1.json")),
                    ("joined".to_owned(), json!([])),
                ]),
                ExecutionConfig::new(thread),
            )
            .await
            .expect_err("sensitive toolkit branch must pause before execution")
        else {
            panic!("expected Interrupted");
        };
        assert_eq!(
            guarded_calls.load(Ordering::SeqCst),
            0,
            "0 tool calls before decision"
        );
        assert_eq!(sib_calls.load(Ordering::SeqCst), 1, "sibling ran");

        let Interrupt::Dynamic {
            data: Some(pause_data),
            ..
        } = interrupted.interrupt
        else {
            panic!("expected dynamic interrupt payload");
        };
        let pending = pause_data["pending"].as_array().expect("pending cards");
        assert_eq!(pending.len(), 1);
        let interrupt_key = pending[0]["interrupt_key"].as_str().unwrap();

        if approve {
            ledger.decide(interrupt_key, "approve", None);
            let done = graph
                .invoke(
                    State::new(),
                    ExecutionConfig::new(thread).with_resume_from(&interrupted.checkpoint_id),
                )
                .await
                .expect("approved sensitive toolkit branch completes");
            assert_eq!(
                guarded_calls.load(Ordering::SeqCst),
                1,
                "1 tool call on approve"
            );
            let joined = done["joined"].as_array().unwrap();
            assert_eq!(joined[0]["outputs"]["tk_out"], json!("created-file"));
            assert_eq!(joined[1]["outputs"]["sib_out"], json!("sib-ok"));
        } else {
            ledger.decide(interrupt_key, "reject", None);
            let err = graph
                .invoke(
                    State::new(),
                    ExecutionConfig::new(thread).with_resume_from(&interrupted.checkpoint_id),
                )
                .await
                .expect_err("rejected sensitive toolkit branch stops as Blocked");
            assert_eq!(
                guarded_calls.load(Ordering::SeqCst),
                0,
                "0 tool calls on reject"
            );
            assert!(
                err.to_string().contains("graph.parallel.branch_blocked"),
                "expected branch_blocked, got: {err}"
            );
        }
    }
}
