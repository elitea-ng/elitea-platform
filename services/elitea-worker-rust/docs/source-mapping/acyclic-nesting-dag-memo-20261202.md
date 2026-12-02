# Softened Acyclic Nesting Bounds, Diamond DAG Memoization, and 6-Tier Thread/HITL Sync (Track B, 2026-12-02)

- **Scope:** Synchronize widened acyclic composition bounds (`MaxAgentTiers = 6`, `MaxPipelineDepth = 6`, `MaxOrdinaryGraphScopes = 4`, `MaxApplicationHops = 32`, `MaxEdgeTraversals = 64`, `MAX_NESTED_PIPELINE_CHECKPOINTS = 6`, `MAX_AGENT_PATH_TIERS = 6`, `MaxHierarchyTiers = 6`, `delegation::DEFAULT_MAX_DEPTH = 6`, `subagents::MAX_DEPTH = 4`, `MAX_CHECKPOINT_THREAD_BYTES = 1024`), preserve strict active-ancestor cycle refusal (`BoundCycle` / `APPLICATION_COMPOSITION_INVALID`), and implement diamond DAG memoization in Go (`composition.go`) and Rust (`pipeline/composition.rs` `AdmittedSubgraphCache` + `materialization.rs` / `application_tools.rs`).
- **Status:** `ported` (unit, contract, and Vitest proofs green; live stack deployment / real-browser acceptance pending Wave 2 integration).

## Business Behaviour & Deliberate Differences from Current Platform

- **Taken from current platform:** Multi-tier agent/pipeline orchestration (`Orchestrator -> Team Lead -> Specialist -> Sub-Specialist -> Helper -> Leaf`), alternating `Pipeline -> Agent -> Pipeline -> Agent` ordinary graph scopes, shared helper reuse across branches (`Root -> A -> Shared`, `Root -> B -> Shared`), and live/reloaded HITL/fan-out ancestry hierarchy (`parent_agent_path`, `parent_agent_name`, `parent_agent_call_id`, `sibling_ordinal`).
- **Deliberately not ported:** Current platform's unbounded/late runtime recursion failures and duplicate per-edge resolution/charging on diamond DAGs. Instead, Main refuses cycles, depth, tier, scope, hop, and edge-traversal violations deterministically at save and start time against the shared contract (`libs/proto/contracts/application-composition-limits-v1.json`), and the Worker isolates cached diamond subgraphs by `(application_id, version_id, effective_grant_digest)` (`DelegationEvidence` SHA-256) so differing narrowed grants never bleed across branches.

## Changed Paths

- `libs/proto/contracts/application-composition-limits-v1.json`
- `libs/jsonschema/runtime/v1/fanout-hierarchy.schema.json`
- `services/elitea-main/internal/domain/executioninterrupt/limits.go`
- `services/elitea-main/internal/domain/executioninterrupt/schemas/fanout-hierarchy.schema.json`
- `services/elitea-main/internal/domain/applicationcomposition/composition.go`
- `services/elitea-main/internal/domain/applicationcomposition/composition_test.go`
- `services/elitea-main/internal/api/v2/eliteacore/participant_composition_postgres_integration_test.go`
- `libs/rust/agent-runtime/src/delegation.rs`
- `libs/rust/agent-runtime/src/subagents/mod.rs`
- `libs/rust/agent-runtime/src/subagents/depth_model_tests.rs`
- `libs/rust/agent-runtime/src/graph/fanout_budget.rs`
- `libs/rust/agent-runtime/src/graph/application_activation.rs`
- `services/elitea-worker-rust/src/agents/application_tools.rs`
- `services/elitea-worker-rust/src/agents/application_tools/materialization.rs`
- `services/elitea-worker-rust/src/agents/application_tools/materialization_tests.rs`
- `services/elitea-worker-rust/src/agents/pipeline.rs`
- `services/elitea-worker-rust/src/agents/pipeline/composition.rs`
- `services/elitea-worker-rust/src/agents/pipeline/scoped_applications.rs`
- `services/elitea-worker-rust/src/agents/events.rs`
- `services/elitea-worker-rust/src/agents/graph/fanout_frames_tests.rs`
- `services/elitea-worker-rust/src/agents/graph/node_events.rs`
- `services/elitea-worker-rust/src/agents/graph/node_events_parallel.rs`
- `services/elitea-worker-rust/src/agents/graph/node_events_parallel_tests.rs`
- `services/elitea-worker-rust/src/agents/ordinary_nested_pause_tests.rs`
- `services/elitea-worker-rust/src/agents/ordinary_tests.rs`
- `services/elitea-worker-rust/src/state/postgres_checkpointer/application_children.rs`
- `apps/elitea-web/src/features/chat-messages/lib/hitlInterrupts.ts`
- `apps/elitea-web/src/features/chat-messages/lib/hitlInterrupts.test.ts`
- `apps/elitea-web/src/features/chat-messages/lib/fanoutFrames.ts`
- `apps/elitea-web/src/entities/message/lib/normaliseHitlInterrupts.ts`
- `apps/elitea-web/src/entities/message/lib/normalise.test.ts`
- `apps/elitea-web/src/entities/message/lib/toolActions.ts`
- `apps/elitea-web/src/entities/message/lib/toolActions.test.ts`
- `services/elitea-worker-rust/docs/source-mapping/acyclic-nesting-dag-memo-20261202.md`
- `services/elitea-worker-rust/docs/source-mapping/README.md`

## Performance / Durability / Resilience / Security

| Pillar | Mechanism (`path:line`) | Proving Test | Measured / Observed Result |
|---|---|---|---|
| **Performance** | Go diamond memoization keyed by `(id, underAgent, underBranch, graphRoot)` with unique `countedHops` and `MaxEdgeTraversals = 64` (`services/elitea-main/internal/domain/applicationcomposition/composition.go:426-445,591-670`); Rust `AdmittedSubgraphCache` keyed by `(application_id, version_id, effective_grant_digest)` + unique `counted_hops` + `versions` deduplication (`services/elitea-worker-rust/src/agents/pipeline/composition.rs:68-276`) and `admit_pipeline_version_once` (`services/elitea-worker-rust/src/agents/application_tools/materialization.rs:313-327`) | `TestDiamondDAGMemoizationAvoidsDoubleChargingHopsAndEnforcesDeepBranchBounds` (`composition_test.go:667-734`); `diamond_reuses_admitted_subgraph_on_identical_grants_and_isolates_differing_grants` (`composition.rs:850-954`) & `diamond_cached_subgraph_refuses_when_deep_branch_exceeds_depth` (`composition.rs:957-990`) | Shared diamond child charged once against `MaxApplicationHops` (`32`), `MAX_COMPOSITION_VERSION_BYTES` (`4 MiB`), and `resolve_application_version` RPCs; identical-grant branches share `Arc<AdmittedSavedPipeline>` (`Arc::ptr_eq` true); dense DAGs bounded at `64` edge visits. |
| **Durability** | Widened `MAX_CHECKPOINT_THREAD_BYTES = 1024` (`scoped_applications.rs:32`), `MAX_NESTED_PIPELINE_CHECKPOINTS = 6` (`events.rs:106`, `MAX_PIPELINE_INTERRUPT_MESSAGE_BYTES = 8972`), `MAX_EVENT_SCOPE_IDENTITY_BYTES = 1024` (`node_events.rs:37`), `application_children.rs:160` (`components.len() <= 6`), `application_activation.rs:96,143,150` (`1024` bytes / `6` family entries), and Web `MAX_AGENT_PATH_TIERS = 6` (`hitlInterrupts.ts:215`, `normaliseHitlInterrupts.ts:16`, `toolActions.ts:245`, `fanoutFrames.ts:80`) | `six_tier_checkpoint_paths_and_1024_byte_threads_are_admitted_and_seven_refused` (`scoped_applications.rs:2601-2639`); `admits_exact_six_wrapper_lineage_without_runtime_binding` (`composition.rs:1069-1107`); `hitlInterrupts.test.ts:144-180`; `normalise.test.ts:579-597` | 6-tier nested checkpoint paths (`<= 1024` bytes, e.g., `810B` 6x128B+UUID), 6-tier `PipelineNodeEventScope`, and 6-tier HITL cards project live and restore identically across reload. |
| **Resilience** | Synchronized contract bounds (`6` tiers, `6` pipeline depth, `4` ordinary scopes, `32` hops, `64` edge traversals, `128` checkpoint paths, `4 MiB` version bytes, `4` subagent depth); strict `ancestors` / `resolving` cycle refusal (`composition.go:539-546`, `composition.rs:180-188`, `materialization.rs:254-262`); cached subtree depth/tier/scope re-check on memo hit (`composition.go:623-654`, `composition.rs:214-221`) | `TestBoundsMatchTheSharedContract` (`contract_test.go:18-59`); `TestExecutionInterruptLimitsMatchContractSchemas` (`limits_test.go:46-94`); `composition_bounds_match_the_shared_contract` (`materialization_tests.rs:1322-1356`); `fourth_ordinary_graph_scope_admits_and_fifth_is_refused_before_provider_effects` (`materialization_tests.rs:722-780`); `depth_four_lets_subagents_nest_to_max_depth_and_refuses_depth_five` (`depth_model_tests.rs:445-470`) | Limit (`6` tiers/depth, `4` scopes/subagent depth, `32` hops) passes and limit+1 (`7`, `5`, `33`) fails closed before any provider/model call; active-ancestor cycles `A -> B -> A` fail with `BoundCycle` / `APPLICATION_COMPOSITION_INVALID`. |
| **Security** | Grant-isolated `AdmittedSubgraphCache` key `(application_id, version_id, effective_grant_digest)` (`composition.rs:68-72,202-213`); strict `delegate_edge` narrowing per branch and `composition_refusal` / `bind_admitted_saved_pipeline` enforcement (`pipeline.rs:3061,3221`); fail-closed dropping of `parent_agent_path` > 6 tiers without truncation (`hitlInterrupts.ts:224-230`, `normaliseHitlInterrupts.ts:60-66`, `toolActions.ts:253-261`) | `diamond_reuses_admitted_subgraph_on_identical_grants_and_isolates_differing_grants` (`composition.rs:850-954`); `the_member_tier_counts_toward_six_agent_path_tiers` (`events.rs:7770-7805`); `hitlInterrupts.test.ts:144-180`; `toolActions.test.ts:94-100` | Branches with different narrowed grants never share `Arc<AdmittedSavedPipeline>` (`!Arc::ptr_eq`); paths > 6 tiers are rejected/dropped whole rather than truncated into a forged owner. |

## Recovery Guarantee Matrix (§2)

| Component × Phase | Class | Enforcing Code (`path:line`) | Proving Test |
|---|---|---|---|
| **Main × Admission** | **F — Typed failure** | `services/elitea-main/internal/domain/applicationcomposition/composition.go:37-55,539-670` | `TestDiamondDAGMemoizationAvoidsDoubleChargingHopsAndEnforcesDeepBranchBounds`, `TestAgentTiersAdmitTheLimitAndRefuseOneMore`, `TestOrdinaryGraphScopesAdmitTheLimitAndRefuseOneMore` |
| **Worker × Admission** | **F — Typed failure** | `services/elitea-worker-rust/src/agents/pipeline/composition.rs:19-27,162-277`; `materialization.rs:212-270` | `diamond_reuses_admitted_subgraph_on_identical_grants_and_isolates_differing_grants`, `diamond_cached_subgraph_refuses_when_deep_branch_exceeds_depth`, `fourth_ordinary_graph_scope_admits_and_fifth_is_refused_before_provider_effects`, `mixed_graph_depth_past_six_is_refused_before_provider_effects` |
| **Worker × HITL pause & decision (6-tier)** | **R — Resume** | `services/elitea-worker-rust/src/agents/events.rs:106-112,6245`; `scoped_applications.rs:32-33,1774-1794`; `services/elitea-worker-rust/src/state/postgres_checkpointer/application_children.rs:160` | `six_tier_checkpoint_paths_and_1024_byte_threads_are_admitted_and_seven_refused`, `the_member_tier_counts_toward_six_agent_path_tiers`, `exact_bounded_paths_require_each_admitted_ancestor` |
| **Main × Output delivery (6-tier HITL card)** | **R — Resume** | `services/elitea-main/internal/domain/executioninterrupt/limits.go:25`; `schemas/fanout-hierarchy.schema.json:42` | `TestExecutionInterruptLimitsMatchContractSchemas`, `TestEmbeddedSchemasMatchContract` |
| **Web × Output projection & reload (6-tier)** | **R — Resume** | `apps/elitea-web/src/features/chat-messages/lib/hitlInterrupts.ts:215`; `apps/elitea-web/src/entities/message/lib/normaliseHitlInterrupts.ts:16`; `toolActions.ts:245`; `fanoutFrames.ts:80` | `hitlInterrupts.test.ts`, `normalise.test.ts`, `toolActions.test.ts` |

## Tests Run

- **Go (`services/elitea-main`):**
  - `go test -race -count=1 ./internal/domain/applicationcomposition/... ./internal/domain/executioninterrupt/... ./internal/transport/runtimegrpc/output/... ./internal/application/workerdelegation/...` — PASS (`0` failed).
  - `go test -c -o /dev/null ./internal/api/v2/eliteacore/...` — PASS (compile check for PG integration test update).
- **Web (`apps/elitea-web`):**
  - `node scripts/style-ratchet-base.mjs` + `npm run theme-gate -- --base ...` — PASS (`9` checks / `10-style-ratchet` PASS; `0` regressions).
  - `npm run typecheck` — PASS.
  - `npm run lint -- --deny-warnings` — PASS.
  - `node scripts/check-testid-namespace.mjs`, `node scripts/i18n-backfill.mjs --check`, `node scripts/check-stale-disclosure.mjs` — PASS.
  - `npx vitest run src/features/chat-messages/lib/ src/entities/message/lib/` — `46/46` test files passed (`599 passed | 2 expected fail (601)`).
  - `npm audit --omit=dev` — `0` new dependencies added; reports only `3` pre-existing high advisories on `ws` / `engine.io-client` / `socket.io-client`.
- **Rust (`libs/rust/agent-runtime`, `services/elitea-worker-rust`):**
  - `libs/rust/agent-runtime`: `cargo clippy --offline --lib --tests -- -D warnings` PASS (`0` warnings/errors); `cargo test --offline --lib -- delegation subagents application_activation fanout_budget` — `99 passed; 0 failed; 0 ignored; 1861 filtered out`.
  - `services/elitea-worker-rust`: `cargo clippy --offline --locked --lib --tests -- -D warnings` PASS (`0` warnings/errors); `cargo test --offline --locked --lib -- agents::application_tools agents::pipeline::composition agents::pipeline::scoped_applications agents::pipeline_scoped_tests agents::events agents::graph::node_events agents::graph::fanout agents::pipeline_tests agents::ordinary_tests agents::ordinary_nested_pause_tests agents::application_pipeline state::postgres_checkpointer::application_children` — `605 passed; 0 failed; 4 ignored; 2824 filtered out`.
  - `services/elitea-worker-rust`: `cargo deny --offline --all-features check advisories` — `advisories ok` (exit code `0`).
- **Go scanner note:** `govulncheck` is not installed on this host (`0` Go dependency changes in this PR).

## Fixtures & Real-Browser Evidence

- **Fixtures:** Unit tests use in-memory `fakeSource` maps (Go), `Routes(FrozenVersions)` / `Fixture` mocks (Rust), and synthetic message/interrupt wire payloads (Vitest).
- **Real-browser evidence:** Not run in this PR (no disposable stack deployed; live 6-tier orchestration & UI acceptance scheduled for Wave 2 integration verification).

## Follow-ups

- Deploy disposable Wave 2 rehearsal stack and capture real-browser reload evidence for a 6-tier nested HITL pause and diamond DAG pipeline run.
- Re-run `participant_composition_postgres_integration_test.go` against PostgreSQL 18 on CI / disposable stack.
