# Nested Saved Pipelines with Code via `execution_saved_child_scopes` (PR 2)

| Item | Value |
| --- | --- |
| Date | 2026-12-01 |
| Branch | `feat/nested-saved-code-scopes` (stacked on `fix/p5-etl-acceptance-bugs`) |
| Scope | Lift `pipeline.saved_code.nested` on the scoped execution path (`RegisteredSavedChildScopeProvider` over `execution_saved_child_scopes` / `0152`) so depth >= 2 saved pipelines with unowned Code nodes execute and recover across worker replacement — covering direct nesting (`root -> p1 -> p2 -> Code`) and both ETL fan-out shapes (`etl_job -> silver_clean -> per_batch (Map) -> batch_worker -> silver_batch (Code)` and `etl_job -> gold_build -> load_both (Parallel) -> load_pg/load_my -> load_postgres/load_mysql (Code)`). |
| Components | Go Main (`services/elitea-main`), Rust Worker (`services/elitea-worker-rust`), Docs (`services/elitea-worker-rust/docs/source-mapping`). |
| Migrations | Zero new SQL migrations (reuses `shared/0152` `execution_saved_child_scopes` and existing frozen saved-child capture ledger). |

## Business behaviour and deliberate differences from the current platform

- **Current-platform behaviour preserved:** Nested saved pipelines containing `type: code` nodes run end-to-end beneath an Agent root or nested Agent/Map/Parallel orchestration (`etl_job -> silver_clean -> per_batch -> batch_worker -> silver_batch`, `etl_job -> gold_build -> load_both -> load_pg/load_my -> load_postgres/load_mysql`, and direct `root -> p1 -> p2 -> Code`).
- **Deliberately not ported:**
  - Current-platform unbounded/unscoped child execution and ephemeral Arbiter task state are NOT ported: every nested Code visit runs through a claim-fenced, parent-chained `execution_saved_child_scopes` scope reference (`S1` `agent_graph` -> `S2` `map_item` / `parallel_branch`) with Main-verified frozen source authority (`RootSavedCodePolicy` vs fan-out-owned `SavedCodePolicy`).
  - Legacy unscoped continuations started before scoped ownership still emit `pipeline.saved_code.nested` (`PIPELINE_SAVED_CODE_NESTED`) via `refuse_unscoped_saved_code` (`services/elitea-worker-rust/src/agents/pipeline.rs:1376`) so `libs/go/faults/gate_test.go` stays green without fault regeneration.
  - Direct `type: code` Map/Parallel child pipelines remain refused (`graph.fanout.code_below_root`); only saved child pipelines (`type: agent`) invoked from Map workers or Parallel branches are admitted.

## Changed paths

- **Go Main (`services/elitea-main`)**:
  - `internal/infra/db/repos/execution_child_scopes.go` (M1 / `SEC-PR2-01` parent `MemberPath` ancestor allowance, node allowance, and non-pipeline parent restriction for `agent_native` under `RegisterSavedChild`)
  - `internal/infra/db/repos/code_source_definition.go` (M2 transient registered-scope error preservation)
  - `internal/infra/db/repos/code_sandbox_intent.go` (defense-in-depth `RootSavedCodePolicy` vs `SavedCodePolicy` routing)
  - `internal/infra/db/repos/execution_child_scopes_test.go` (`TestRegisterSavedChildBlocksBlockedParentMemberAndNarrowsCodePurposes`, `TestRegisterSavedChildParentMemberPathAndAgentNativeGuard`)
  - `internal/infra/db/repos/code_source_definition_test.go` (`TestReadOriginalCodeSourcePreservesTransientRegisteredScopeError`)
  - `internal/infra/db/repos/saved_code_child_real_path_postgres_integration_test.go` (`TestNestedSavedCodeParentChainedScopesRealPathPostgres`)
- **Rust Worker (`services/elitea-worker-rust`)**:
  - `src/agents/pipeline.rs` (W1 lift scoped `refuse_nested_saved_code`; W2 Code capability bubbling & fan-out member masking; W3 `root_source_identity` propagation)
  - `src/agents/application_pipeline.rs` (W2 `has_http_nodes_in_scope` blast-radius guard)
  - `src/agents/pipeline/composition.rs` (legacy-only `refuse_nested_saved_code` test naming/comment)
  - `src/agents/pipeline/saved_child_scope_provider.rs` (W2 minimal-privilege 6-purpose `SavedChildHttpOwner`; W5 longest `member_path` match)
  - `src/agents/graph/code.rs` (`debug()` and `has_workspace()` inspection helpers)
  - `src/agents/graph/compiler.rs` (W2 unowned Code helpers; W4 `registered_provider`-only propagation in `for_saved_code_use`; W9 fail-closed scoped Code compile check)
  - `src/agents/graph/code_attempt_remote.rs` (W6 pre-visit `resolve_saved_child_scope_for_code` retry/backoff/classification + safe `WARN` metadata)
  - `src/agents/graph/parallel_compiler.rs` & `parallel_compiler_tests.rs` (W7 descendant composition Code language collection)
  - `src/agents/session.rs` (W8 depth-agnostic `walk_child_frontier` Code frontier checks)
  - `src/agents/pipeline_scoped_tests.rs` (scoped assembly admission test for direct depth-2, ETL Map, and ETL Parallel shapes)
  - `src/agents/graph/node_recovery_saved_code_pg_tests.rs` (3 real-PG worker-kill recovery tests)

## Tests run, counts, and skips

- **Go unit & package suites (`go test -count=1 ./internal/infra/db/repos ./internal/domain/executionchildscope ./internal/infra/storage`):** PASS (`execution_child_scopes_test.go` incl. `TestRegisterSavedChildBlocksBlockedParentMemberAndNarrowsCodePurposes` and `TestRegisterSavedChildParentMemberPathAndAgentNativeGuard`, `code_source_definition_test.go` incl. `TestReadOriginalCodeSourcePreservesTransientRegisteredScopeError`, plus existing package tests; PG-backed integration tests in `repos` skip cleanly when `ELITEA_TEST_DATABASE_URL` is unset).
- **Go faults contract suite (`cd libs/go/faults && go test -count=1 ./...`):** PASS (`16` root `faults` tests incl. `TestGeneratedCodesAreCurrent`, `TestEveryRegisteredCodeIsUsed`, `TestLegacyCodesOnlyShrink`, plus `grpcrecover` `2`, `httperr` `1`, `logx` `3`).
- **Go real-PG 18 integration tests (`TestNestedSavedCodeParentChainedScopesRealPathPostgres|TestSavedChildCodeAtTheRootRegistersOnTheProductionPathPostgres|TestASavedChildSourceReadFailureIsRetryableNeverARefusalPostgres`):** `3 passed; 0 failed` (`0.44 s`, `0.31 s`, `1.71 s`) against isolated disposable DBs created/dropped via the local PG 18 instance.
- **Rust Worker scoped unit suite (`cargo test --offline --locked --lib -- ...` covering `saved_child_scope_provider`, `saved_code_child`, `composition`, `pipeline_tests::scoped_tests`, `code_remote::attempt`, `compiler::nested_saved_code_scope_tests`, `w7_saved_code_languages`, `nested_code_frontier_tests`):** `56 passed; 0 failed; 0 ignored` (`3360 filtered out`).
- **Rust Worker real-PG 18 recovery suite (`cargo test --offline --locked --all-features --lib -- saved_code_pg_tests --include-ignored --test-threads=1`):** `10 passed; 0 failed; 0 ignored` (`3802 filtered out`), covering 7 baseline root/map/parallel/reconcile tests plus `real_pg_depth2_direct_saved_code_executes_with_registered_scope_and_survives_crash`, `real_pg_etl_map_of_saved_code_registers_s1_to_s2_and_survives_worker_kill`, and `real_pg_etl_parallel_of_saved_code_registers_s1_to_s2_and_survives_worker_kill`.
- **Static & dependency gates:** `go vet ./...`, `govulncheck ./...` (`0` vulnerabilities in repository code or imported packages; 1 unused module vuln reported by Go toolchain), `cargo fmt --all -- --check`, `cargo clippy --offline --locked --all-targets -- -D warnings`, and `cargo-deny --offline --all-features check advisories` all pass.

## Performance, Durability, Resilience & Security

| Property | Mechanism (`path:line`) | Proving Test | Measured Result |
| --- | --- | --- | --- |
| Performance | Minimal-privilege purpose derivation (`saved_child_scope_provider.rs:189`) emits only the needed subset of `SavedChildPurpose` flags; `resolve_provider` selects longest matching `member_path` (`saved_child_scope_provider.rs:900`); `saved_code_languages` (`parallel_compiler.rs:690`) scans composition keys under the fan-out prefix in-memory without extra Main RPCs; concurrent S2 `parallel_branch` registrations execute in one bounded PostgreSQL query path without lock upgrade deadlocks. | `saved_child_http_owner_requested_purposes_covers_all_six_purposes_minimal_privilege`, `w7_saved_code_languages_collects_descendant_composition_definitions`, `TestNestedSavedCodeParentChainedScopesRealPathPostgres` | Concurrent `load_pg` + `load_my` S2 registrations succeed on PG 18 with zero deadlocks; unit/PG suite timings: Rust unit batch `0.72 s`, Rust PG batch `21.17 s`, Go PG test `0.58 s`. |
| Durability | Main preserves transient DB/dependency errors (`!errors.Is(err, scope.ErrDenied)`) unwrapped from `readRegisteredSavedChildUnderOriginalAccess` (`code_source_definition.go:63`) so `code_sandbox_intent.go` classifies them as retryable `Unavailable`; Worker attaches frozen `SavedChildRootIdentity` (`pipeline.rs:3425`), propagates `registered_provider` (`compiler.rs:687`), admits depth >= 2 Code frontier recovery (`session.rs:2101, 2159`), and retries transient `resolve_saved_child_scope_for_code` errors up to `main_deadline` before sandbox dispatch (`code_attempt_remote.rs:148, 1003`). | `TestReadOriginalCodeSourcePreservesTransientRegisteredScopeError`, `resolve_saved_child_scope_retries_transient_errors_and_classifies_exhaustion`, `w8_walk_child_frontier_admits_depth2_code_entry_and_parked_nodes`, `real_pg_depth2_direct_saved_code_executes_with_registered_scope_and_survives_crash`, `real_pg_etl_map_of_saved_code_registers_s1_to_s2_and_survives_worker_kill`, `real_pg_etl_parallel_of_saved_code_registers_s1_to_s2_and_survives_worker_kill` | Worker crash before terminal completion resumes without re-running completed Code nodes (`identities.len() == 2` direct, `4` ETL Map, `4` ETL Parallel); replacement Worker idempotently re-registers S2 without duplicate side effects. |
| Resilience | Compile-time fail-closed guard (`compiler.rs:2697, 2712`) rejects recovered scoped Code nodes lacking a `saved_child_scope_provider` while preserving C1 (`node_recovery == None && direct_tool_recovery == None`); bounded backoff on `resolve_saved_child_scope_for_code` (`code_attempt_remote.rs:1003`) respects `main_deadline` and classifies exhaustion as `DependencyUnavailable`; `has_http_nodes_in_scope` (`application_pipeline.rs:1463`) checks `has_http_nodes \|\| has_db_nodes` so Code-only tools do not accidentally flip to `agent_native` static threads. | `w9_bind_code_node_fails_closed_when_scoped_recovery_has_no_scope_provider`, `w4_for_saved_code_use_propagates_registered_provider_only_to_nested_children`, `scoped_assembly_admits_depth2_saved_code_and_etl_fanout_shapes` | Fail-closed compile error emitted when scoped provider missing; C1 unrecovered paths unaffected; bounded deadline retry verified. |
| Security | `SEC-PR2-01` / M1 enforces `parentMemberPathAllowed` across every ancestor segment of `parent.MemberPath` for all child kinds (`execution_child_scopes.go:282`), restricts parent-chained `agent_native` registrations strictly to valid non-pipeline parents via `savedChildIsPipeline` (`execution_child_scopes.go:286`), and requires `parent.AllowsNode(request.Family.NodeID)` for graph/fan-out kinds (`execution_child_scopes.go:289`); `code_sandbox_intent.go:237, 282` routes ONLY `decodeFanoutCodeChildScope` to `SavedCodePolicy` and forces `RootSavedCodePolicy` (asserting `type == "code"` and `!owned[node]` on frozen `source.Instructions`) for both `"null"` and `scope.Reference`; Worker masks `is_fanout_owned_node` entries to `allowed_node_ids: BTreeSet::new()` in parent `owner.members` (`pipeline.rs:3299`), picks longest `member_path` for same-named `delegate/delegate` agents (`saved_child_scope_provider.rs:900`), strips child `CodeRecovery` under HTTP-only S1, and logs only safe identifiers (`WARN` omits URLs/secrets/payloads). | `TestRegisterSavedChildBlocksBlockedParentMemberAndNarrowsCodePurposes`, `TestRegisterSavedChildParentMemberPathAndAgentNativeGuard`, `TestNestedSavedCodeParentChainedScopesRealPathPostgres`, `root_agent_provider_picks_longest_matching_member_path_for_same_named_nested_agents`, `masked_fanout_member_denies_visit_while_unmasked_parent_allows_registration` | Negative matrix proves: blocked parent member refused across all kinds; pipeline parent and blocked fan-out `ScopedAgent` refused for `agent_native` while unblocked `ScopedAgent` is admitted; HTTP/DB/Map-owned node IDs refused by `RootSavedCodePolicy`; child requesting `CodeRecovery` under HTTP-only S1 stripped & refused at visit time; foreign actor/project refused (`ErrDenied`). |

## Recovery Guarantees (§2)

| Component × Phase | Class | Enforcing Code (`path:line`) | Proving Test |
| --- | --- | --- | --- |
| Main × admission (`RegisterSavedChildScope` parent-chained S1 -> S2) | **I — Idempotent retry** | `execution_child_scopes.go:282-291`, `execution_child_scopes.go:407` | `TestRegisterSavedChildBlocksBlockedParentMemberAndNarrowsCodePurposes`, `TestRegisterSavedChildParentMemberPathAndAgentNativeGuard`, `TestNestedSavedCodeParentChainedScopesRealPathPostgres` |
| Main × Code visit / intent (`RegisterOriginalCodeVisit`, `RegisterOriginalCodeIntent`, source resolution) | **I — Idempotent retry** | `code_source_definition.go:63-68`, `code_sandbox_intent.go:237, 282` | `TestReadOriginalCodeSourcePreservesTransientRegisteredScopeError`, `TestNestedSavedCodeParentChainedScopesRealPathPostgres` |
| Worker × compilation (`bind_code_node` & `for_saved_code_use`) | **F — Typed failure** | `compiler.rs:687`, `compiler.rs:2697-2712` | `w4_for_saved_code_use_propagates_registered_provider_only_to_nested_children`, `w9_bind_code_node_fails_closed_when_scoped_recovery_has_no_scope_provider` |
| Worker × pre-dispatch Code scope resolution (`resolve_saved_child_scope_for_code`) | **I — Idempotent retry** | `code_attempt_remote.rs:148`, `code_attempt_remote.rs:1003` | `resolve_saved_child_scope_retries_transient_errors_and_classifies_exhaustion` |
| Worker × depth >= 2 saved Code & ETL Map/Parallel recovery (`walk_child_frontier` + checkpoint) | **R — Resume** | `pipeline.rs:3262, 3425`, `session.rs:2101, 2159`, `parallel_compiler.rs:690` | `w8_walk_child_frontier_admits_depth2_code_entry_and_parked_nodes`, `real_pg_depth2_direct_saved_code_executes_with_registered_scope_and_survives_crash`, `real_pg_etl_map_of_saved_code_registers_s1_to_s2_and_survives_worker_kill`, `real_pg_etl_parallel_of_saved_code_registers_s1_to_s2_and_survives_worker_kill` |

## Fixture provenance & live browser status

- **Fixtures:** All Go and Rust PostgreSQL integration tests created temporary isolated databases on the local PG 18 test instance, ran repository schema migrations, and inserted synthetic frozen application snapshots / executions via domain/repo fixtures (`IsolatedPostgres`, `TestScopeRegistrar`, `ClaimBoundSandboxAuthority::original_code_visit_conformance_fixture`). No production or shared app database rows were read or modified.
- **Real-browser evidence:** Pending coordinator full-stack rehearsal pass (combined `p5etl` stack build + live browser execution of `etl_job` / depth >= 2 saved Code with reload).

## Follow-ups

1. Run the coordinator disposable stack build and real-browser acceptance pass for `etl_job` (Map + Parallel saved Code branches) and depth-2 nested saved Code with page reload.
2. Remove `refuse_nested_saved_code` once legacy unscoped pre-scope continuations age out and fault regeneration retires `PIPELINE_SAVED_CODE_NESTED`.
