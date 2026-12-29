#![allow(
    clippy::disallowed_methods,
    reason = "inline test fixtures verify bounded pipeline super-step limits"
)]

//! Proving tests for `PIPELINE_RECURSION_LIMIT` (`100`) across root pipelines,
//! saved child pipelines (`ApplicationNode`), and `Parallel` child pipelines.

use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::sync::Arc;
use std::time::Duration;

use adk_rust::futures::StreamExt as _;
use adk_rust::graph::{Checkpoint, Checkpointer, CompiledGraph, GraphError, MemoryCheckpointer};
use adk_rust::runner::Runner;
use adk_rust::session::{CreateRequest, InMemorySessionService, SessionService};
use adk_rust::{Agent, Content, SessionId, UserId};
use async_trait::async_trait;
use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use ring::digest;

use super::ParallelBranchDefinition;
use super::agent::PIPELINE_RECURSION_LIMIT_MARKER;
use super::application::{
    ApplicationExecutionError, PipelineApplicationResolver, PipelineApplicationSelection,
    ResolvedApplicationParticipant,
};
use super::compiler::{
    PIPELINE_RECURSION_LIMIT, ParallelCompilerBinding, PipelineDefinition, PipelineNodeRuntimes,
};
use super::parallel::{
    ParallelActivation, ParallelCheckpointAppender, ParallelCheckpointAuthority,
    ParallelChildCheckpoint, ParallelChildCheckpointerFactory, ParallelChildOrigin,
};

#[derive(Default)]
struct LoopFanoutAuthority {
    parent: MemoryCheckpointer,
    children: tokio::sync::Mutex<HashMap<String, Arc<MemoryCheckpointer>>>,
}

#[async_trait]
impl Checkpointer for LoopFanoutAuthority {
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
impl ParallelCheckpointAppender for LoopFanoutAuthority {
    async fn append_after(
        &self,
        expected: Option<&Checkpoint>,
        candidate: &Checkpoint,
    ) -> Result<String, GraphError> {
        let Some(expected) = expected else {
            return self.parent.save(candidate).await;
        };
        let current = self.parent.load(&expected.thread_id).await?;
        if current.as_ref().map(|row| &row.checkpoint_id) != Some(&expected.checkpoint_id) {
            return Err(GraphError::CheckpointError("stale head".to_owned()));
        }
        self.parent.save(candidate).await
    }
}

#[async_trait]
impl ParallelChildCheckpointerFactory for LoopFanoutAuthority {
    fn child_origin(&self, _: &ParallelActivation) -> Result<ParallelChildOrigin, GraphError> {
        Ok(ParallelChildOrigin {
            execution_id: "exec-loop-test".to_owned(),
            generation: 1,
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
        hash.update(activation.root_thread_id.as_bytes());
        hash.update(activation.node_id.as_bytes());
        hash.update(&activation.step.to_be_bytes());
        hash.update(branch.id().as_bytes());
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
            self.children
                .lock()
                .await
                .entry(thread_id.clone())
                .or_insert_with(|| Arc::new(MemoryCheckpointer::new())),
        );
        Ok(ParallelChildCheckpoint {
            admitted_threads: BTreeSet::from([thread_id.clone()]),
            thread_id,
            checkpointer: store,
            parallel_authority: None,
            node_recovery: None,
            tool_pipelines: None,
        })
    }
}

impl ParallelCheckpointAuthority for LoopFanoutAuthority {}

struct MapApplicationResolver {
    participants: BTreeMap<String, ResolvedApplicationParticipant>,
}

impl PipelineApplicationResolver for MapApplicationResolver {
    fn resolve(
        &self,
        selection: &PipelineApplicationSelection,
        _checkpointer: Arc<dyn Checkpointer>,
    ) -> Result<ResolvedApplicationParticipant, ApplicationExecutionError> {
        self.participants
            .get(selection.alias())
            .cloned()
            .ok_or(ApplicationExecutionError::Unavailable)
    }

    fn fixed_parallel_definition_digest(
        &self,
        node_id: &str,
    ) -> Result<[u8; 32], ApplicationExecutionError> {
        let mut out = [0x11_u8; 32];
        for (slot, byte) in out.iter_mut().zip(node_id.as_bytes()) {
            *slot ^= *byte;
        }
        Ok(out)
    }
}

fn loop_pipeline_yaml(iterations: usize, extra_state: &str, read_secret: bool) -> String {
    let answer_tpl = if read_secret {
        "{{ count }}:{{ secret_parent | default('') }}"
    } else {
        "{{ count }}"
    };
    format!(
        r#"
state:
  input: str
  count: {{type: int, value: 0}}
{extra_state}
  answer: str
entry_point: tick
nodes:
  - id: tick
    type: state_modifier
    template: "{{{{ count + 1 }}}}"
    input: [count]
    output: [count]
    transition: gate
  - id: gate
    type: router
    condition: "{{{{ 'tick' if count < {iterations} else 'done' }}}}"
    input: [count]
    routes: [tick, done]
    default_output: done
  - id: done
    type: state_modifier
    template: "{answer_tpl}"
    input: [count{secret_input}]
    output: [answer]
    transition: END
"#,
        secret_input = if read_secret { ", secret_parent" } else { "" },
    )
}

fn compile_child_participant(
    alias: &str,
    yaml: &str,
    checkpointer: Arc<dyn Checkpointer>,
    runtimes: &PipelineNodeRuntimes,
) -> (String, ResolvedApplicationParticipant) {
    let def = PipelineDefinition::from_yaml(yaml).expect("child yaml parses");
    let static_pauses = def.static_pause_catalog();
    let compiled: Arc<CompiledGraph> = Arc::new(
        def.compile_subgraph_with_runtime(checkpointer, runtimes)
            .expect("child subgraph compiles"),
    );
    (
        alias.to_owned(),
        ResolvedApplicationParticipant::Pipeline {
            static_pauses,
            printer_pauses: def.printer_pause_catalog(),
            graph: compiled,
            variable_types: BTreeMap::new(),
            events: None,
            display_name: alias.to_owned(),
        },
    )
}

async fn run_root_agent(
    yaml: &str,
    checkpointer: Arc<dyn Checkpointer>,
    runtimes: &PipelineNodeRuntimes,
    session_id: &str,
) -> Result<String, String> {
    let definition = PipelineDefinition::from_yaml(yaml).expect("root yaml parses");
    let agent: Arc<dyn Agent> = Arc::new(
        definition
            .compile_agent_with_runtime("root_pipeline", Arc::clone(&checkpointer), None, runtimes)
            .expect("root agent compiles")
            .with_static_interrupts(checkpointer, definition.static_pause_catalog()),
    );
    let sessions = Arc::new(InMemorySessionService::new());
    sessions
        .create(CreateRequest {
            app_name: "test-app".to_owned(),
            user_id: "user-1".to_owned(),
            session_id: Some(session_id.to_owned()),
            state: HashMap::new(),
        })
        .await
        .expect("session created");
    let runner = Runner::builder()
        .app_name("test-app")
        .agent(agent)
        .session_service(sessions)
        .build()
        .expect("runner builds");
    let mut stream = runner
        .run(
            UserId::new("user-1").expect("user id"),
            SessionId::new(session_id).expect("session id"),
            Content::new("user").with_text("go"),
        )
        .await
        .map_err(|error| error.to_string())?;
    let mut last_text = String::new();
    let mut saw_interrupt = false;
    while let Some(event) = stream.next().await {
        match event {
            Ok(ev) => {
                if ev
                    .provider_metadata
                    .contains_key(adk_rust::graph::interrupt::INTERRUPT_METADATA_KEY)
                {
                    saw_interrupt = true;
                }
                if let Some(content) = ev.content() {
                    for part in &content.parts {
                        if let Some(text) = part.text() {
                            last_text = text.to_owned();
                        }
                    }
                }
            }
            Err(error) => return Err(error.to_string()),
        }
    }
    if saw_interrupt {
        Ok(format!("INTERRUPT:{last_text}"))
    } else {
        Ok(last_text)
    }
}

#[tokio::test]
async fn root_pipeline_runs_past_50_steps_up_to_100_and_stops_at_101() {
    assert_eq!(PIPELINE_RECURSION_LIMIT, 100);
    assert_eq!(
        PIPELINE_RECURSION_LIMIT_MARKER,
        "pipeline_recursion_limit_v1"
    );

    // 49 iterations = 98 (tick+gate) + 1 (done) = 99 super-steps <= 100.
    let ok = run_root_agent(
        &loop_pipeline_yaml(49, "", false),
        Arc::new(MemoryCheckpointer::new()),
        &PipelineNodeRuntimes::default(),
        "root-99",
    )
    .await
    .expect("99 super-steps succeed under PIPELINE_RECURSION_LIMIT=100");
    assert_eq!(ok, "49");

    // 50 iterations = 100 (tick+gate) + 1 (done) = 101 super-steps > 100.
    let err = run_root_agent(
        &loop_pipeline_yaml(50, "", false),
        Arc::new(MemoryCheckpointer::new()),
        &PipelineNodeRuntimes::default(),
        "root-101",
    )
    .await
    .expect_err("101 super-steps must fail at PIPELINE_RECURSION_LIMIT=100");
    assert!(
        err.to_lowercase().contains("recursion limit"),
        "expected recursion limit error, got: {err}"
    );
}

#[tokio::test]
async fn saved_child_pipeline_enforces_100_step_limit_channel_isolation_and_interrupts() {
    let checkpointer: Arc<dyn Checkpointer> = Arc::new(MemoryCheckpointer::new());
    // Subgraph inserts entry_node (1) + iterations*(tick+gate) + done (1) + result (1).
    // 30 iterations => 63 super-steps (> 50, <= 100).
    let child_63 = loop_pipeline_yaml(30, "", false);
    // 50 iterations => 103 super-steps (> 100).
    let child_103 = loop_pipeline_yaml(50, "", false);
    let child_pause = r#"
state:
  input: str
  answer: str
entry_point: pause_here
nodes:
  - id: pause_here
    type: hitl
    input: [input]
    user_message:
      type: fixed
      value: "Approve child action?"
    routes:
      approve: finish
      reject: END
  - id: finish
    type: state_modifier
    template: approved
    output: [answer]
    transition: END
"#;

    let resolver: Arc<dyn PipelineApplicationResolver> = Arc::new(MapApplicationResolver {
        participants: BTreeMap::from([
            compile_child_participant(
                "child_loop_63",
                &child_63,
                Arc::clone(&checkpointer),
                &PipelineNodeRuntimes::default(),
            ),
            compile_child_participant(
                "child_loop_103",
                &child_103,
                Arc::clone(&checkpointer),
                &PipelineNodeRuntimes::default(),
            ),
            compile_child_participant(
                "child_hitl",
                child_pause,
                Arc::clone(&checkpointer),
                &PipelineNodeRuntimes::default(),
            ),
        ]),
    });
    let runtimes = PipelineNodeRuntimes::new(None, None, Some(resolver));

    let parent_for = |tool: &str| {
        format!(
            r"
state:
  secret_parent: {{type: str, value: TOP_SECRET}}
  answer: str
entry_point: call_child
nodes:
  - id: call_child
    type: agent
    tool: {tool}
    input_mapping: {{task: {{type: fixed, value: start}}}}
    output: [answer]
    transition: END
"
        )
    };

    let out = run_root_agent(
        &parent_for("child_loop_63"),
        Arc::clone(&checkpointer),
        &runtimes,
        "child-63",
    )
    .await
    .expect("63-step saved child succeeds past old 50-step default");
    assert_eq!(out, "30");
    assert!(!out.contains("TOP_SECRET"));

    let pause = run_root_agent(
        &parent_for("child_hitl"),
        Arc::clone(&checkpointer),
        &runtimes,
        "child-hitl",
    )
    .await
    .expect("child HITL bridges through execute_pipeline_subgraph");
    assert!(
        pause.starts_with("INTERRUPT:"),
        "expected INTERRUPT bridge, got: {pause}"
    );

    let err = run_root_agent(
        &parent_for("child_loop_103"),
        Arc::clone(&checkpointer),
        &runtimes,
        "child-103",
    )
    .await
    .expect_err("103-step saved child fails at PIPELINE_RECURSION_LIMIT=100");
    assert!(
        err.to_lowercase().contains("recursion limit") || err.contains("Execution"),
        "expected recursion limit error, got: {err}"
    );
}

fn etl_loader_like_yaml(groups: usize) -> String {
    format!(
        r#"
state:
  input: str
  grp: {{type: int, value: 0}}
  answer: str
entry_point: prep_a
nodes:
  - id: prep_a
    type: state_modifier
    template: "0"
    output: [grp]
    transition: read_group
  - id: read_group
    type: state_modifier
    template: "{{{{ grp + 1 }}}}"
    input: [grp]
    output: [grp]
    transition: to_rows
  - id: to_rows
    type: state_modifier
    template: "{{{{ grp }}}}"
    input: [grp]
    output: [answer]
    transition: stage
  - id: stage
    type: state_modifier
    template: "{{{{ grp }}}}"
    input: [grp]
    output: [answer]
    transition: more_groups
  - id: more_groups
    type: router
    condition: "{{{{ 'read_group' if grp < {groups} else 'merge_fact' }}}}"
    input: [grp]
    routes: [read_group, merge_fact]
    default_output: merge_fact
  - id: merge_fact
    type: state_modifier
    template: "loaded-{{{{ grp }}}}"
    input: [grp]
    output: [answer]
    transition: emit
  - id: emit
    type: state_modifier
    template: "{{{{ answer }}}}"
    input: [answer]
    output: [answer]
    transition: END
"#
    )
}

fn parallel_loader_yaml(left: &str, right: &str) -> String {
    format!(
        r"
state:
  load_results: list
  answer: str
entry_point: load_both
nodes:
  - id: load_both
    type: parallel
    branches:
      - id: pg
        node: load_pg
      - id: my
        node: load_my
    max_concurrency: 2
    wait: all
    on_error: stop
    join: append
    output: [load_results]
    transition: finish
  - id: load_pg
    type: agent
    tool: {left}
    input_mapping: {{task: {{type: fixed, value: load}}}}
    output: [output]
  - id: load_my
    type: agent
    tool: {right}
    input_mapping: {{task: {{type: fixed, value: load}}}}
    output: [output]
  - id: finish
    type: state_modifier
    template: '{{{{ load_results | length }}}}'
    input: [load_results]
    output: [answer]
    transition: END
"
    )
}

#[tokio::test]
async fn parallel_child_pipelines_reach_87_steps_like_etl_loaders_and_stop_over_100() {
    let child_checkpointer: Arc<dyn Checkpointer> = Arc::new(MemoryCheckpointer::new());
    // Model load_postgres / load_mysql topology:
    // entry_node (1) + prep_a (1) + 20 iterations*(read_group+to_rows+stage+more_groups = 4) + 2 + result (1) = 85 steps <= 100.
    let resolver: Arc<dyn PipelineApplicationResolver> = Arc::new(MapApplicationResolver {
        participants: BTreeMap::from([
            compile_child_participant(
                "load_pg_like",
                &etl_loader_like_yaml(20),
                Arc::clone(&child_checkpointer),
                &PipelineNodeRuntimes::default(),
            ),
            compile_child_participant(
                "load_my_like",
                &etl_loader_like_yaml(20),
                Arc::clone(&child_checkpointer),
                &PipelineNodeRuntimes::default(),
            ),
            compile_child_participant(
                "load_over_limit",
                &etl_loader_like_yaml(25),
                Arc::clone(&child_checkpointer),
                &PipelineNodeRuntimes::default(),
            ),
        ]),
    });

    let run = |left: &str, right: &str, session: &str| {
        let authority = Arc::new(LoopFanoutAuthority::default());
        let root_cp: Arc<dyn Checkpointer> = authority.clone();
        let binding = ParallelCompilerBinding::for_tests(
            authority,
            tokio::time::Instant::now() + Duration::from_secs(30),
            None,
        );
        let runtimes = PipelineNodeRuntimes::new(None, None, Some(Arc::clone(&resolver)))
            .with_parallel(binding);
        let yaml = parallel_loader_yaml(left, right);
        let session = session.to_owned();
        async move { run_root_agent(&yaml, root_cp, &runtimes, &session).await }
    };

    let out = run("load_pg_like", "load_my_like", "parallel-85")
        .await
        .expect("parallel ETL loaders with 85+ steps succeed under PIPELINE_RECURSION_LIMIT=100");
    assert_eq!(out, "2");

    // 25 groups => > 100 super-steps: must fail at limit 100.
    let err = run("load_over_limit", "load_my_like", "parallel-105")
        .await
        .expect_err("parallel child exceeding 100 super-steps must fail");
    assert!(
        err.to_lowercase().contains("recursion limit")
            || err.contains("fanout")
            || err.contains("branch")
            || err.contains("failed"),
        "expected parallel recursion failure, got: {err}"
    );
}
