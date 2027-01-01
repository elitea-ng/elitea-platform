use super::*;
use crate::agents::graph::application::{
    ApplicationExecutionError, PipelineApplicationSelection, ResolvedApplicationParticipant,
};
use crate::agents::graph::parallel::{
    ParallelActivation, ParallelChildCheckpoint, ParallelChildCheckpointerFactory,
};
use adk_rust::graph::{Checkpoint, MemoryCheckpointer};
use serde_json::json;

const YAML: &str = r"
state:
  topic: string
  detail: string
  joined: list
entry_point: gather
nodes:
  - id: gather
    type: parallel
    branches: [{id: left, node: workerA}, {id: right, node: workerB}]
    max_concurrency: 2
    wait: all
    output: [joined]
    transition: END
  - id: workerA
    type: agent
    tool: Research Agent
    input: [topic]
    input_mapping:
      task: {type: fstring, value: 'Research {topic}'}
      copied: {type: variable, value: topic}
      constant: {type: fixed, value: {unknown: [1, two]}}
      rendered: {type: fstring, value: 'For {topic}'}
    output: [detail]
  - id: workerB
    type: agent
    tool: Research Agent
    input: [topic]
    input_mapping:
      task: {type: fixed, value: Compare sources}
    output: [detail]
";

#[test]
fn fixed_parallel_owns_distinct_declared_agents_and_excludes_parent_frontiers() {
    let definition = PipelineDefinition::from_yaml(YAML).unwrap();
    assert_eq!(
        definition.parallel_owned_nodes,
        BTreeSet::from(["workerA".into(), "workerB".into()])
    );
    assert!(
        definition
            .recovery_frontier_supported(&["gather".into()], &std::collections::BTreeSet::new())
    );
    assert!(
        !definition
            .recovery_frontier_supported(&["workerA".into()], &std::collections::BTreeSet::new())
    );
    // FU-323a: a fan-out owned Agent node is never admitted by an agent alias.
    assert!(!definition.recovery_frontier_supported_with_agents(
        &["workerA".into()],
        &std::collections::BTreeSet::new(),
        &std::collections::BTreeSet::from(["Research Agent".to_owned()])
    ));
    // Decisions arrive per interrupt from Main, never through parent state.
    assert!(
        !definition
            .runtime_channels()
            .contains("__elitea_parallel_resume_v1")
    );
}

#[test]
fn owned_agents_refuse_parent_routes_static_interrupts_entry_and_sharing() {
    let cases = [
        YAML.replace("entry_point: gather", "entry_point: workerA"),
        YAML.replace(
            "entry_point: gather",
            "interrupt_before: [workerA]\nentry_point: gather",
        ),
        YAML.replace(
            "entry_point: gather",
            "interrupt_after: [workerB]\nentry_point: gather",
        ),
        YAML.replace("transition: END", "transition: workerA"),
        YAML.replace(
            "    output: [detail]\n  - id: workerB",
            "    output: [detail]\n    transition: END\n  - id: workerB",
        ),
        YAML.replace("{id: right, node: workerB}", "{id: right, node: workerA}"),
        YAML.replace("node: workerB", "node: missing"),
        YAML.replace(
            "  - id: workerB\n    type: agent",
            "  - id: workerB\n    type: parallel",
        ),
    ];
    for yaml in cases {
        assert!(PipelineDefinition::from_yaml(&yaml).is_err());
    }
}

#[test]
fn whole_pipeline_admission_enforces_fixed_bounds_and_typed_list_output() {
    assert!(
        PipelineDefinition::from_yaml(&YAML.replace("max_concurrency: 2", "max_concurrency: 9"))
            .is_err()
    );
    assert!(PipelineDefinition::from_yaml(&YAML.replace("joined: list", "joined: dict")).is_err());
    assert!(PipelineDefinition::from_yaml(&YAML.replace("  joined: list\n", "")).is_err());
    assert!(PipelineDefinition::from_yaml(&YAML.replace("joined", "messages")).is_err());
    for private in [
        "__elitea_parallel_agent_inputs_v1",
        "__elitea_parallel_llm_inputs_v1",
    ] {
        assert!(PipelineDefinition::from_yaml(&YAML.replace("topic", private)).is_err());
    }
    let branches = (0..17)
        .map(|index| format!("{{id: b{index}, node: n{index}}}"))
        .collect::<Vec<_>>()
        .join(", ");
    let yaml = YAML.replace(
        "[{id: left, node: workerA}, {id: right, node: workerB}]",
        &format!("[{branches}]"),
    );
    assert!(PipelineDefinition::from_yaml(&yaml).is_err());
}

/// The join lands on the output key's declared type and reducer; a mismatch
/// is refused when the pipeline is saved, never discovered at run time.
#[test]
fn the_join_mode_is_checked_against_the_output_type_and_reducer_at_save_time() {
    let with = |state: &str, policy: &str| {
        YAML.replace("  joined: list\n", state)
            .replace("    wait: all\n", &format!("    wait: all\n{policy}"))
    };
    let accepted = [
        with("  joined: list\n", ""),
        with("  joined: list\n", "    join: append\n"),
        with("  joined: {type: list, reducer: append}\n", ""),
        with("  joined: dict\n", "    join: keyed\n"),
        with(
            "  joined: {type: dict, reducer: merge}\n",
            "    join: keyed\n",
        ),
        with("  joined: dict\n", "    on_error: stop\n    join: merge\n"),
        with("  joined: list\n", "    error_policy: fail_after_drain\n"),
    ];
    for yaml in &accepted {
        assert!(PipelineDefinition::from_yaml(yaml).is_ok(), "{yaml}");
    }
    let refused = [
        // Append lands a list; keyed and merge land an object.
        with("  joined: dict\n", ""),
        with("  joined: list\n", "    join: keyed\n"),
        // A declared reducer must fit the join.
        with("  joined: {type: list, reducer: sum_int}\n", ""),
        with(
            "  joined: {type: dict, reducer: merge}\n",
            "    on_error: continue\n    join: merge\n",
        ),
        with(
            "  joined: {type: list, reducer: append}\n",
            "    join: keyed\n",
        ),
        // Merge has no place for a failed branch's entry.
        with("  joined: dict\n", "    join: merge\n"),
    ];
    for yaml in &refused {
        assert!(PipelineDefinition::from_yaml(yaml).is_err(), "{yaml}");
    }
}

#[test]
fn fixed_parallel_preserves_legacy_names_and_state_declaration_sequence() {
    let legacy = YAML
        .replace("workerA", "Worker A")
        .replace("gather", "Gather all");
    let canonical = YAML
        .replace("workerA", "WorkerA")
        .replace("gather", "Gatherall");
    assert_eq!(
        PipelineDefinition::from_yaml(&legacy)
            .unwrap()
            .definition_digest(),
        PipelineDefinition::from_yaml(&canonical)
            .unwrap()
            .definition_digest()
    );
    let definition = PipelineDefinition::from_yaml(YAML).unwrap();
    assert_eq!(
        definition.state_declaration_order,
        ["topic", "detail", "joined"]
    );
    let reordered = YAML.replace(
        "  topic: string\n  detail: string",
        "  detail: string\n  topic: string",
    );
    assert_ne!(
        definition.definition_digest(),
        PipelineDefinition::from_yaml(&reordered)
            .unwrap()
            .definition_digest()
    );
}

struct UnavailableResolver;
impl PipelineApplicationResolver for UnavailableResolver {
    fn resolve(
        &self,
        _: &PipelineApplicationSelection,
        _: Arc<dyn Checkpointer>,
    ) -> Result<ResolvedApplicationParticipant, ApplicationExecutionError> {
        Err(ApplicationExecutionError::Unavailable)
    }
}

fn factory() -> (CompilerParallelBranches, ParallelNodeDefinition) {
    let pipeline = PipelineDefinition::from_yaml(YAML).unwrap();
    let parallel = pipeline
        .nodes
        .iter()
        .find_map(|node| {
            if let PipelineNodeDefinition::Parallel(node) = node {
                Some(node.clone())
            } else {
                None
            }
        })
        .unwrap();
    let owned = parallel
        .branches()
        .iter()
        .map(|branch| {
            let node = pipeline
                .nodes
                .iter()
                .find_map(|node| match node {
                    PipelineNodeDefinition::Application(node) if node.id() == branch.node() => {
                        Some(node.clone())
                    }
                    _ => None,
                })
                .unwrap();
            (branch.id().into(), OwnedBranch::Agent(node))
        })
        .collect();
    (
        CompilerParallelBranches {
            tool_policy: None,
            delegated_servers: Arc::default(),
            owned,
            state_types: pipeline.state,
            resolver: Some(Arc::new(UnavailableResolver)),
            llm: None,
            code: None,
            code_recovery: false,
            below_root: false,
            saved_code: std::collections::BTreeMap::new(),
            http_action: None,
            db_action: None,
            direct_tool: None,
            execution_generation: None,
            saved_child_registrar: None,
            root_source_identity: None,
            parent_scope_provider: None,
            node_settings: std::collections::BTreeMap::new(),
            execution_id: None,
            execution_deadline: None,
            run_budget: Arc::default(),
            binding: ParallelCompilerBinding::for_tests(
                Arc::new(TestAuthority::default()),
                tokio::time::Instant::now() + std::time::Duration::from_secs(10),
                None,
            ),
            composition_definitions: None,
            events: None,
            root_session: None,
        },
        parallel,
    )
}

#[test]
fn agent_input_mapping_is_frozen_and_unmapped_parent_state_is_isolated() {
    let (factory, parallel) = factory();
    let parent = State::from([
        ("topic".into(), json!("rust")),
        ("unmapped".into(), json!({"secret": true})),
    ]);
    let frozen = factory
        .project_input(&parallel.branches()[0], &parent)
        .unwrap();
    assert_eq!(frozen["topic"], json!("rust"));
    assert!(!frozen.contains_key("unmapped"));
    let arguments = &frozen[super::super::super::application::PARALLEL_AGENT_INPUTS_STATE_KEY];
    assert_eq!(arguments["task"], "Research rust");
    assert_eq!(arguments["variables"]["copied"], "rust");
    assert_eq!(arguments["variables"]["rendered"], "For rust");
    assert_eq!(
        arguments["variables"]["constant"],
        json!({"unknown": [1,"two"]})
    );
    assert!(
        factory
            .project_input(&parallel.branches()[0], &State::new())
            .is_err()
    );
}

#[test]
fn keyed_results_preserve_declared_names_and_refuse_missing_or_wrong_typed_outputs() {
    let (factory, parallel) = factory();
    let branch = &parallel.branches()[0];
    let output = State::from([
        ("detail".into(), json!("answer")),
        ("undeclared".into(), json!(7)),
    ]);
    let ParallelBranchTerminal::Completed(result) =
        factory.project_result(branch, &output).unwrap()
    else {
        panic!("completed");
    };
    assert_eq!(
        result,
        serde_json::Map::from_iter([("detail".into(), json!("answer"))])
    );
    assert!(factory.project_result(branch, &State::new()).is_err());
    assert!(
        factory
            .project_result(branch, &State::from([("detail".into(), json!(12))]))
            .is_err()
    );
    assert!(matches!(
        factory
            .project_result(
                branch,
                &State::from([("_pipeline_blocked".into(), json!(true))])
            )
            .unwrap(),
        ParallelBranchTerminal::Blocked
    ));
}

#[derive(Default)]
pub(super) struct TestAuthority(MemoryCheckpointer);
#[async_trait]
impl Checkpointer for TestAuthority {
    async fn save(&self, checkpoint: &Checkpoint) -> Result<String, GraphError> {
        self.0.save(checkpoint).await
    }
    async fn load(&self, thread: &str) -> Result<Option<Checkpoint>, GraphError> {
        self.0.load(thread).await
    }
    async fn load_by_id(&self, id: &str) -> Result<Option<Checkpoint>, GraphError> {
        self.0.load_by_id(id).await
    }
    async fn list(&self, thread: &str) -> Result<Vec<Checkpoint>, GraphError> {
        self.0.list(thread).await
    }
    async fn delete(&self, thread: &str) -> Result<(), GraphError> {
        self.0.delete(thread).await
    }
}
#[async_trait]
impl crate::agents::graph::ParallelCheckpointAppender for TestAuthority {
    async fn append_after(
        &self,
        _: Option<&Checkpoint>,
        _: &Checkpoint,
    ) -> Result<String, GraphError> {
        Err(GraphError::CheckpointError("test does not append".into()))
    }
}
#[async_trait]
impl ParallelChildCheckpointerFactory for TestAuthority {
    fn child_origin(
        &self,
        _: &ParallelActivation,
    ) -> Result<crate::agents::graph::ParallelChildOrigin, GraphError> {
        Err(GraphError::CheckpointError("test does not mint".into()))
    }

    fn branch_thread_id(
        &self,
        _: &ParallelActivation,
        _: &crate::agents::graph::ParallelBranchDefinition,
        _: usize,
        _: &[u8; 32],
        _: &crate::agents::graph::ParallelChildOrigin,
    ) -> Result<String, GraphError> {
        Err(GraphError::CheckpointError("test does not mint".into()))
    }

    async fn for_branch(
        &self,
        _: &ParallelActivation,
        _: &crate::agents::graph::ParallelBranchDefinition,
        _: usize,
        _: &[u8; 32],
        _: &crate::agents::graph::ParallelChildOrigin,
    ) -> Result<ParallelChildCheckpoint, GraphError> {
        Err(GraphError::CheckpointError("test does not mint".into()))
    }
}
impl ParallelCheckpointAuthority for TestAuthority {}

#[test]
fn compiler_refuses_missing_or_different_underlying_parent_authority() {
    let definition = PipelineDefinition::from_yaml(YAML).unwrap();
    let authority: Arc<dyn ParallelCheckpointAuthority> = Arc::new(TestAuthority::default());
    let same: Arc<dyn Checkpointer> = authority.clone();
    assert!(
        definition
            .bind_parallel_authority(same.clone(), &PipelineNodeRuntimes::default())
            .is_err()
    );
    let binding = ParallelCompilerBinding::for_tests(authority, tokio::time::Instant::now(), None);
    let runtimes = PipelineNodeRuntimes::default().with_parallel(binding);
    assert!(
        definition
            .bind_parallel_authority(Arc::new(MemoryCheckpointer::new()), &runtimes)
            .is_err()
    );
    let (_, bound) = definition.bind_parallel_authority(same, &runtimes).unwrap();
    assert!(bound.parallel_authority_bound);
}

#[test]
fn parallel_binds_through_the_fanout_turn_authority() {
    // The turn boundary must not erase the typed authority: the root graph's
    // checkpointer and the binding's parent are the same Arc (finding 2).
    let definition = PipelineDefinition::from_yaml(YAML).unwrap();
    let inner: Arc<dyn ParallelCheckpointAuthority> = Arc::new(TestAuthority::default());
    let authority: Arc<dyn ParallelCheckpointAuthority> = Arc::new(
        crate::agents::graph::fanout_turn::FanoutTurnAuthority::new(
            inner,
            "root-thread",
            "execution-1",
            1,
            true,
        )
        .unwrap(),
    );
    let root: Arc<dyn Checkpointer> = authority.clone();
    let runtimes = PipelineNodeRuntimes::default().with_parallel(
        ParallelCompilerBinding::for_tests(authority, tokio::time::Instant::now(), None),
    );
    let (_, bound) = definition.bind_parallel_authority(root, &runtimes).unwrap();
    assert!(bound.parallel_authority_bound);
}

#[test]
fn the_production_binding_carries_the_claims_decision_ledger() {
    let authority: Arc<dyn ParallelCheckpointAuthority> = Arc::new(TestAuthority::default());
    let binding = ParallelCompilerBinding::new(
        authority,
        tokio::time::Instant::now(),
        Arc::new(elitea_agent_runtime::graph::fanout::runner::NoDecisions),
    );
    assert!(binding.decision_hub.is_some());
}

#[test]
fn frozen_agent_mapping_and_keyed_projection_reject_deep_values_before_cloning() {
    let (factory, parallel) = factory();
    let mut deep = serde_json::Value::Null;
    for _ in 0..256 {
        deep = serde_json::Value::Array(vec![deep]);
    }
    let parent = State::from([
        ("topic".into(), json!("valid task source")),
        ("unmapped".into(), deep.clone()),
    ]);
    assert!(
        factory
            .project_input(&parallel.branches()[0], &parent)
            .is_err()
    );
    assert!(
        factory
            .project_result(
                &parallel.branches()[0],
                &State::from([("detail".into(), deep)])
            )
            .is_err()
    );
}

/// A branch that names a node kind not admitted as a fan-out child yet is
/// refused by name with a typed code, not a generic string.
#[test]
fn a_branch_of_an_unadmitted_kind_is_refused_typed_by_name() {
    let yaml = YAML.replace(
        "  - id: workerB\n    type: agent\n    tool: Research Agent\n    input: [topic]\n    input_mapping:\n      task: {type: fixed, value: Compare sources}\n    output: [detail]\n",
        "  - id: workerB\n    type: state_modifier\n    input: [topic]\n    output: [detail]\n    template: '{{ topic }}'\n",
    );
    assert_ne!(yaml, YAML, "fixture replacement applied");
    match PipelineDefinition::from_yaml(&yaml) {
        Err(error @ PipelineConfigurationError::FanoutChildUnsupported { .. }) => {
            assert_eq!(error.code(), "graph.fanout.child_kind_unsupported");
            assert!(error.to_string().contains("workerB"), "{error}");
        }
        Err(other) => panic!("expected a typed child-kind refusal, got {other:?}"),
        Ok(_) => panic!("an unadmitted child kind compiled"),
    }
}

/// FU-249: a Parallel binds its checkpoint authority to the started root only,
/// so a saved child pipeline beneath an Agent node that holds one is refused
/// typed by the path of its Parallel node, before anything binds.
#[test]
fn a_saved_child_pipeline_with_a_parallel_is_refused_typed_by_path() {
    let root = PipelineDefinition::from_yaml(
        "state:\n  input: str\n  messages: list\n  answer: str\nentry_point: inner_call\nnodes:\n  - id: inner_call\n    type: agent\n    tool: Inner Flow\n    input: [input]\n    input_mapping:\n      task: {type: variable, value: input}\n    output: [answer]\n    transition: END\n",
    )
    .expect("root pipeline with one Agent node");
    let runtimes = PipelineNodeRuntimes::new(None, None, Some(Arc::new(UnavailableResolver)))
        .with_composition_definitions(std::collections::BTreeMap::from([(
            "inner_call".to_owned(),
            PipelineDefinition::from_yaml(YAML).unwrap(),
        )]));
    match root.compile_with_runtime("root", Arc::new(MemoryCheckpointer::new()), None, &runtimes) {
        Err(error @ PipelineConfigurationError::FanoutChildUnsupported { .. }) => {
            assert_eq!(error.code(), "graph.fanout.parallel_in_child_pipeline");
            assert_eq!(error.cause_detail(), Some("parallel_in_child_pipeline"));
            assert!(error.to_string().contains("inner_call/gather"), "{error}");
        }
        Err(other) => panic!("expected a typed nested-Parallel refusal, got {other:?}"),
        Ok(_) => panic!("a saved child pipeline with a Parallel compiled"),
    }
}

/// Wave C (PR 6a): a branch whose saved pipeline holds another Parallel
/// (nested fan-out) compiles cleanly under a pipeline root up to depth 6, and
/// fails closed at depth 7.
#[test]
fn a_branch_whose_saved_pipeline_holds_a_parallel_compiles_and_enforces_depth_limit() {
    struct ProvedResolver;
    impl PipelineApplicationResolver for ProvedResolver {
        fn fixed_parallel_definition_digest(
            &self,
            _node: &str,
        ) -> Result<[u8; 32], ApplicationExecutionError> {
            Ok([9; 32])
        }

        fn resolve(
            &self,
            _: &PipelineApplicationSelection,
            _: Arc<dyn Checkpointer>,
        ) -> Result<ResolvedApplicationParticipant, ApplicationExecutionError> {
            Err(ApplicationExecutionError::Unavailable)
        }
    }

    let definition = PipelineDefinition::from_yaml(YAML).unwrap();
    let authority: Arc<dyn ParallelCheckpointAuthority> = Arc::new(TestAuthority::default());
    let checkpointer: Arc<dyn Checkpointer> = authority.clone();
    let runtimes = PipelineNodeRuntimes::new(None, None, Some(Arc::new(ProvedResolver)))
        .with_parallel(ParallelCompilerBinding::for_tests(
            Arc::clone(&authority),
            tokio::time::Instant::now() + std::time::Duration::from_secs(10),
            None,
        ))
        .with_composition_definitions(std::collections::BTreeMap::from([(
            "workerB".to_owned(),
            PipelineDefinition::from_yaml(YAML).unwrap(),
        )]));
    definition
        .compile_subgraph_with_runtime(Arc::clone(&checkpointer), &runtimes)
        .expect("nested Parallel compiles under pipeline root");

    // Five enclosing fan-out tiers + this Parallel = depth 6 (admitted).
    let depth_5 = ParallelCompilerBinding::for_tests(
        Arc::clone(&authority),
        tokio::time::Instant::now() + std::time::Duration::from_secs(10),
        None,
    )
    .for_fanout_child(5);
    let at_6 = PipelineNodeRuntimes::new(None, None, Some(Arc::new(ProvedResolver)))
        .with_parallel(depth_5)
        .with_application_scope_path("a1".to_owned());
    definition
        .compile_subgraph_with_runtime(Arc::clone(&checkpointer), &at_6)
        .expect("depth 6 (5 owned + 1) must be admitted without double-counting a1");

    // Six enclosing fan-out tiers + this Parallel = depth 7 (refused).
    let depth_6 = ParallelCompilerBinding::for_tests(
        authority,
        tokio::time::Instant::now() + std::time::Duration::from_secs(10),
        None,
    )
    .for_fanout_child(6);
    let at_7 = PipelineNodeRuntimes::new(None, None, Some(Arc::new(ProvedResolver)))
        .with_parallel(depth_6)
        .with_application_scope_path("a1".to_owned());
    match definition.compile_subgraph_with_runtime(checkpointer, &at_7) {
        Err(error @ PipelineConfigurationError::Invalid(_)) => {
            assert!(
                error.to_string().contains("maximum nesting depth"),
                "{error}"
            );
        }
        Err(other) => panic!("expected depth-limit refusal, got {other:?}"),
        Ok(_) => panic!("depth 7 must be refused"),
    }
}

#[test]
fn composition_depth_accumulates_across_tool_pipeline_rebase() {
    struct LocalProvedResolver;
    impl PipelineApplicationResolver for LocalProvedResolver {
        fn fixed_parallel_definition_digest(
            &self,
            _node: &str,
        ) -> Result<[u8; 32], ApplicationExecutionError> {
            Ok([9; 32])
        }

        fn resolve(
            &self,
            _: &PipelineApplicationSelection,
            _: Arc<dyn Checkpointer>,
        ) -> Result<ResolvedApplicationParticipant, ApplicationExecutionError> {
            Err(ApplicationExecutionError::Unavailable)
        }
    }

    let authority: Arc<dyn ParallelCheckpointAuthority> = Arc::new(TestAuthority::default());
    let checkpointer: Arc<dyn Checkpointer> = authority.clone();
    let definition = PipelineDefinition::from_yaml(YAML).unwrap();

    // sub_1/sub_2/sub_3 -> par_0 (fanout=1, comp=3) -> ScopedAgent -> /pt1: (enclosing=4)
    // -> s1 (local=1, comp=5) -> par_1 (fanout=2, total=7 -> refused).
    let outer_at_3 = ParallelCompilerBinding::for_tests(
        Arc::clone(&authority),
        tokio::time::Instant::now() + std::time::Duration::from_secs(10),
        None,
    );
    let outer_runtimes = PipelineNodeRuntimes::new(None, None, Some(Arc::new(LocalProvedResolver)))
        .with_parallel(outer_at_3)
        .with_application_scope_path("sub_1/sub_2/sub_3".to_owned());
    let (_, bound_outer) = definition
        .bind_parallel_authority(Arc::clone(&checkpointer), &outer_runtimes)
        .expect("outer depth 4 (fanout=1, comp=3) admitted");
    let pt1_binding = bound_outer
        .parallel
        .as_ref()
        .unwrap()
        .for_fanout_child(1)
        .for_tool_pipeline(Arc::clone(&authority));

    // At depth 6: fanout=1 (next=2) + enclosing=4 + local=0 -> 6 <= 6 (admitted).
    let at_6 = PipelineNodeRuntimes::new(None, None, Some(Arc::new(LocalProvedResolver)))
        .with_parallel(Arc::clone(&pt1_binding))
        .with_application_scope_path(String::new());
    definition
        .compile_subgraph_with_runtime(Arc::clone(&checkpointer), &at_6)
        .expect("depth 6 (fanout=2, enclosing=4, local=0) must be admitted");

    // At depth 7: fanout=1 (next=2) + enclosing=4 + local=1 -> 7 > 6 (refused).
    let at_7 = PipelineNodeRuntimes::new(None, None, Some(Arc::new(LocalProvedResolver)))
        .with_parallel(pt1_binding)
        .with_application_scope_path("s1".to_owned());
    match definition.compile_subgraph_with_runtime(checkpointer, &at_7) {
        Err(error @ PipelineConfigurationError::Invalid(_)) => {
            assert!(
                error.to_string().contains("maximum nesting depth"),
                "{error}"
            );
        }
        Err(other) => panic!("expected depth-limit refusal, got {other:?}"),
        Ok(_) => panic!("effective depth 7 across /pt1: must be refused"),
    }
}

fn inline_llm_parallel(members: usize, extra: &str) -> String {
    use std::fmt::Write as _;
    let branches = (0..members)
        .map(|index| format!("{{id: b{index}, node: n{index}}}"))
        .collect::<Vec<_>>()
        .join(", ");
    let nodes = (0..members).fold(String::new(), |mut nodes, index| {
        let _ = write!(
            nodes,
            "  - id: n{index}\n    type: llm\n    input: [topic]\n    input_mapping:\n      task: {{type: fstring, value: 'Work on {{topic}}'}}\n    output: [detail]\n{extra}"
        );
        nodes
    });
    format!(
        "state:\n  topic: string\n  detail: string\n  joined: list\nentry_point: gather\nnodes:\n  - id: gather\n    type: parallel\n    branches: [{branches}]\n    max_concurrency: 2\n    wait: all\n    output: [joined]\n    transition: END\n{nodes}"
    )
}

/// T-2A D1: an inline LLM node is an admitted branch with the same topology
/// rules as a saved Agent, up to the member bound (16 compiles, 17 is
/// refused).
#[test]
fn inline_llm_branches_are_owned_up_to_the_member_bound() {
    let definition = PipelineDefinition::from_yaml(&inline_llm_parallel(16, ""))
        .expect("16 inline LLM branches");
    assert_eq!(definition.parallel_owned_nodes.len(), 16);
    assert_eq!(definition.parallel_llm_branch_ids().count(), 16);
    assert!(PipelineDefinition::from_yaml(&inline_llm_parallel(17, "")).is_err());
    for refused in [
        inline_llm_parallel(2, "    transition: END\n"),
        inline_llm_parallel(2, "").replace("entry_point: gather", "entry_point: n0"),
        inline_llm_parallel(2, "").replace(
            "entry_point: gather",
            "interrupt_before: [n1]\nentry_point: gather",
        ),
        inline_llm_parallel(2, "").replace("node: n1", "node: n0"),
    ] {
        assert!(
            PipelineDefinition::from_yaml(&refused).is_err(),
            "{refused}"
        );
    }
}

/// An inline LLM branch needs the fan-out model factory; a runtime without
/// one refuses at compile time instead of running the branch unscoped.
#[test]
fn an_inline_llm_branch_without_a_fanout_model_factory_is_refused() {
    let definition = PipelineDefinition::from_yaml(&inline_llm_parallel(2, "")).unwrap();
    let authority: Arc<dyn ParallelCheckpointAuthority> = Arc::new(TestAuthority::default());
    let checkpointer: Arc<dyn Checkpointer> = authority.clone();
    let runtimes = PipelineNodeRuntimes::new(None, None, None).with_parallel(
        ParallelCompilerBinding::for_tests(
            authority,
            tokio::time::Instant::now() + std::time::Duration::from_secs(10),
            None,
        ),
    );
    match definition.compile_subgraph_with_runtime(checkpointer, &runtimes) {
        Err(error) => assert!(
            error
                .to_string()
                .contains("LLM branch runtime is not bound"),
            "{error}"
        ),
        Ok(_) => panic!("an inline LLM branch compiled without its model factory"),
    }
}

#[test]
fn w7_saved_code_languages_collects_descendant_composition_definitions() {
    use super::OwnedBranch;
    use crate::agents::graph::code::CodeLanguage;
    use crate::agents::graph::compiler::ApplicationNodeDefinition;
    use std::collections::BTreeMap;

    let wrapper_yaml = "entry_point: inner\nstate:\n  x: {type: str, value: ''}\nnodes:\n  - id: inner\n    type: agent\n    tool: silver_batch\n    input_mapping: {task: {type: fixed, value: run}}\n    output: [x]\n    transition: END\n";
    let leaf_yaml = "entry_point: run_py\nstate:\n  x: {type: str, value: ''}\nnodes:\n  - id: run_py\n    type: code\n    language: python\n    code: 'return 1'\n    platform_client: true\n    input: [x]\n    output: [x]\n    transition: END\n";
    let parent_yaml = "entry_point: batch_worker\nstate:\n  x: {type: str, value: ''}\nnodes:\n  - id: batch_worker\n    type: agent\n    tool: wrapper\n    input_mapping: {task: {type: fixed, value: run}}\n    output: [x]\n    transition: END\n";

    let parent_def = PipelineDefinition::from_yaml(parent_yaml).unwrap();
    let app_node = match parent_def
        .nodes
        .iter()
        .find(|n| n.id() == "batch_worker")
        .unwrap()
    {
        super::PipelineNodeDefinition::Application(node) => node.clone(),
        _ => panic!("expected application node"),
    };
    let wrapper_def = PipelineDefinition::from_yaml(wrapper_yaml).unwrap();
    let leaf_def = PipelineDefinition::from_yaml(leaf_yaml).unwrap();

    let runtimes = PipelineNodeRuntimes::default().with_composition_definitions(BTreeMap::from([
        ("batch_worker".to_owned(), wrapper_def),
        ("batch_worker/inner".to_owned(), leaf_def),
        (
            "unrelated/inner".to_owned(),
            PipelineDefinition::from_yaml(leaf_yaml).unwrap(),
        ),
    ]));
    let owned = [OwnedBranch::Agent(ApplicationNodeDefinition::clone(
        &app_node,
    ))];
    let collected = super::saved_code_languages(owned.iter(), &runtimes);
    assert_eq!(
        collected.get("batch_worker"),
        Some(&vec![(CodeLanguage::Python, true)]),
        "descendant Code node languages must flow into Q2 timeout accounting: {collected:?}"
    );
}

#[test]
fn parallel_compiler_binding_rebased_shares_decision_hub_and_run_budget() {
    let authority: Arc<dyn ParallelCheckpointAuthority> = Arc::new(TestAuthority::default());
    let other_authority: Arc<dyn ParallelCheckpointAuthority> = Arc::new(TestAuthority::default());
    let binding = ParallelCompilerBinding::new(
        authority,
        tokio::time::Instant::now() + std::time::Duration::from_secs(60),
        Arc::new(elitea_agent_runtime::graph::fanout::runner::NoDecisions),
    );
    let rebased = binding.rebased(other_authority);
    assert!(Arc::ptr_eq(&binding.run_budget, &rebased.run_budget));
    assert!(Arc::ptr_eq(
        binding.decision_hub.as_ref().expect("hub"),
        rebased.decision_hub.as_ref().expect("hub"),
    ));
    assert_eq!(binding.fanout_depth, rebased.fanout_depth);
    assert_eq!(binding.composition_depth, rebased.composition_depth);
}
