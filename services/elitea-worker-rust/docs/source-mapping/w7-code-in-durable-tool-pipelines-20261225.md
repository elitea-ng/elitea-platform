# `Code` Nodes in Saved-Agent & Fan-out Durable Tool Pipelines

| Item | Value |
| --- | --- |
| Date | 2026-12-25 |
| Branch | `feat/worker-code-in-durable-tool-pipelines` (base `affd0615e`) |
| Scope | Admit saved pipeline tools containing `type: code` nodes under root saved Agents (`/static-v1:`) and fan-out member Agents (`/pt1:`) over the existing `execution_saved_child_scopes` (`shared/0152`) minimal-privilege scope chain. |
| Components | Rust Worker (`services/elitea-worker-rust`), Docs (`services/elitea-worker-rust/docs/source-mapping`). |
| Migrations | Zero new SQL migrations; zero Go Main changes required (Go Main already accepts `agent_native` on `/static-v1:` and `/pt1:` with `CodeRecovery`/`CodeDebug`/`CodeWorkspace`/`PlatformBroker` narrowing and `SEC-PR2-01`). |

## Business behaviour and deliberate differences from the current platform

- **Admitted behaviour:**
  - Root non-pipeline saved Agents invoking a Code-only saved pipeline tool derive a `/static-v1:` lineage thread and bind a Main-registered `agent_native` `SavedChildScopeProvider` requesting only `CodeRecovery` (plus `CodeDebug`, `CodeWorkspace`, or `PlatformBroker` solely when declared by unowned Code nodes).
  - Fan-out (`Map` item / `Parallel` branch) member saved Agents invoking a saved pipeline tool with `type: code` nodes are admitted past `ToolPipelineCause::Code` at assembly time and bind a parent-chained `agent_native` scope provider on `/pt1:` with minimal-privilege purposes matching the member closure.
  - Non-pipeline `ScopedAgent` participants inside saved pipelines also bubble the four Code capability flags onto the enclosing `SavedChildHttpOwner`.
- **Deliberately unchanged / refused:**
  - `ToolPipelineCause::Code` enum variant, wire identifier, and fault formatting remain intact for wire compatibility and error-catalog continuity.
  - `durable_tool_refusal()` still refuses `ToolPipelineCause::Agent`; `durable_unsupported()` still refuses `Agent`, `has_static_interrupts`, non-empty `composition_definitions`, and `has_ordinary_applications`.
  - `SEC-PR2-01`, `NestedAgents`, `InSavedPipeline`, `ContainsParallel`, and `CodeBelowRoot` refusals remain unchanged.
  - Missing `saved_child_registrar` or `saved_http_owner` continues to leave `saved_child_scope_provider` as `None`, failing closed at compile/attempt time (`Scoped Code runtime authority is unavailable`).

## Changed paths

- **Rust Worker (`services/elitea-worker-rust`)**:
  - `src/agents/application_tools.rs`: introduce `ChildActionCapabilities` (`from_pipeline`, `merge`) carrying all six HTTP/DB/Code capability flags from `runtimes.saved_http_owner()` (or `PipelineDefinition` fallback) through `MaterializedApplicationTool`, `BuiltApplication`, `build_nested_toolset`, and `ScopedAgentMember` (`has_code_nodes`, `has_code_debug`, `has_code_workspace`, `has_platform_broker`); add `child_action_capabilities_propagates_minimal_code_flags_from_owner_and_definition`.
  - `src/agents/pipeline.rs`: propagate the four Code capability flags from `ScopedAgentMember` onto the enclosing `SavedChildHttpOwner` inside `bind_admitted_saved_pipeline` (`3530-3538`), matching `Pipeline` children.
  - `src/agents/pipeline/parallel_application_resolver.rs`: read the four Code capability flags from `ScopedAgentMember` in `rebind_saved_http_member` and pass `.with_code_capabilities(...)` alongside `.with_action_kinds(...)` (`357-387`).
  - `src/agents/application_pipeline.rs`: generalize `has_http_nodes_in_scope()` to `has_scoped_action_nodes_in_scope()` (`1550`) covering HTTP, DB, `has_unowned_code_nodes()`, and all six `SavedChildHttpOwner` flags across `checkpoint_thread_for_call`, `bind_durable_http_scope` (`1714`), and `invoke_child`; add `code_only_pipeline_tool_derives_static_thread_and_binds_minimal_scope_provider` and `durable_unsupported_still_refuses_agent_static_composition_and_ordinary`.
  - `src/agents/graph/compiler.rs`: remove only the `ToolPipelineCause::Code` branch from `durable_tool_refusal()` (`3522`), keeping `ToolPipelineCause::Agent`.
  - `src/agents/graph/http_action_tests.rs`: assert `code_def.durable_tool_refusal() == None` and keep `agent_def.durable_tool_refusal() == Some(ToolPipelineCause::Agent)`.
  - `src/agents/graph/code_runtime.rs` & `src/agents/graph/mod.rs`: `#[cfg(test)]` `scope_capturing_code_runtime` helper for in-process scope-binding tests (no production visibility change).
  - `src/agents/application_pipeline_tests.rs`: add `code_only_scope_binding_tests::{invoke_child_binds_code_only_scope_provider_on_static_thread, invoke_durable_binds_code_only_scope_provider_chained_to_parent_on_pt1_thread}`.
  - `src/agents/pipeline_fanout_effect_pg_tests.rs`: update the two Map/Parallel member Code-pipeline-tool tests (`postgres_a_map_item_agent_with_a_code_pipeline_tool_is_admitted_at_assembly`, `postgres_a_parallel_branch_agent_with_a_code_pipeline_tool_is_admitted_at_assembly`) to assert assembly succeeds past `ToolPipelineCause::Code` without firing model calls or creating `/pt1:` threads prior to execution.

## Tests run, counts, and skips

- `cargo fmt --all -- --check`: PASS.
- `cargo clippy --offline --all-targets --all-features -- -D warnings`: PASS (zero warnings in `elitea-worker-rust`; 2 pre-existing warnings in vendored `sqlx-postgres`).
- `cargo test --offline --locked agents::`: `2264 passed; 0 failed; 8 ignored` in lib tests (`4.23s`), `0 passed; 0 failed` across bin/integration test binaries (`agents::` filtered out).
  - All new/updated tests passed:
    - `agents::application_tools::pipeline_call_lineage_transport_tests::child_action_capabilities_propagates_minimal_code_flags_from_owner_and_definition`
    - `agents::application_pipeline::family_tests::code_only_pipeline_tool_derives_static_thread_and_binds_minimal_scope_provider`
    - `agents::application_pipeline::family_tests::durable_unsupported_still_refuses_agent_static_composition_and_ordinary`
    - `agents::application_pipeline_tests::code_only_scope_binding_tests::invoke_child_binds_code_only_scope_provider_on_static_thread`
    - `agents::application_pipeline_tests::code_only_scope_binding_tests::invoke_durable_binds_code_only_scope_provider_chained_to_parent_on_pt1_thread`
    - `agents::graph::http_action_tests::durable_tool_pipeline_with_http_nodes_is_admitted_for_fanout_members`
    - `agents::pipeline::saved_child_scope_provider::tests::saved_child_http_owner_requested_purposes_covers_all_six_purposes_minimal_privilege`
    - `agents::pipeline::saved_child_scope_provider::tests::saved_child_http_owner_requested_purposes_matches_action_kinds`
  - `cargo test --offline --locked --lib an_agent_member_with_an_unsupported_pipeline_tool_ends_as_its_precise_text`: `1 passed; 0 failed; 0 ignored`.
- **Skipped / not executed locally:**
  - 8 `#[ignore]` lib tests under `agents::` (3 requiring disposable PostgreSQL: `real_pg_a_durable_thread_re_enters_its_pending_node_and_runs_nothing_when_finished`, `preparation_failure_in_recovery_with_a_dispatch_row_stays_reconcile_with_an_accepted_receipt`, `preparation_failure_in_recovery_without_a_dispatch_row_settles_typed_once`; 5 measurement benchmarks under `fanout_effect_pg_tests` and `session_capacity_pg_tests`).
  - Environment-gated PostgreSQL tests in `pipeline_fanout_effect_pg_tests.rs` (including the two updated `postgres_a_map_item_agent_with_a_code_pipeline_tool_is_admitted_at_assembly` and `postgres_a_parallel_branch_agent_with_a_code_pipeline_tool_is_admitted_at_assembly` tests) return early when `ELITEA_TEST_DATABASE_URL` is unset; they execute against real PostgreSQL 18 in `ci-rust / Test with PostgreSQL 18` on PR.
  - Real sandbox container execution and browser E2E were not executed in this unit-level pass.

## Performance, Durability, Resilience & Security

| Property | Mechanism (`path:line`) | Proving Test | Measured Result |
| --- | --- | --- | --- |
| Performance | `ChildActionCapabilities` (`application_tools.rs:3702`) propagates 6 `Copy` booleans once at assembly time with zero extra RPCs or allocations; `SavedChildHttpOwner::requested_purposes` (`saved_child_scope_provider.rs:199`) requests only declared capability purposes. | `child_action_capabilities_propagates_minimal_code_flags_from_owner_and_definition`, `saved_child_http_owner_requested_purposes_covers_all_six_purposes_minimal_privilege` | In-process unit batch (`2264` tests) completed in `4.23s`. |
| Durability | `has_scoped_action_nodes_in_scope` (`application_pipeline.rs:1550`) ensures Code-only saved pipeline tools run on lineage-bound `/static-v1:` threads in `invoke_child` and reuse durable `/pt1:` threads with parent-chained `agent_native` scopes in `invoke_durable`. | `code_only_pipeline_tool_derives_static_thread_and_binds_minimal_scope_provider`, `invoke_child_binds_code_only_scope_provider_on_static_thread`, `invoke_durable_binds_code_only_scope_provider_chained_to_parent_on_pt1_thread` | Both `/static-v1:` (`parent == None`) and `/pt1:` (`parent.scope_id` chained) bind `CodeVisitScope` and complete in-process. |
| Resilience | Missing `saved_child_registrar` or `saved_http_owner` in `bind_durable_http_scope` (`application_pipeline.rs:1714`) leaves `saved_child_scope_provider` unset so `compiler.rs` fails closed; `durable_tool_refusal` (`compiler.rs:3522`) and `durable_unsupported` (`application_pipeline.rs:1623`) preserve refusals for `Agent`, static interrupts, composed children, and ordinary descendant scopes. | `code_only_pipeline_tool_derives_static_thread_and_binds_minimal_scope_provider`, `durable_unsupported_still_refuses_agent_static_composition_and_ordinary`, `durable_tool_pipeline_with_http_nodes_is_admitted_for_fanout_members` | Missing registrar/owner yields `saved_child_scope_provider().is_none()`; unsupported durable shapes remain refused. |
| Security | Strictly minimal-privilege purpose narrowing: plain Code emits `["code_recovery"]` only (never `nested_http`, `nested_db`, `code_debug`, `code_workspace`, or `platform_broker`); optional purposes are emitted and admitted only when explicitly declared. `SEC-PR2-01` and all existing composition/fan-out refusals stay intact; `ToolPipelineCause::Code` wire taxonomy stays intact. | `code_only_pipeline_tool_derives_static_thread_and_binds_minimal_scope_provider`, `invoke_child_binds_code_only_scope_provider_on_static_thread`, `invoke_durable_binds_code_only_scope_provider_chained_to_parent_on_pt1_thread`, `an_agent_member_with_an_unsupported_pipeline_tool_ends_as_its_precise_text` | Wire payloads assert `purposes == ["code_recovery"]` for plain Code and deny all undeclared purposes; optional Code flags admit only declared purposes and still deny `NestedHttp`/`NestedDb`. |

## Recovery Guarantees (§2)

| Component × Phase | Class | Enforcing Code (`path:line`) | Proving Test |
| --- | --- | --- | --- |
| Worker × assembly (`ChildActionCapabilities` / `rebind_saved_http_member` / `durable_tool_refusal`) | **F — Typed failure** | `application_tools.rs:3702`, `pipeline.rs:3530-3538`, `parallel_application_resolver.rs:357-387`, `compiler.rs:3522` | `child_action_capabilities_propagates_minimal_code_flags_from_owner_and_definition`, `durable_tool_pipeline_with_http_nodes_is_admitted_for_fanout_members` |
| Worker × tool call thread & scope binding (`invoke_child` / `invoke_durable` / `bind_durable_http_scope`) | **F — Typed failure** | `application_pipeline.rs:1550`, `application_pipeline.rs:1623`, `application_pipeline.rs:1714` | `code_only_pipeline_tool_derives_static_thread_and_binds_minimal_scope_provider`, `durable_unsupported_still_refuses_agent_static_composition_and_ordinary`, `invoke_child_binds_code_only_scope_provider_on_static_thread`, `invoke_durable_binds_code_only_scope_provider_chained_to_parent_on_pt1_thread` |
| Main × `RegisterSavedChildScope` & `RegisterOriginalCodeVisit` (unchanged) | **I — Idempotent retry** | Go Main `execution_child_scopes.go`, `code_source_definition.go` (unchanged) | Covered by existing Go Main unit and PG 18 integration tests; real-PG PR verification runs in `ci-rust / Test with PostgreSQL 18` |

## Follow-ups

1. Run `ci-rust / Test with PostgreSQL 18` on PR so the two updated `pipeline_fanout_effect_pg_tests.rs` admission tests execute against live PostgreSQL 18.
2. Add a live sandbox-backed integration/E2E check executing a real Code-only saved pipeline tool beneath both a root saved Agent and a Map/Parallel member Agent.
3. Add a direct `rebind_saved_http_member` unit test covering a constructed `ScopedAgent` participant once a lightweight `BuiltApplication` test fixture is available.
