//! Pipeline suites, LOCAL mode: `testdata/pipeline-suites` run in this process.
//!
//! The suites test the toolkits against the real systems behind them (Jira,
//! Confluence, GitHub, ADO, Postman, Xray, ...) by running user flows as
//! pipelines; the pipeline engine is tested on the way. The same YAML files
//! run in REMOTE mode against a running platform
//! (`scripts/pipeline-suites/run_remote.py`), which adds Main, the gateway and
//! the deployment to what is under test. See `scripts/pipeline-suites/README.md`.
//!
//! Local mode is the worker's own build: the stored-pipeline assembler, the
//! real toolkit families (credentials inline, egress open) and a real model
//! reached through a platform's `/llm/v1` with a PAT. No Main, no NATS, no
//! Postgres, no sandbox. A test whose YAML has a `code` node is not listed
//! here (it needs the sandbox): it runs in remote mode only.
//!
//! Opt-in, like `ELITEA_REPO_INGEST_LIVE_CLONE`: with `ELITEA_PIPELINE_SUITES`
//! unset the test returns at once, so `cargo test` stays offline.
//!
//! ```text
//! ELITEA_PIPELINE_SUITES=jira            # suites, comma-separated, or "all"
//! ELITEA_PIPELINE_SUITES_TESTS=JR01,JR03 # optional test ids
//! ELITEA_PIPELINE_SUITES_MODEL_URL=https://<platform>   # /llm/v1 origin
//! ELITEA_PIPELINE_SUITES_MODEL_TOKEN=<PAT>
//! ELITEA_PIPELINE_SUITES_MODEL_PROJECT=<project id>
//! ELITEA_PIPELINE_SUITES_MODEL=<model name>
//! ELITEA_PIPELINE_SUITES_ENV_FILE=<path>  # optional; toolkit credentials
//! ELITEA_PIPELINE_SUITES_REPORT=<path>    # optional; one-line summary appended
//! ELITEA_PIPELINE_SUITES_JUNIT=<path>     # optional; JUnit XML
//! cargo test --locked --lib pipeline_suites_local -- --nocapture
//! ```

use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::fmt::Write as _;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::time::{Duration, Instant};

use adk_rust::graph::MemoryCheckpointer;
use adk_rust::session::{InMemorySessionService, SessionService};
use chrono::Utc;
use regex::Regex;
use serde_json::{Map, Value, json};

use super::assembly_tests::ordinary_request;
use super::pipeline::PipelineNativeAgentAssembler;
use super::request::{AgentExecutionKind, AgentExecutionRequest, UserInput};
use super::runtime::{
    AuthorizedNativeAssembly, NativeAgentAssembler, NativeAgentCompletionSelector,
};
use super::session::AuthorizedNativeCommandBinding;
use crate::protocol::control::{test_runtime_context_authority, test_session_authority_for_claim};
use crate::protocol::node_event::encode_current_node_event_json;
use crate::state::postgres_session_tests::{IsolatedPostgres, install_schema};
use crate::state::{CheckpointLimits, SessionLimits, TestStateWriterLease};
use crate::toolkits::ToolAdmissionPolicy;
use crate::transport::input_content::content_fake::{
    ContextAnswer, ContextCall, ContextRoutes, Routes,
};
use crate::transport::model_facade::ModelFacade;
use crate::transport::openai_compatible_facade::forwarding_model_gateway_client;
use crate::transport::platform_client::PlatformClient;
use crate::transport::runtime_context::{RuntimeContextClient, RuntimeContextConfig};

const SUITES_VAR: &str = "ELITEA_PIPELINE_SUITES";
const PER_TEST_TIMEOUT: Duration = Duration::from_secs(300);

fn corpus() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("../../testdata/pipeline-suites")
}

// ── variables ───────────────────────────────────────────────────────────────

/// `${VAR}` / `${VAR:default}` over the suite's variables.
struct Vars {
    values: HashMap<String, String>,
    missing: BTreeSet<String>,
    pattern: Regex,
}

impl Vars {
    fn new(values: HashMap<String, String>) -> Self {
        Self {
            values,
            missing: BTreeSet::new(),
            pattern: Regex::new(r"\$\{([A-Za-z0-9_]+)(?::([^}]*))?\}").expect("variable pattern"),
        }
    }

    fn sub(&mut self, text: &str) -> String {
        let mut missing = Vec::new();
        let out = self
            .pattern
            .replace_all(text, |caps: &regex::Captures<'_>| {
                let name = &caps[1];
                match self.values.get(name).filter(|value| !value.is_empty()) {
                    Some(value) => value.clone(),
                    None => {
                        if let Some(default) = caps.get(2) {
                            default.as_str().to_owned()
                        } else {
                            missing.push(name.to_owned());
                            caps[0].to_owned()
                        }
                    }
                }
            })
            .into_owned();
        self.missing.extend(missing);
        out
    }

    /// A `toolkit_invoke` step's `save_to_env` defaults.
    fn save_defaults(&mut self, step: &Value) {
        for save in step
            .get("save_to_env")
            .and_then(Value::as_array)
            .into_iter()
            .flatten()
        {
            let key = save["key"].as_str().unwrap_or_default().to_owned();
            if let Some(default) = save.get("default").and_then(Value::as_str) {
                let default = self.sub(default);
                self.values.entry(key).or_insert(default);
            }
        }
    }

    fn deep(&mut self, value: &Value) -> Value {
        match value {
            Value::String(text) => Value::String(self.sub(text)),
            Value::Array(items) => Value::Array(items.iter().map(|item| self.deep(item)).collect()),
            Value::Object(map) => Value::Object(
                map.iter()
                    .map(|(key, item)| (key.clone(), self.deep(item)))
                    .collect(),
            ),
            other => other.clone(),
        }
    }
}

fn load_env_file(path: Option<&str>) -> HashMap<String, String> {
    let mut values = HashMap::new();
    let Some(path) = path.filter(|path| !path.is_empty()) else {
        return values;
    };
    let Ok(text) = std::fs::read_to_string(path) else {
        return values;
    };
    for line in text.lines() {
        let line = line.trim();
        if line.is_empty() || line.starts_with('#') {
            continue;
        }
        let Some((key, value)) = line.split_once('=') else {
            continue;
        };
        let key = key.trim().trim_start_matches("export ").trim();
        let mut value = value.trim();
        if value.len() >= 2
            && (value.starts_with('"') && value.ends_with('"')
                || value.starts_with('\'') && value.ends_with('\''))
        {
            value = &value[1..value.len() - 1];
        }
        values.insert(key.to_owned(), value.to_owned());
    }
    values
}

fn yaml_to_json(text: &str) -> Value {
    try_yaml_to_json(text).expect("suite YAML")
}

/// One test file as JSON, or why it is not valid YAML (the worker's parser
/// refuses what `PyYAML` let through, e.g. a duplicate mapping key).
fn try_yaml_to_json(text: &str) -> Result<Value, String> {
    let value: serde_yaml_ng::Value = crate::bounded_yaml::from_str_as_yaml_error(
        text,
        super::graph::compiler::PIPELINE_YAML_BUDGET,
    )
    .map_err(|error| error.to_string())?;
    serde_json::to_value(value).map_err(|error| error.to_string())
}

// ── suite setup: credentials and toolkits become inline settings ────────────

/// The settings of one toolkit as Main freezes them for a run: the toolkit's
/// own settings with each `*_configuration` reference replaced by the
/// credential's data.
struct LocalToolkit {
    toolkit_type: String,
    name: String,
    settings: Map<String, Value>,
}

struct LocalSuite {
    name: String,
    toolkits: Vec<LocalToolkit>,
    vars: Vars,
}

impl LocalSuite {
    fn load(name: &str, env: &HashMap<String, String>) -> Result<Self, String> {
        let dir = corpus().join("suites").join(name);
        let manifest = std::fs::read_to_string(dir.join("pipeline.yaml"))
            .map_err(|error| format!("suite {name}: {error}"))?;
        let manifest = yaml_to_json(&manifest);
        let mut vars = Vars::new(env.clone());
        vars.values
            .entry("TIMESTAMP".to_owned())
            .or_insert_with(|| Utc::now().format("%Y%m%d%H%M%S").to_string());
        if let Some(mapping) = manifest.get("env_mapping").and_then(Value::as_object) {
            for (key, value) in mapping {
                let mut probe = Vars::new(vars.values.clone());
                let resolved = probe.sub(value.as_str().unwrap_or_default());
                if probe.missing.is_empty() && !resolved.is_empty() {
                    vars.values.entry(key.clone()).or_insert(resolved);
                }
            }
        }
        let mut credentials: HashMap<String, Map<String, Value>> = HashMap::new();
        let mut toolkits = Vec::new();
        for step in manifest
            .get("setup")
            .and_then(Value::as_array)
            .into_iter()
            .flatten()
        {
            if step.get("enabled") == Some(&Value::Bool(false)) {
                continue;
            }
            let config = vars.deep(step.get("config").unwrap_or(&Value::Null));
            match step.get("type").and_then(Value::as_str) {
                Some("configuration") => {
                    let title = config["elitea_title"]
                        .as_str()
                        .unwrap_or_default()
                        .to_owned();
                    let data = config
                        .get("data")
                        .and_then(Value::as_object)
                        .map(|data| {
                            data.iter()
                                .filter(|(_, value)| {
                                    !matches!(value, Value::Null) && value.as_str() != Some("")
                                })
                                .map(|(key, value)| (key.clone(), value.clone()))
                                .collect()
                        })
                        .unwrap_or_default();
                    credentials.insert(title, data);
                }
                Some("toolkit") => {
                    let toolkit = local_toolkit(&config, &credentials, &mut vars)?;
                    vars.values
                        .insert(format!("{}_ID", toolkit_var_prefix(step)), "1".to_owned());
                    for save in step
                        .get("save_to_env")
                        .and_then(Value::as_array)
                        .into_iter()
                        .flatten()
                    {
                        let key = save["key"].as_str().unwrap_or_default();
                        match save["value"].as_str() {
                            Some("$.name") => {
                                vars.values.insert(key.to_owned(), toolkit.name.clone());
                            }
                            Some("$.id") => {
                                vars.values
                                    .insert(key.to_owned(), toolkits.len().to_string());
                            }
                            _ => {}
                        }
                    }
                    toolkits.push(toolkit);
                }
                // `toolkit_invoke` steps look up fixtures (an issue key, a
                // file) through the platform; local mode uses their defaults.
                Some("toolkit_invoke") => vars.save_defaults(step),
                other => return Err(format!("suite {name}: unsupported setup step {other:?}")),
            }
        }
        if let Some(subs) = manifest
            .pointer("/execution/substitutions")
            .and_then(Value::as_object)
        {
            for (key, value) in subs {
                let resolved = vars.sub(value.as_str().unwrap_or_default());
                vars.values.insert(key.clone(), resolved);
            }
        }
        Ok(Self {
            name: name.to_owned(),
            toolkits,
            vars,
        })
    }
}

fn toolkit_var_prefix(step: &Value) -> String {
    step.get("save_to_env")
        .and_then(Value::as_array)
        .and_then(|saves| saves.first())
        .and_then(|save| save["key"].as_str())
        .map_or_else(String::new, |key| key.trim_end_matches("_ID").to_owned())
}

fn local_toolkit(
    config: &Value,
    credentials: &HashMap<String, Map<String, Value>>,
    vars: &mut Vars,
) -> Result<LocalToolkit, String> {
    let toolkit_type = config["toolkit_type"]
        .as_str()
        .unwrap_or_default()
        .to_owned();
    let file = config["config_file"].as_str().unwrap_or_default();
    let file = Path::new(file)
        .file_name()
        .map(|name| corpus().join("configs").join(name));
    let mut settings = file
        .and_then(|path| std::fs::read_to_string(path).ok())
        .map(|text| serde_json::from_str::<Value>(&text).expect("toolkit settings JSON"))
        .map(|value| vars.deep(&value))
        .and_then(|value| value.as_object().cloned())
        .unwrap_or_default();
    for (key, value) in config
        .get("overrides")
        .and_then(Value::as_object)
        .into_iter()
        .flatten()
    {
        let key = if toolkit_type == "confluence" && key == "space_key" {
            "space"
        } else {
            key.as_str()
        };
        if key == "cloud" || key == "active_branch_override" {
            continue;
        }
        if value.is_null() {
            settings.remove(key);
        } else {
            settings.insert(key.to_owned(), value.clone());
        }
    }
    // Main resolves each credential reference into its data at freeze time.
    for (key, value) in &mut settings {
        if !key.ends_with("_configuration") {
            continue;
        }
        let Some(title) = value.get("elitea_title").and_then(Value::as_str) else {
            continue;
        };
        let data = credentials
            .get(title)
            .ok_or_else(|| format!("toolkit setting {key}: credential {title:?} is not set up"))?;
        *value = Value::Object(data.clone());
    }
    Ok(LocalToolkit {
        toolkit_type,
        name: config["toolkit_name"]
            .as_str()
            .unwrap_or_default()
            .to_owned(),
        settings,
    })
}

// ── one test ────────────────────────────────────────────────────────────────

struct TestCase {
    id: String,
    name: String,
    instructions: Value,
}

struct Outcome {
    id: String,
    name: String,
    passed: bool,
    reason: String,
    seconds: f64,
}

fn test_id(name: &str, path: &Path) -> String {
    Regex::new(r"^\s*([A-Za-z]+\d+[A-Za-z0-9]*)\b")
        .expect("id pattern")
        .captures(name)
        .map_or_else(
            || {
                path.file_stem()
                    .unwrap_or_default()
                    .to_string_lossy()
                    .into_owned()
            },
            |caps| caps[1].to_owned(),
        )
}

fn has_code_node(document: &Value) -> bool {
    document["nodes"]
        .as_array()
        .is_some_and(|nodes| nodes.iter().any(|node| node["type"] == "code"))
}

fn collect_tests(
    suite: &mut LocalSuite,
    wanted: &BTreeSet<String>,
) -> (Vec<TestCase>, Vec<String>, Vec<Outcome>) {
    let dir = corpus().join("suites").join(&suite.name).join("tests");
    let mut files = std::fs::read_dir(&dir)
        .map(|entries| {
            entries
                .filter_map(Result::ok)
                .map(|entry| entry.path())
                .filter(|path| path.extension().is_some_and(|ext| ext == "yaml"))
                .collect::<Vec<_>>()
        })
        .unwrap_or_default();
    files.sort();
    let mut tests = Vec::new();
    let mut remote_only = Vec::new();
    let mut invalid = Vec::new();
    for path in files {
        let raw = std::fs::read_to_string(&path).expect("test YAML");
        let text = suite.vars.sub(&raw);
        let mut document = match try_yaml_to_json(&text) {
            Ok(document) => document,
            Err(error) => {
                let id = test_id("", &path);
                if wanted.is_empty() || wanted.contains(&id.to_ascii_uppercase()) {
                    invalid.push(Outcome {
                        id,
                        name: path.display().to_string(),
                        passed: false,
                        reason: format!("invalid test YAML: {error}"),
                        seconds: 0.0,
                    });
                }
                continue;
            }
        };
        let name = document["name"].as_str().unwrap_or_default().to_owned();
        let id = test_id(&name, &path);
        if !wanted.is_empty() && !wanted.contains(&id.to_ascii_uppercase()) {
            continue;
        }
        if has_code_node(&document) {
            remote_only.push(id);
            continue;
        }
        if let Some(map) = document.as_object_mut() {
            for key in ["name", "description", "toolkits"] {
                map.remove(key);
            }
        }
        tests.push(TestCase {
            id,
            name,
            instructions: document,
        });
    }
    (tests, remote_only, invalid)
}

/// The frozen execution request Main sends for this stored pipeline.
fn pipeline_request(
    suite: &LocalSuite,
    case: &TestCase,
    model: &ModelTarget,
) -> AgentExecutionRequest {
    let instructions =
        serde_yaml_ng::to_string(&case.instructions).expect("pipeline YAML for the request");
    let tools = suite
        .toolkits
        .iter()
        .enumerate()
        .map(|(index, toolkit)| {
            // Contract 2.0: every object id is a GUID.
            json!({
                "id": format!("00000000-0000-4000-8000-{:012}", index + 1),
                "type": toolkit.toolkit_type,
                "name": toolkit.name,
                "toolkit_name": toolkit.name,
                "settings": toolkit.settings,
            })
        })
        .collect::<Vec<_>>();
    let mut request = ordinary_request(AgentExecutionKind::Application);
    request.payload.user_input = UserInput::Text("run".to_owned());
    let version = request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture");
    version.insert("agent_type".to_owned(), json!("pipeline"));
    version.insert("instructions".to_owned(), json!(instructions));
    version.insert("tools".to_owned(), json!(tools));
    version.insert(
        "llm_settings".to_owned(),
        json!({
            "model_name": model.model,
            "model_project_id": "00000000-0000-0000-0000-000000000017",
            "max_tokens": 4096,
            "temperature": 0.1,
            "reasoning_effort": null,
            "openai_compatible": true
        }),
    );
    request
}

/// The platform's `/llm/v1`, reached with a PAT.
struct ModelTarget {
    origin: String,
    token: String,
    project: String,
    model: String,
}

impl ModelTarget {
    fn from_env() -> Result<Self, String> {
        let get = |key: &str| {
            std::env::var(key)
                .ok()
                .filter(|value| !value.is_empty())
                .ok_or_else(|| format!("{key} is not set"))
        };
        Ok(Self {
            origin: get("ELITEA_PIPELINE_SUITES_MODEL_URL")?,
            token: get("ELITEA_PIPELINE_SUITES_MODEL_TOKEN")?,
            project: get("ELITEA_PIPELINE_SUITES_MODEL_PROJECT")?,
            model: get("ELITEA_PIPELINE_SUITES_MODEL")?,
        })
    }
}

/// Main's runtime-context answers for one run: only the model credential is
/// asked for in local mode, and the forwarding gateway replaces it.
struct LocalContext;

#[tonic::async_trait]
impl ContextRoutes for LocalContext {
    async fn answer(&self, call: ContextCall) -> Result<ContextAnswer, tonic::Status> {
        if call.route == "elitea-client-token" {
            return Ok(ContextAnswer::from(&json!({
                "schema_version": "elitea.runtime.elitea-client-token.v1",
                "project_id": "00000000-0000-0000-0000-000000000017",
                "token": "local-mode-unused"
            })));
        }
        Err(tonic::Status::unimplemented(format!(
            "local mode has no platform route {}",
            call.route
        )))
    }
}

/// The run's state. A write tool (`create_issue`, `delete_file`, ...) is
/// dispatched only under the effect journal, which lives in PostgreSQL as in
/// production; with no database the run is in memory and only read-only
/// tools can run.
enum LocalState {
    Memory,
    Postgres(Box<IsolatedPostgres>),
}

impl LocalState {
    async fn open() -> Self {
        let Ok(url) = crate::test_pg::database_url_var("ELITEA_TEST_DATABASE_URL") else {
            return Self::Memory;
        };
        let db = IsolatedPostgres::create(&url).await;
        // The session and checkpoint tables, in the deployment's order.
        install_schema(&db.pool).await;
        Self::Postgres(Box::new(db))
    }
}

/// The artifact store the attachment and image tools borrow: elitea-main's
/// object service is not part of local mode, so an in-process fake serves it
/// (as the Office host tests do). Created once per run.
fn office_runtime() -> Arc<crate::transport::office_host::OfficeRuntime> {
    static STORE: std::sync::OnceLock<Arc<crate::transport::office_host_tests::ObjectApi>> =
        std::sync::OnceLock::new();
    let store = STORE.get_or_init(crate::transport::office_host_tests::ObjectApi::new);
    Arc::new(store.runtime())
}

fn assembler(model: &ModelTarget, state: &LocalState) -> PipelineNativeAgentAssembler {
    let runtime = RuntimeContextClient::with_rpc(
        Routes(LocalContext),
        RuntimeContextConfig {
            origin: "https://content.internal".to_owned(),
            deadline: Duration::from_secs(10),
            max_response_bytes: 32 * 1_024,
            max_application_response_bytes: 1_024 * 1_024,
            max_attachment_response_bytes: 1_024 * 1_024,
            max_artifact_response_bytes: 2 * 1_024 * 1_024,
        },
    )
    .expect("local runtime context");
    let gateway = forwarding_model_gateway_client(&model.origin, &model.token, &model.project)
        .expect("forwarding model gateway");
    let platform = Arc::new(PlatformClient::new(Arc::new(runtime)));
    let model_facade = Arc::new(ModelFacade::from_gateway(gateway));
    let assembler = match state {
        LocalState::Memory => {
            let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
            PipelineNativeAgentAssembler::with_state(sessions, Arc::new(MemoryCheckpointer::new()))
                .with_runtime_clients(platform, model_facade)
        }
        LocalState::Postgres(db) => PipelineNativeAgentAssembler::postgres(
            db.pool.clone(),
            SessionLimits::default(),
            CheckpointLimits::default(),
            Arc::new(
                ToolAdmissionPolicy::from_runtime_config(&Map::new()).expect("open tool policy"),
            ),
            platform,
            model_facade,
        ),
    };
    assembler.with_office_runtime(Some(office_runtime()))
}

async fn run_case(
    suite: &LocalSuite,
    case: &TestCase,
    model: &ModelTarget,
    state: &LocalState,
    ordinal: u8,
) -> Outcome {
    let started = Instant::now();
    let request = pipeline_request(suite, case, model);
    let result = tokio::time::timeout(PER_TEST_TIMEOUT, async {
        let execution_id = format!("local-suite-{ordinal}");
        let authorized = match state {
            LocalState::Memory => AuthorizedNativeAssembly::new(
                &request,
                test_runtime_context_authority(),
                AuthorizedNativeCommandBinding::fixture(),
            ),
            LocalState::Postgres(_) => AuthorizedNativeAssembly::from_authorized(
                &request,
                test_runtime_context_authority(),
                test_session_authority_for_claim(&execution_id, 3, 1),
                Arc::new(TestStateWriterLease::current()),
                AuthorizedNativeCommandBinding::fixture_for_execution(&execution_id),
            ),
        };
        let mut invocation = assembler(model, state)
            .assemble(authorized)
            .await
            .map_err(|error| format!("{}: {error}", error.code().as_str()))?;
        invocation
            .project_start(Utc::now())
            .map_err(|error| format!("start: {error}"))?;
        let (mut run, mut projector, completion) = invocation
            .start()
            .map_err(|error| format!("start: {error}"))?;
        let mut events = Vec::new();
        while let Some(event) = run.next_event().await.map_err(|error| {
            format!(
                "event: {error} [{}] {}",
                error.upstream_code().unwrap_or("-"),
                error
                    .failure_message()
                    .or_else(|| error.upstream_message_for_tests().map(str::to_owned))
                    .unwrap_or_default()
            )
        })? {
            for projected in projector
                .project(&event)
                .map_err(|error| format!("projection: {error}"))?
            {
                events.push(browser_event(&projected));
            }
        }
        let completed = completion
            .select()
            .await
            .map_err(|error| format!("completion: {error}"))?;
        for projected in projector
            .finish_after_eos(completed, Utc::now())
            .map_err(|error| format!("finish: {error}"))?
        {
            events.push(browser_event(&projected));
        }
        Ok::<Vec<Value>, String>(events)
    })
    .await;
    let (passed, reason) = match result {
        Err(_) => (
            false,
            format!("no result within {}s", PER_TEST_TIMEOUT.as_secs()),
        ),
        Ok(Err(reason)) => (false, reason),
        Ok(Ok(events)) => verdict(&events),
    };
    Outcome {
        id: case.id.clone(),
        name: case.name.clone(),
        passed,
        reason,
        seconds: started.elapsed().as_secs_f64(),
    }
}

fn browser_event(event: &crate::protocol::elitea::runtime::v1::NodeEventV1) -> Value {
    serde_json::from_slice(&encode_current_node_event_json(event).expect("projected event"))
        .expect("projected event JSON")
}

/// PASS only when the pipeline's final result says `test_passed: true` (the
/// rule of the SDK runner and of the remote runner).
fn verdict(events: &[Value]) -> (bool, String) {
    let terminal = events.iter().rev().find(|event| {
        matches!(
            event["type"].as_str(),
            Some(
                "pipeline_finish"
                    | "execution.failed"
                    | "agent_node_recovery_required"
                    | "agent_hitl_interrupt"
            )
        )
    });
    let Some(terminal) = terminal else {
        return (false, "no terminal event".to_owned());
    };
    if terminal["type"] != "pipeline_finish" {
        let message = terminal["safe_message"]
            .as_str()
            .or_else(|| terminal["content"].as_str())
            .unwrap_or_default();
        return (
            false,
            format!(
                "{}: {message}",
                terminal["type"].as_str().unwrap_or_default()
            ),
        );
    }
    match find_test_passed(&terminal["content"], 0) {
        Some(true) => (true, String::new()),
        Some(false) => {
            let why = find_text(
                &terminal["content"],
                &["explanation", "error", "summary"],
                0,
            )
            .map(|text| format!(": {}", text.chars().take(300).collect::<String>()))
            .unwrap_or_default();
            (false, format!("test_passed=false{why}"))
        }
        None => (false, "no test_passed in the final result".to_owned()),
    }
}

fn find_test_passed(value: &Value, depth: usize) -> Option<bool> {
    if depth > 6 {
        return None;
    }
    match value {
        Value::Object(map) => map.get("test_passed").and_then(Value::as_bool).or_else(|| {
            map.values()
                .find_map(|item| find_test_passed(item, depth + 1))
        }),
        Value::Array(items) => items
            .iter()
            .find_map(|item| find_test_passed(item, depth + 1)),
        Value::String(text) if text.contains("test_passed") => {
            let trimmed = text.trim();
            let inner = trimmed
                .strip_prefix("```json")
                .or_else(|| trimmed.strip_prefix("```"))
                .and_then(|rest| rest.strip_suffix("```"))
                .unwrap_or(trimmed)
                .trim();
            let start = inner.find('{')?;
            let end = inner.rfind('}')?;
            serde_json::from_str::<Value>(&inner[start..=end])
                .ok()
                .and_then(|parsed| find_test_passed(&parsed, depth + 1))
        }
        _ => None,
    }
}

/// The validator's own words for a failed check, wherever the result nests
/// them (as an object or as JSON text).
fn find_text(value: &Value, keys: &[&str], depth: usize) -> Option<String> {
    if depth > 6 {
        return None;
    }
    match value {
        Value::Object(map) => keys
            .iter()
            .find_map(|key| {
                map.get(*key)
                    .and_then(Value::as_str)
                    .filter(|text| !text.is_empty())
            })
            .map(str::to_owned)
            .or_else(|| {
                map.values()
                    .find_map(|item| find_text(item, keys, depth + 1))
            }),
        Value::Array(items) => items
            .iter()
            .find_map(|item| find_text(item, keys, depth + 1)),
        Value::String(text) if text.contains("test_passed") => {
            let start = text.find('{')?;
            let end = text.rfind('}')?;
            serde_json::from_str::<Value>(&text[start..=end])
                .ok()
                .and_then(|parsed| find_text(&parsed, keys, depth + 1))
        }
        _ => None,
    }
}

// ── reporting ───────────────────────────────────────────────────────────────

fn report_line(suite: &str, outcomes: &[Outcome], remote_only: &[String]) -> String {
    let passed = outcomes.iter().filter(|outcome| outcome.passed).count();
    let failed = outcomes
        .iter()
        .filter(|outcome| !outcome.passed)
        .map(|outcome| outcome.id.as_str())
        .collect::<Vec<_>>();
    let mut line = format!(
        "{} | {suite} (local) | passed={passed} failed={} total={}",
        Utc::now().format("%Y-%m-%d %H:%M"),
        failed.len(),
        outcomes.len()
    );
    if !failed.is_empty() {
        let _ = write!(line, " | failed: {}", failed.join(","));
    }
    if !remote_only.is_empty() {
        let _ = write!(line, " | remote only (code node): {}", remote_only.len());
    }
    line
}

fn xml_escape(text: &str) -> String {
    text.replace('&', "&amp;")
        .replace('<', "&lt;")
        .replace('>', "&gt;")
        .replace('"', "&quot;")
}

fn junit(results: &BTreeMap<String, Vec<Outcome>>) -> String {
    let mut xml = String::from("<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<testsuites>\n");
    for (suite, outcomes) in results {
        let failures = outcomes.iter().filter(|outcome| !outcome.passed).count();
        let _ = writeln!(
            xml,
            "  <testsuite name=\"pipeline-suites-local.{suite}\" tests=\"{}\" failures=\"{failures}\">",
            outcomes.len()
        );
        for outcome in outcomes {
            let _ = write!(
                xml,
                "    <testcase classname=\"pipeline-suites-local.{suite}\" name=\"{}\" time=\"{:.1}\"",
                xml_escape(&format!("{} {}", outcome.id, outcome.name)),
                outcome.seconds
            );
            if outcome.passed {
                xml.push_str("/>\n");
            } else {
                let reason = xml_escape(&outcome.reason);
                let _ = writeln!(
                    xml,
                    "><failure message=\"{reason}\">{reason}</failure></testcase>"
                );
            }
        }
        xml.push_str("  </testsuite>\n");
    }
    xml.push_str("</testsuites>\n");
    xml
}

fn append(path: &str, text: &str) {
    use std::io::Write as _;
    if let Some(parent) = Path::new(path).parent() {
        let _ = std::fs::create_dir_all(parent);
    }
    let mut file = std::fs::OpenOptions::new()
        .create(true)
        .append(true)
        .open(path)
        .expect("report file");
    writeln!(file, "{text}").expect("report line");
}

// ── the entry point ─────────────────────────────────────────────────────────

fn wanted_suites(value: &str) -> Vec<String> {
    let all = std::fs::read_dir(corpus().join("suites"))
        .map(|entries| {
            let mut names = entries
                .filter_map(Result::ok)
                .filter(|entry| entry.path().join("pipeline.yaml").is_file())
                .map(|entry| entry.file_name().to_string_lossy().into_owned())
                .collect::<Vec<_>>();
            names.sort();
            names
        })
        .unwrap_or_default();
    if value.trim() == "all" {
        return all;
    }
    value
        .split(',')
        .map(str::trim)
        .filter(|name| !name.is_empty())
        .map(str::to_owned)
        .collect()
}

/// Toolkit credentials: the env file, then the process environment (the
/// runner's own `ELITEA_*` settings are not suite variables).
fn suite_env() -> HashMap<String, String> {
    let mut env = load_env_file(
        std::env::var("ELITEA_PIPELINE_SUITES_ENV_FILE")
            .ok()
            .as_deref(),
    );
    for (key, value) in std::env::vars() {
        if !key.starts_with("ELITEA_") && !value.is_empty() {
            env.insert(key, value);
        }
    }
    env
}

fn wanted_tests() -> BTreeSet<String> {
    std::env::var("ELITEA_PIPELINE_SUITES_TESTS")
        .unwrap_or_default()
        .split(',')
        .map(|id| id.trim().to_ascii_uppercase())
        .filter(|id| !id.is_empty())
        .collect()
}

type PreparedSuite = (LocalSuite, (Vec<TestCase>, Vec<String>, Vec<Outcome>));

/// A suite ready to run, or the one failed outcome of its setup: a suite that
/// cannot be set up fails as a whole and the next one still runs. Setup
/// variables must resolve; an unknown `${name}` inside a test is left as
/// text, as remote mode does (ADO07 asks the model to fill it).
fn prepare_suite(
    suite_name: &str,
    env: &HashMap<String, String>,
    wanted: &BTreeSet<String>,
) -> Result<PreparedSuite, Outcome> {
    LocalSuite::load(suite_name, env)
        .and_then(|mut suite| {
            let missing = std::mem::take(&mut suite.vars.missing);
            if missing.is_empty() {
                let collected = collect_tests(&mut suite, wanted);
                Ok((suite, collected))
            } else {
                Err(format!(
                    "setup variables without a value or default: {}",
                    missing.into_iter().collect::<Vec<_>>().join(", ")
                ))
            }
        })
        .map_err(|reason| {
            println!("FAIL {suite_name} setup - {reason}");
            Outcome {
                id: "SETUP".to_owned(),
                name: format!("{suite_name} setup"),
                passed: false,
                reason,
                seconds: 0.0,
            }
        })
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn pipeline_suites_local() {
    let Ok(selection) = std::env::var(SUITES_VAR) else {
        return;
    };
    // Opt-in worker logs (e.g. `warn` or `elitea=debug`): the public error
    // code alone does not say why a node failed.
    if let Ok(filter) = std::env::var("ELITEA_PIPELINE_SUITES_LOG") {
        let _ = tracing_subscriber::fmt()
            .with_env_filter(tracing_subscriber::EnvFilter::new(filter))
            .with_test_writer()
            .try_init();
    }
    let model = ModelTarget::from_env().unwrap_or_else(|error| panic!("{error}"));
    let env = suite_env();
    let wanted = wanted_tests();
    let state = LocalState::open().await;
    println!(
        "state: {}",
        match state {
            LocalState::Memory =>
                "in memory (ELITEA_TEST_DATABASE_URL unset: write tools cannot run)",
            LocalState::Postgres(_) => "PostgreSQL (effect journal as in production)",
        }
    );
    let mut ordinal: u8 = 0;
    let mut results = BTreeMap::new();
    let mut failed_total = 0;
    for suite_name in wanted_suites(&selection) {
        // A suite that cannot be set up fails as a whole; the next one still runs.
        // Setup variables must resolve; an unknown `${name}` inside a test is
        // left as text, as remote mode does (ADO07 asks the model to fill it).
        let (suite, (tests, remote_only, invalid)) = match prepare_suite(&suite_name, &env, &wanted)
        {
            Ok(ready) => ready,
            Err(outcome) => {
                let line = report_line(&suite_name, std::slice::from_ref(&outcome), &[]);
                println!("{line}");
                if let Ok(path) = std::env::var("ELITEA_PIPELINE_SUITES_REPORT") {
                    append(&path, &line);
                }
                failed_total += 1;
                results.insert(suite_name, vec![outcome]);
                continue;
            }
        };
        println!(
            "suite {suite_name}: {} tests in local mode, {} remote only (code node)",
            tests.len(),
            remote_only.len()
        );
        for outcome in &invalid {
            println!("FAIL {} - {}", outcome.id, outcome.reason);
        }
        let mut outcomes = invalid;
        for case in &tests {
            ordinal = ordinal.wrapping_add(1);
            let outcome = run_case(&suite, case, &model, &state, ordinal).await;
            println!(
                "{} {} ({:.1}s){}",
                if outcome.passed { "PASS" } else { "FAIL" },
                outcome.id,
                outcome.seconds,
                if outcome.reason.is_empty() {
                    String::new()
                } else {
                    format!(" - {}", outcome.reason)
                }
            );
            outcomes.push(outcome);
        }
        let line = report_line(&suite_name, &outcomes, &remote_only);
        println!("{line}");
        if let Ok(path) = std::env::var("ELITEA_PIPELINE_SUITES_REPORT") {
            append(&path, &line);
        }
        failed_total += outcomes.iter().filter(|outcome| !outcome.passed).count();
        results.insert(suite_name, outcomes);
    }
    if let Ok(path) = std::env::var("ELITEA_PIPELINE_SUITES_JUNIT") {
        std::fs::write(&path, junit(&results)).expect("junit file");
    }
    assert_eq!(
        failed_total, 0,
        "{failed_total} pipeline suite test(s) failed in local mode"
    );
}
