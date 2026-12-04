# Softened Acyclic Nesting Bounds, Diamond DAG Memoization, and 6-Tier Thread/HITL Sync (Track B, 2026-12-02)

- **Scope:** Synchronize widened acyclic composition bounds (`MaxAgentTiers = 6`, `MaxPipelineDepth = 6`, `MaxOrdinaryGraphScopes = 4`, `MaxApplicationHops = 32`, `MaxEdgeTraversals = 64`, `MAX_NESTED_PIPELINE_CHECKPOINTS = 6`, `MAX_AGENT_PATH_TIERS = 6`, `MaxHierarchyTiers = 6`, `MAX_HIERARCHY_DEPTH = 6`, `delegation::DEFAULT_MAX_DEPTH = 6`, `subagents::MAX_DEPTH = 4`, `MAX_CHECKPOINT_THREAD_BYTES = 1024` / `MaxChildThreadBytes = 1024` / `MAX_HIERARCHY_CALL_ID_LENGTH = 1024`), preserve strict active-ancestor cycle refusal (`BoundCycle` / `APPLICATION_COMPOSITION_INVALID`), and implement diamond DAG memoization in Go (`composition.go`) and Rust (`pipeline/composition.rs` `AdmittedSubgraphCache` + `materialization.rs` / `application_tools.rs` / `pipeline.rs`).
- **Status:** `ported` (unit, contract, schema, OpenAPI/orval parity, clippy/fmt, and Vitest proofs green; live PostgreSQL integration & disposable-stack real-browser acceptance scheduled for Wave 2 integration verification).

## Business Behaviour & Deliberate Differences from Current Platform

- **Taken from current platform:** Multi-tier agent/pipeline orchestration (`Orchestrator -> Team Lead -> Specialist -> Sub-Specialist -> Helper -> Leaf`), alternating `Pipeline -> Agent -> Pipeline -> Agent` ordinary graph scopes, shared helper reuse across branches (`Root -> A -> Shared`, `Root -> B -> Shared`), and live/reloaded HITL/fan-out/timeline ancestry hierarchy (`parent_agent_path`, `parent_agent_name`, `parent_agent_call_id`, `sibling_ordinal`).
- **Deliberately not ported:** Current platform's unbounded/late runtime recursion failures and duplicate per-edge resolution/charging on diamond DAGs. Instead, Main refuses cycles, depth, tier, scope, hop, and edge-traversal violations deterministically at save and start time against the shared contract (`libs/proto/contracts/application-composition-limits-v1.json`, including `max_edge_traversals = 64`), and the Worker isolates cached diamond subgraphs by `(application_id, version_id, effective_grant_digest)` (`DelegationEvidence` SHA-256) so differing narrowed grants never bleed across branches while unique hops, version bytes, RPC reads, and bound-subgraph edges stay deduplicated.

## Changed Paths

- `libs/proto/contracts/application-composition-limits-v1.json`
- `libs/proto/contracts/fanout-interrupt-decisions-v1.md`
- `libs/proto/contracts/node-recovery-v1.md`
- `libs/proto/elitea/runtime/v1/code_lifecycle_v1.md`
- `libs/jsonschema/runtime/v1/fanout-hierarchy.schema.json`
- `libs/jsonschema/runtime/v1/http-action-invocation.schema.json`
- `libs/jsonschema/runtime/v1/node-recovery-required.schema.json`
- `libs/jsonschema/runtime/v1/fixtures/fanout-hierarchy-v1.six-tiers.json`
- `libs/jsonschema/runtime/v1/fixtures/fanout-hierarchy-v1.invalid.seven-tiers.json` (replaces `fanout-hierarchy-v1.invalid.four-tiers.json`)
- `services/elitea-main/api/openapi/v2.yaml`
- `services/elitea-main/internal/api/generated/api.gen.go`
- `services/elitea-main/migrations/agentstate/0017_widen_checkpoint_thread_ids_1024.sql`
- `services/elitea-main/internal/application/httpaction/contract.go`
- `services/elitea-main/internal/application/httpaction/frozen_test.go`
- `services/elitea-main/internal/domain/codesandbox/contract.go`
- `services/elitea-main/internal/domain/codesandbox/contract_test.go`
- `services/elitea-main/internal/domain/executionchildscope/contract.go`
- `services/elitea-main/internal/domain/executionchildscope/contract_test.go`
- `services/elitea-main/internal/domain/executioninterrupt/limits.go`
- `services/elitea-main/internal/domain/executioninterrupt/schemas/fanout-hierarchy.schema.json`
- `services/elitea-main/internal/domain/noderecovery/contract.go`
- `services/elitea-main/internal/domain/noderecovery/contract_test.go`
- `services/elitea-main/internal/domain/applicationcomposition/composition.go`
- `services/elitea-main/internal/domain/applicationcomposition/composition_test.go`
- `services/elitea-main/internal/domain/applicationcomposition/contract_test.go`
- `services/elitea-main/internal/runtimecontracts/schemas_test.go`
- `services/elitea-main/internal/infra/db/migrate/manifest_test.go`
- `services/elitea-main/internal/infra/db/repos/agent_code_trace.go`
- `services/elitea-main/internal/infra/db/repos/agent_code_trace_test.go`
- `services/elitea-main/internal/infra/db/repos/agent_graph_checkpoints_migration_test.go`
- `services/elitea-main/internal/infra/db/repos/agent_nesting.go`
- `services/elitea-main/internal/infra/db/repos/agent_nesting_test.go`
- `services/elitea-main/internal/infra/storage/runtime_fanout_code_child.go`
- `services/elitea-main/internal/infra/storage/runtime_fanout_code_child_contract_test.go`
- `services/elitea-main/internal/infra/storage/runtime_saved_child_scope.go`
- `services/elitea-main/internal/infra/storage/runtime_saved_child_scope_test.go`
- `services/elitea-main/internal/api/v2/agentexecution/node_recovery_test.go`
- `services/elitea-main/internal/api/v2/applications/delete_version_replacement_postgres_integration_test.go`
- `services/elitea-main/internal/api/v2/eliteacore/application_composition_postgres_integration_test.go`
- `services/elitea-main/internal/api/v2/eliteacore/participant_composition_postgres_integration_test.go`
- `services/elitea-main/internal/api/v2/eliteacore/publish_validation_rules_postgres_integration_test.go`
- `libs/rust/agent-runtime/src/delegation.rs`
- `libs/rust/agent-runtime/src/subagents/mod.rs`
- `libs/rust/agent-runtime/src/subagents/depth_model_tests.rs`
- `libs/rust/agent-runtime/src/graph/fanout_budget.rs`
- `libs/rust/agent-runtime/src/graph/http_action.rs`
- `libs/rust/agent-runtime/src/graph/http_action_tests.rs`
- `libs/rust/agent-runtime/src/graph/application_activation.rs`
- `services/elitea-worker-rust/src/agents/application_pipeline.rs`
- `services/elitea-worker-rust/src/agents/application_tools.rs`
- `services/elitea-worker-rust/src/agents/application_tools/materialization.rs`
- `services/elitea-worker-rust/src/agents/application_tools/materialization_tests.rs`
- `services/elitea-worker-rust/src/agents/pipeline.rs`
- `services/elitea-worker-rust/src/agents/pipeline/composition.rs`
- `services/elitea-worker-rust/src/agents/pipeline/scoped_applications.rs`
- `services/elitea-worker-rust/src/agents/pipeline_scoped_tests.rs`
- `services/elitea-worker-rust/src/agents/pipeline_restart_pg_tests.rs`
- `services/elitea-worker-rust/src/agents/events.rs`
- `services/elitea-worker-rust/src/agents/graph/code_runtime.rs`
- `services/elitea-worker-rust/src/agents/graph/code_trace.rs`
- `services/elitea-worker-rust/src/agents/graph/code_trace_tests.rs`
- `services/elitea-worker-rust/src/agents/graph/fanout_frames_tests.rs`
- `services/elitea-worker-rust/src/agents/graph/fanout_turn.rs`
- `services/elitea-worker-rust/src/agents/graph/fanout_turn_tests.rs`
- `services/elitea-worker-rust/src/agents/graph/node_events.rs`
- `services/elitea-worker-rust/src/agents/graph/node_events_parallel.rs`
- `services/elitea-worker-rust/src/agents/graph/node_events_parallel_tests.rs`
- `services/elitea-worker-rust/src/agents/graph/node_recovery_receipt.rs`
- `services/elitea-worker-rust/src/agents/graph/node_recovery_runtime.rs`
- `services/elitea-worker-rust/src/agents/graph/node_recovery_runtime_tests.rs`
- `services/elitea-worker-rust/src/agents/graph/parallel.rs`
- `services/elitea-worker-rust/src/agents/graph/parallel_checkpoint.rs`
- `services/elitea-worker-rust/src/agents/graph/pipeline_pg_test_support.rs`
- `services/elitea-worker-rust/src/agents/graph/tool_pipeline_threads.rs`
- `services/elitea-worker-rust/src/agents/graph/tool_pipeline_threads_tests.rs`
- `services/elitea-worker-rust/src/agents/ordinary_nested_pause_tests.rs`
- `services/elitea-worker-rust/src/agents/ordinary_tests.rs`
- `services/elitea-worker-rust/src/agents/pipeline_fanout_effect_pg_tests.rs`
- `services/elitea-worker-rust/src/agents/protocol.rs`
- `services/elitea-worker-rust/src/protocol/delegation.rs`
- `services/elitea-worker-rust/src/sandbox/code_recovery.rs`
- `services/elitea-worker-rust/src/state/postgres_checkpointer.rs`
- `services/elitea-worker-rust/src/state/postgres_checkpointer/application_children.rs`
- `services/elitea-worker-rust/src/state/postgres_checkpointer_lock_bound_tests.rs`
- `services/elitea-worker-rust/src/state/postgres_checkpointer_tests.rs`
- `services/elitea-worker-rust/src/state/postgres_session.rs`
- `services/elitea-worker-rust/src/state/postgres_session_tests.rs`
- `apps/elitea-web/e2e/journeys/api/api.publish-subagents.spec.ts`
- `apps/elitea-web/src/features/chat-messages/lib/hitlInterrupts.ts`
- `apps/elitea-web/src/features/chat-messages/lib/hitlInterrupts.test.ts`
- `apps/elitea-web/src/features/chat-messages/lib/fanoutFrames.ts`
- `apps/elitea-web/src/features/pipelines/lib/run-state-timeline/timeline.constants.ts`
- `apps/elitea-web/src/features/pipelines/lib/run-state-timeline/timelineNormalization.helpers.test.ts`
- `apps/elitea-web/src/entities/message/lib/normaliseHitlInterrupts.ts`
- `apps/elitea-web/src/entities/message/lib/normalise.test.ts`
- `apps/elitea-web/src/entities/message/lib/toolActions.ts`
- `apps/elitea-web/src/entities/message/lib/toolActions.test.ts`
- `apps/elitea-web/src/shared/lib/nodeRecovery.ts`
- `apps/elitea-web/src/shared/lib/nodeRecovery.test.ts`
- `apps/elitea-web/src/shared/api/generated/chat/chat.msw.ts`
- `apps/elitea-web/src/shared/api/generated/model/executionInterruptCard.zod.ts`
- `services/elitea-worker-rust/docs/source-mapping/acyclic-nesting-dag-memo-20261202.md`
- `services/elitea-worker-rust/docs/source-mapping/README.md`

## Performance / Durability / Resilience / Security

| Pillar | Mechanism (`path:line`) | Proving Test | Measured / Observed Result |
|---|---|---|---|
| **Performance** | Go diamond memoization keyed by `(id, underAgent, underBranch, graphRoot)` with unique `countedHops` and `MaxEdgeTraversals = 64` (`composition.go:426-445,591-670`) + saved-child scope catalog capture deduplication (`runtime_saved_child_scope.go:208,257-266`); Rust `AdmittedSubgraphCache` (`pipeline/composition.rs:68-276`), cross-assembly `counted_agent_hops`/`admitted_agent_versions`/`bound_agent_subgraphs`/`bound_pipeline_subgraphs` (`materialization.rs:94-103,219-390`), `resolved_versions` RPC cache (`application_tools.rs:3743-3910`), and `bind_admitted_saved_pipeline` subtree edge memo (`pipeline.rs:3245-3465`) | `TestDiamondDAGMemoizationAvoidsDoubleChargingHopsAndEnforcesDeepBranchBounds` (`composition_test.go:667-734`); `TestCaptureSavedChildCatalogSupportsSixTiersAndDiamondDeduplication` (`runtime_saved_child_scope_test.go`); `diamond_reuses_admitted_subgraph_on_identical_grants_and_isolates_differing_grants` (`composition.rs:850-954`); `asymmetric_agent_diamond_deduplicates_hops_without_double_charging` & `pipeline_diamond_bind_avoids_exceeding_edge_traversal_cap` (`materialization_tests.rs:1885-2065`) | Shared diamond children charged once against `MaxApplicationHops`/`MaxAncestors` (`32`), `MAX_MATERIALIZATION_VERSION_BYTES` (`4 MiB`), saved-child catalog reads, and `resolve_application_version` RPCs across symmetric and asymmetric diamonds; identical-grant pipeline branches share `Arc<AdmittedSavedPipeline>` (`Arc::ptr_eq` true); dense DAGs bounded at `64` edge visits. |
| **Durability** | End-to-end 1024-byte checkpoint/session/recovery/trace/fanout thread ceiling: `migrations/agentstate/0017_widen_checkpoint_thread_ids_1024.sql` (head `17` checked by `manifest_test.go:1733`, applied in all 5 Worker PG test harnesses), `postgres_checkpointer.rs:60` (`MAX_THREAD_BYTES = 1024` + `node_attempts.rs:292,316`), `postgres_session.rs:40`, `scoped_applications.rs:32`, `application_pipeline.rs:550`, `node_events.rs:37`, `events.rs:91,7254-7306`, `parallel.rs:132,1010`, `parallel_checkpoint.rs:278`, `fanout_turn.rs:55`, `tool_pipeline_threads.rs:39`, `node_recovery_receipt.rs:63`, `node_recovery_runtime.rs:43`, `code_runtime.rs:650`, `code_trace.rs:79`, `code_recovery.rs:163`, `http_action.rs:767`, `http-action-invocation.schema.json:31`, `httpaction/contract.go:34,198`, `agent_code_trace.go:44`, `runtime_fanout_code_child.go:116`, `noderecovery/contract.go:288`, `codesandbox/contract.go:410`, `node-recovery-required.schema.json:42`, `executionchildscope/contract.go:195`, `limits.go:44`, `application_children.rs:160`, `application_activation.rs:96,143,150`, and Web `MAX_AGENT_PATH_TIERS = 6` / `MAX_HIERARCHY_DEPTH = 6` / `MAX_HIERARCHY_CALL_ID_LENGTH = 1024` / `nodeRecovery.ts:19` | `TestEmbeddedHistoriesHaveExpectedHeads` (`manifest_test.go:1733`); `TestAgentGraphCheckpointMigrationWidensThreadIDsTo1024` (`agent_graph_checkpoints_migration_test.go:52-69`); `TestParseInvocationBoundsAndIdentity` (`httpaction/frozen_test.go:168-179`); `TestHTTPActionInvocationThreadIDBoundIsExact` (`schemas_test.go:634-656`); `TestCurrentNodeRecoveryRoutePerThreadReadAndAuthorizationMatrix` (`node_recovery_test.go:121-122`); `TestCodeTracePhaseMetadataMatchesSignedFrameForAllLanguages` & `TestCodeTraceRejectsForgedFrameAndPayloadMetadata` (`agent_code_trace_test.go:65-78`); `TestFanoutCodeChildThreadAdmits1024BytesAndRefuses1025` (`runtime_fanout_code_child_contract_test.go`); `TestMemberPathSupportsSixTiersAndRefusesSevenTiers` (`executionchildscope/contract_test.go`); `TestNodeRecoveryStrictReceiptCanonicalVector` (`noderecovery/contract_test.go`); `TestWholeCodeContractsAndVisitBounds` (`codesandbox/contract_test.go`); `thread_identity_admits_810_byte_six_tier_thread_and_refuses_over_1024_bytes` (`postgres_checkpointer.rs:2298-2350`); `validates_1024_byte_graph_thread_ceiling` (`node_recovery_receipt.rs`); `code_trace_context_allows_1024_byte_graph_thread_and_rejects_1025` (`code_trace_tests.rs`); `activation_admits_1024_byte_thread_and_refuses_1025` (`code_runtime.rs` & `node_recovery_runtime_tests.rs`); `turn_authority_admits_1024_byte_root_thread_and_refuses_1025` (`fanout_turn_tests.rs`); `valid_original_visit_admits_1024_byte_thread_and_refuses_1025` (`code_recovery.rs`); `http_action_invocation_admits_1024_byte_thread_and_refuses_1025` (`http_action_tests.rs`); `nodeRecovery.test.ts` | 6-tier nested checkpoint, scope `member_path`, node recovery receipt/runtime, Code trace/runtime/recovery, fanout turn/child, HTTP action v3, and sandbox visit threads (`810B` 6x128B+UUID up to `1024B`) pass `CheckpointWriterAuthority::for_thread`, `SerializedCheckpoint::new`, schema/route validators, and `agentstate` DB constraints; `1025B` fails closed; 6-tier HITL/timeline paths project live and restore across reload. |
| **Resilience** | Synchronized contract bounds (`6/6/4/32/64/128/4 MiB`) + OpenAPI/Zod parity + `repos/agent_nesting.go:20-21` (`6` tiers, `32` hops) + `executionchildscope/contract.go:14-17,191-208` (`32` ancestors, `64` edges, `6` `member_path` tiers, `1024B`) + `runtime_saved_child_scope.go:257-266`; strict `ancestors` / `resolving` cycle refusal; Go `walkPipeline` `1 + childSummary.maxPipelineOffset` propagation across `Pipeline -> Agent -> Pipeline` boundaries (`composition.go:873-876`); Rust `collect_paths` `depth == MAX_PIPELINE_COMPOSITION_DEPTH` check before inline LLM `Parallel` branches (`pipeline/composition.rs:472-475`) | `TestBoundsMatchTheSharedContract` (`contract_test.go:18-59`); `TestRuntimeContractSchemasAndFixtures` (`schemas_test.go`); `TestDiamondPipelineAgentPipelineMemoizationEnforcesDepthBounds` (`composition_test.go:730-766`); `TestValidateCurrentApplicationNestingMatchesCurrentTierRules` (`agent_nesting_test.go`); `TestCaptureSavedChildCatalogSupportsSixTiersAndDiamondDeduplication` (`runtime_saved_child_scope_test.go`); `composition_bounds_match_the_shared_contract` (`materialization_tests.rs:1357-1391`); `admit_root_composition_admits_parallel_at_five_hops_and_refuses_six_hops` (`pipeline/composition.rs`); `depth_four_lets_subagents_nest_to_max_depth_and_refuses_depth_five` (`depth_model_tests.rs`) | Limit (`6` tiers/depth, `4` scopes/subagent depth, `32` hops, `64` edges) passes and limit+1 (`7`, `5`, `33`, `65`) fails closed before provider/model calls; inline `Parallel` at 5 saved hops admits while 6 saved hops (`depth == 6`) fails closed (`bound::PIPELINE_DEPTH`); `Pipeline -> Agent -> Pipeline` diamond depth bypass is closed; cycles fail with `BoundCycle` / `APPLICATION_COMPOSITION_INVALID`. |
| **Security** | Grant-isolated `AdmittedSubgraphCache` (`composition.rs:68-72`) and `bound_agent_subgraphs` / `bound_pipeline_subgraphs` keys `(application_id, version_id, effective_grant_digest, attachments)`; `PipelineHitlData::validate` calls `validate_pipeline_hitl_message` rejecting `\0`/disallowed control chars (`events.rs:4624`); fail-closed dropping of `parent_agent_path > 6` tiers without truncation | `diamond_reuses_admitted_subgraph_on_identical_grants_and_isolates_differing_grants` (`composition.rs:850-954`); `agent_diamond_isolates_differing_narrowed_grants` (`materialization_tests.rs:1939-2007`); `the_member_tier_counts_toward_six_agent_path_tiers` (`events.rs`); `hitlInterrupts.test.ts`; `toolActions.test.ts`; `timelineNormalization.helpers.test.ts` | Differing narrowed grants never share `Arc<AdmittedSavedPipeline>` or `AssembledApplication` (`!Arc::ptr_eq`, isolated `DelegationEvidence` & `refusal`); HITL control chars fail projection; paths `> 6` tiers are dropped whole across Main, Worker, and Web. |

## Recovery Guarantee Matrix (§2)

| Component × Phase | Class | Enforcing Code (`path:line`) | Proving Test |
|---|---|---|---|
| **Main × Admission** | **F — Typed failure** | `services/elitea-main/internal/domain/applicationcomposition/composition.go:37-56,538-893`; `repos/agent_nesting.go:19-23` | `TestDiamondDAGMemoizationAvoidsDoubleChargingHopsAndEnforcesDeepBranchBounds`, `TestDiamondPipelineAgentPipelineMemoizationEnforcesDepthBounds`, `TestValidateCurrentApplicationNestingMatchesCurrentTierRules` |
| **Worker × Admission** | **F — Typed failure** | `services/elitea-worker-rust/src/agents/pipeline/composition.rs:19-27,162-277`; `materialization.rs:94-390`; `application_tools.rs:3743-3965`; `pipeline.rs:3245-3465` | `diamond_reuses_admitted_subgraph_on_identical_grants_and_isolates_differing_grants`, `asymmetric_agent_diamond_deduplicates_hops_without_double_charging`, `agent_diamond_isolates_differing_narrowed_grants`, `pipeline_diamond_bind_avoids_exceeding_edge_traversal_cap` |
| **Worker / PostgreSQL × Checkpoint & HITL pause (6-tier)** | **R — Resume** | `services/elitea-main/migrations/agentstate/0017_widen_checkpoint_thread_ids_1024.sql`; `postgres_checkpointer.rs:60`; `postgres_session.rs:40`; `events.rs:91,106,4624,7254-7306`; `scoped_applications.rs:32-33`; `parallel.rs:132,1010`; `parallel_checkpoint.rs:278`; `tool_pipeline_threads.rs:39` | `TestAgentGraphCheckpointMigrationWidensThreadIDsTo1024`, `thread_identity_admits_810_byte_six_tier_thread_and_refuses_over_1024_bytes`, `the_nested_thread_bound_admits_1024_bytes_and_refuses_1025`, `six_tier_checkpoint_paths_and_1024_byte_threads_are_admitted_and_seven_refused`, `the_member_tier_counts_toward_six_agent_path_tiers` |
| **Main × Output delivery (6-tier HITL card)** | **R — Resume** | `services/elitea-main/internal/domain/executioninterrupt/limits.go:25,44`; `schemas/fanout-hierarchy.schema.json`; `api/openapi/v2.yaml:8442` | `TestExecutionInterruptLimitsMatchContractSchemas`, `TestRuntimeContractSchemasAndFixtures`, `TestFrontierBounds` |
| **Web × Output projection & reload (6-tier)** | **R — Resume** | `apps/elitea-web/src/features/chat-messages/lib/hitlInterrupts.ts:215`; `normaliseHitlInterrupts.ts:16`; `toolActions.ts:245`; `fanoutFrames.ts:80`; `timeline.constants.ts:17,21`; `executionInterruptCard.zod.ts:72` | `hitlInterrupts.test.ts`, `normalise.test.ts`, `toolActions.test.ts`, `timelineNormalization.helpers.test.ts`, `check-generated-client.mjs`, `check-spec-examples.mjs` |

## Tests Run

- **Go (`services/elitea-main`):**
  - `go test -c ./internal/api/v2/eliteacore && rm -f eliteacore.test` — **PASS**.
  - `go test -c ./internal/api/v2/applications && rm -f applications.test` — **PASS**.
  - `go vet ./...` — **PASS**.
  - `go test -race -count=1 ./internal/api/v2/applications/... ./internal/domain/applicationcomposition/...` — **PASS** (`applications` `1.376s`, `applicationcomposition` `1.478s`).
  - Earlier baselines: `841c2c5a8`: `oapi-codegen` idempotency (`git diff --exit-code -- internal/api/generated/api.gen.go` exit `0`) and `go test -race -count=1 ./internal/application/httpaction/... ./internal/runtimecontracts/... ./internal/api/v2/agentexecution/... ./internal/api/...` (**PASS** across `httpaction`, `runtimecontracts`, `agentexecution`, `api`, and all `internal/api/*` unit packages; `eliteacore` failed solely on `TestBlueprintsImportRoundTrip` because local `blueprints` fixtures are absent outside CI); `47092cdba`: `go test -race -count=1 ./internal/infra/db/repos/... ./internal/infra/storage/... ./internal/infra/db/migrate/... ./internal/domain/...` (**PASS**); `7bb7c8f20`: `~/go/bin/govulncheck ./...` (**PASS**, 0 vulnerabilities affecting code); `9663a405a`: `go test -race -count=1 ./internal/transport/... ./internal/application/...` (**PASS**).
- **Web (`apps/elitea-web`, Node `24.19.0` / npm `11.17.0`):**
  - `npm run typecheck` — **PASS**.
  - `npm run lint -- --deny-warnings` — **PASS** (`0` warnings, `0` errors across `7028` files in `7.0s`, covering `e2e/journeys/api/api.publish-subagents.spec.ts`).
  - Earlier baselines: `841c2c5a8`: `node scripts/check-generated-client.mjs` (`1395 files compared` OK); `7bb7c8f20`: `npx vitest run src/shared/lib/nodeRecovery.test.ts` (`1/1` file, `31 passed`), `style-ratchet-base` + `theme-gate` (`9` checks + `10-style-ratchet` PASS), `check-testid-namespace.mjs`, `i18n-backfill.mjs --check`, `check-stale-disclosure.mjs` (**PASS**); `9663a405a`: `check-spec-examples.mjs` (`288` examples), `npx vitest run src/features/chat-messages/lib/ src/entities/message/lib/ src/features/pipelines/lib/run-state-timeline/` (`50/50` files, `625 passed | 2 expected fail`), `npm audit --omit=dev` (`0` new advisories; `3` pre-existing high advisories on `ws` / `engine.io-client` / `socket.io-client`).
- **Rust (`libs/rust/agent-runtime`, `services/elitea-worker-rust`):**
  - `libs/rust/agent-runtime`: `cargo fmt --all -- --check` **PASS**; `cargo clippy --offline --lib --tests -- -D warnings` **PASS**; `cargo test --offline --lib -- graph::http_action delegation subagents application_activation fanout_budget` — **PASS**: `107 passed; 0 failed; 0 ignored; 1854 filtered out`.
  - `services/elitea-worker-rust`: `cargo fmt --all -- --check` **PASS**; `cargo clippy --offline --locked --lib --tests -- -D warnings` **PASS**; `cargo test --offline --locked --lib -- agents::pipeline::composition agents::pipeline_tests::fanout_effect_pg_tests` — **PASS**: `140 passed; 0 failed; 4 ignored; 3300 filtered out` (including `admit_root_composition_admits_parallel_at_five_hops_and_refuses_six_hops`; `postgres_a_parallel_three_agent_levels_down_is_refused_typed` compiled and skipped cleanly because `ELITEA_TEST_DATABASE_URL` is unset locally; the 4 ignored are `measure_*` benchmarks). Earlier baseline (`10a82b856`): full non-PG lib suite `3404 passed; 0 failed; 39 ignored; 0 measured; 0 filtered out`; `9663a405a`: `cargo deny --offline --all-features check advisories` — `advisories ok` (exit code `0`).

## Fixtures & Real-Browser Evidence

- **Unit/integration fixtures:** Go unit tests use in-memory `fakeSource` / `currentApplicationNestingQuerierStub` / `compositionFixture` maps; Rust uses `Routes(FrozenVersions)` / `Fixture` mocks; contracts & Web use canonical JSON Schema fixtures and synthetic message/interrupt/timeline wire payloads (Vitest).
- **Combined Wave 2 real-model disposable stack rehearsal (`w2rehearse`):** Verified live on disposable stack `w2rehearse` (`http://w2rehearse.localhost:18520/app/`, production profile `verify-profile [live containers]` `50 passed, 0 failed`), running shared migration `299`, tenant migration `256` (`1,2,118,119`), and agentstate migration `17` (`0017_widen_checkpoint_thread_ids_1024.sql`).
  - **Image identities & §3b binary checks:** `ghcr.io/elitea-ng/elitea-main:w2-rehearse` (`7252582e1ac43bd1327d4b9ed6bcdb08a46ad204f4cc43903e6bc498f32751b9`, `/elitea-main`), `ghcr.io/elitea-ng/elitea-worker-rust:w2-rehearse` (`f9fac9fc398932610b68915908bcecec113031543cdc55ac85cc206c5fee411e`, `/usr/local/bin/elitea-worker-rust`, verified `AdmittedSubgraphCache` `count=2`), and `ghcr.io/elitea-ng/elitea-web:w2-rehearse` (`ee2f1860514cf8210be983004bf5d9aa1c07adefd11ce666792c6ae154a2e740`, `/usr/share/nginx/html`).
  - **Browser acceptance + `page.reload()` (`admin@centry.user` via local OIDC, real model `global.openai.gpt-5.6-luna`):** Executed `Full Name Resolver` (`ID=9`, version `11`, `/app/chat/890`) and `Gate5 HITL history` (`ID=130`, version `137`, `/app/chat/891`), verified live HITL pause/decision & restored checkpoint transcripts across full browser reload with zero backend errors, then tore down stack `--volumes`.

## Follow-ups

- Re-run `TestBlueprintsImportRoundTrip` (with blueprints checkout) against PostgreSQL 18 on CI; `participant_composition_postgres_integration_test.go`, `agentstate_postgres_integration_test.go`, and Rust PostgreSQL tests run on CI against PostgreSQL 18.
