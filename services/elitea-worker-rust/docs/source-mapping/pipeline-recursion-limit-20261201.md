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

- **Deployed stack & `#1160` binary verification (`p5etl`, real-model profile):**
  - Worker image: `ghcr.io/elitea-ng/elitea-worker-rust:etl-fix3` (`sha256:56b9995a45a765e8301549273383e268ae15c29a50c34ef426b3a734baf30849`), built from rehearsal branch cherry-pick with `#1160` ancestor (`524165ed09`) and `pipeline_recursion_limit_v1 count: 1` confirmed inside `/usr/local/bin/elitea-worker-rust`.
  - Stack profile check: `verify-profile --name p5etl` -> `50 passed, 0 failed`; worker attached to `elitea-p5etl_default` + `elitea-etl-fixtures` with `ELITEA_DB_EGRESS_ALLOWLIST` permitting the PostgreSQL and MySQL fixture endpoints.
  - Fixtures were created from the real-model dump plus the ETL acceptance fixture DB applications (using the Option A / Option A2 `silver_batch` and `silver_clean` schema adjustments recorded in prior acceptance notes; all 60 batches and 20 staging load groups per warehouse ran live end-to-end).
- **Live Playwright browser run (`/app/chat/24`, `etl_job` `base`, prompt `orders-gate gate-approve5`):**
  - **Initial execution ID:** `81dac354cac1ab3bad906a1bd04ed57a` (`SUCCEEDED`) -> `start_run`, `bronze_ingest`, `silver_clean` (`60` `silver_batch` Map items completed), `gold_build` (parallel `load_postgres` + `load_mysql` completing all `60` batches / `20` groups past step 50, logging `marker = "pipeline_recursion_limit_v1", recursion_limit = 100`), `assess`, paused cleanly on `load_gate` HITL confirmation card.
  - **Pre-approval browser reload:** Reloaded `/app/chat/24` (`0` HTTP errors `>= 400`); HITL card (`23280 valid of 24000 rows, 720 rejected (3.00 %), reconcile drift: no`) persisted cleanly.
  - **Approval resume (`execution_id`: `85b945fe331a45db3f25c9fdaff72268`, `SUCCEEDED`) & post-completion reload:** Clicked **Approve** (`agent.continue.hitl.v1` -> `200`); `write_report`, `send_webhook`, and `compose_answer` completed cleanly; reloaded `/app/chat/24` (`0` HTTP errors `>= 400`), preserving both pre-HITL run tree and final assistant answer.
  - **4-layer oracle verification (`run_id`: `gate-approve5-831b2d5861f46fa6`):**
    - *Runtime DB:* both `execution_jobs` rows `SUCCEEDED`; `approval_ledger` recorded `pause` (`paused`) and user `decision` (`approved`).
    - *PostgreSQL warehouse (`etl.*`):* `staging_batches = 60`, `staging_orders = 23280`, `fact_orders = 23280` (`SUM(qty) = 128841`, `SUM(net_amount_usd) = 29617318.97`), sorted `order_id` SHA-256 = `a6796da99317b73e848db00a45f94560d6c6b6820cd389fcf7e33dbb705e552e`, `gold_sales_daily` = `92` days matching manifest row-for-row (`23280` orders, `128841` qty, `29617318.97` USD), `etl_runs.status = 'merged'`.
    - *MySQL warehouse (`warehouse.*`):* exact 1:1 parity across `staging_batches` (`60`), `staging_orders` (`23280`), `fact_orders` (`23280`, `128841`, `29617318.97`, identical `order_ids_sha256`), `gold_sales_daily` (`92` days), and `etl_runs` (`merged`).
    - *Artifacts & webhook:* `rejects-gate-approve5-831b2d5861f46fa6.csv` matched all `721` data rows (`720` rejects + `1` malformed line) against expected rejects CSV; `report-gate-approve5-831b2d5861f46fa6.json` matched manifest cleaning/gold/reject counts; `etl-mocks` check (`--expect-batches 60`) returned `{"ok": true, "problems": []}` with `POST /hooks/v1/etl-complete -> 201`.

## Follow-ups

- None (`adk-graph` upstream crate still defaults `ExecutionConfig::new` to `50` and drops `CompiledGraph.recursion_limit` inside `GraphAgent::run` and `SubgraphNode::execute`; Worker avoids both wrappers cleanly).
