# Enforce `PIPELINE_RECURSION_LIMIT = 100` across Root, Saved-Child, and Parallel Pipelines

## Business behavior taken from the current platform (and what was not ported)

- Long-running deterministic loops in stored pipelines (such as the ETL staging loaders `load_postgres` and `load_mysql` iterating groups of 3 Silver CSVs over 60–64 batches, taking ~87–95 super-steps) must execute up to the platform super-step limit (`PIPELINE_RECURSION_LIMIT = 100`).
- ADK-Rust 2.3.0 `ExecutionConfig::new(...)` defaults `recursion_limit` to `50`, and both `GraphAgent::run` and `SubgraphNode::execute` construct `ExecutionConfig::new(...)` without propagating `CompiledGraph.recursion_limit` (`100`). `PregelExecutor` checks `self.config.recursion_limit`, silently capping looping pipelines at `50` steps (which stopped both `load_postgres` and `load_mysql` at batch 33 / group 11, `graph_step = 49 -> 50`).
- We do **not** make super-steps unbounded: `PIPELINE_RECURSION_LIMIT = 100` remains a hard typed bound (`GraphError::RecursionLimitExceeded`), failing deterministically at step 101 across root pipelines, saved child pipelines (`ApplicationNode`), and `Parallel` branches.

## Changed paths

- `services/elitea-worker-rust/src/agents/graph/compiler.rs`: exposes `pub(super) const PIPELINE_RECURSION_LIMIT: usize = 100`, extracts shared root preparation/node-binding helpers, adds `PipelineGraphTarget::Direct(StateGraph)` and `compile_agent_with_runtime(...) -> Result<EliteaGraphAgent, PipelineConfigurationError>` so production root graphs compile into `CompiledGraph` with `FinishedTurnCheckpointer`, `PipelineFinishedTurnNode`, static/printer interrupts, `max_concurrency = 1`, and `PIPELINE_RECURSION_LIMIT`.
- `services/elitea-worker-rust/src/agents/graph/agent.rs`: adds `DirectRootGraph` mode and `EliteaGraphAgent::from_direct(...)` + `PIPELINE_RECURSION_LIMIT_MARKER` so `EliteaGraphAgent::run` invokes `CompiledGraph::invoke` with `ExecutionConfig::new(session_id).with_recursion_limit(PIPELINE_RECURSION_LIMIT).with_parent_context(...)` while preserving `GraphToolConfirmationPause`, `GraphInterruptPayload`, printer/static interrupt enrichment, and `restore_typed_graph_error`.
- `services/elitea-worker-rust/src/agents/graph/application.rs`: replaces `adk_rust::graph::subgraph::SubgraphNode` execution with `execute_pipeline_subgraph` & `validate_subgraph_against`, preserving identical isolated channel validation/projection, child thread namespacing (`{parent}/{node_id}`), interrupt bridging, and `goto_parent` propagation while passing `.with_recursion_limit(PIPELINE_RECURSION_LIMIT)`.
- `services/elitea-worker-rust/src/agents/graph/parallel.rs`: sets `.with_recursion_limit(super::compiler::PIPELINE_RECURSION_LIMIT)` when invoking `Parallel`/`Map` branches (`line 1074`) instead of forwarding a potentially stale parent `context.config.recursion_limit`.
- `services/elitea-worker-rust/src/agents/session.rs` and `services/elitea-worker-rust/src/agents/application_pipeline.rs`: wire the three production root/tool pipeline compilation call sites to `compile_agent_with_runtime`.
- `services/elitea-worker-rust/src/agents/graph/recursion_limit_tests.rs` & `services/elitea-worker-rust/src/agents/graph/mod.rs`: unit tests covering root (`99` pass / `101` fail), saved child (`63` pass + channel isolation + HITL pause bridge / `103` fail), and parallel child (`87` pass / `105` fail).

## Tests

- `cargo fmt --check`: PASS (`0` diffs).
- `cargo clippy --offline --locked --all-targets -- -D warnings`: PASS (`0` errors).
- `cargo clippy --offline --locked --all-targets --features sandbox-supervisor -- -D warnings`: PASS (`0` errors).
- `cargo test --offline --locked -p elitea-worker-rust --lib recursion_limit`: `3 passed, 0 failed`.
- Existing graph regression suites: `application_tests` (`21 passed, 0 failed`), `compiler_tests` (`17 passed, 0 failed`), `node_settings_tests` (`30 passed, 0 failed`), `agents::graph::agent::` (`3 passed, 0 failed`), `parallel_tests` (`47 passed, 0 failed`).
- `cargo deny --offline --all-features check advisories`: `advisories ok` (`0` new advisories).

## Performance / Durability / Resilience / Security

| Property | Mechanism (`path:line`) | Proving Test | Measured Result |
| --- | --- | --- | --- |
| Performance | Bounded `max_concurrency = 1` per graph and `PIPELINE_RECURSION_LIMIT = 100` (`compiler.rs:109`) | `parallel_child_pipelines_reach_87_steps_like_etl_loaders_and_stop_over_100` | `85+`-step parallel loaders succeed without extra checkpoints (`recursion_limit`: `3 passed`) |
| Durability | `FinishedTurnCheckpointer` + `ensure_initial_checkpoint` + `StaticResumeCheckpointer` preserved in `compile_agent_with_runtime` (`compiler.rs`) | `compiler_tests` (`17 passed`), `node_settings_tests` (`30 passed`), HITL interrupt test | Child HITL interrupt bridge + initial checkpoint seeding pass with `0` regressions |
| Resilience | Hard cap `PIPELINE_RECURSION_LIMIT = 100` enforced on root (`agent.rs`), saved child (`application.rs`), and parallel branch (`parallel.rs:1074`) | `recursion_limit_tests.rs` (limit `99/63/85` pass and limit+1 `101/103/105` fail) | `3 passed, 0 failed` in `0.05s` |
| Security | `execute_pipeline_subgraph` (`application.rs`) retains isolated channel allowlist projection (`subgraph_channel_mappings`) and `SubgraphChannelMismatch` validation | `saved_child_pipeline_enforces_100_step_limit_channel_isolation_and_interrupts` | Parent `secret_parent` never enters child state |

## Recovery guarantees

| Component × Phase | Guarantee | Enforcing code | Proving test |
| --- | --- | --- | --- |
| Worker × root / saved child / parallel graph loop | `R` / `F` (`RecursionLimitExceeded` at 101 steps) | `agent.rs`, `application.rs`, `parallel.rs:1074`, `compiler.rs:109` | `recursion_limit_tests.rs` + live `orders-gate` |

## Real-browser & deployed stack evidence

- Pending `:etl-fix3` Worker image build, `#1160` binary symbol check (`pipeline_recursion_limit_v1`), `p5etl` deployment, and `orders-gate gate-approve4` oracle proof.

## Follow-ups

- None (`adk-graph` upstream crate still defaults `ExecutionConfig::new` to `50` and drops `CompiledGraph.recursion_limit` inside `GraphAgent::run` and `SubgraphNode::execute`; Worker avoids both wrappers cleanly).
