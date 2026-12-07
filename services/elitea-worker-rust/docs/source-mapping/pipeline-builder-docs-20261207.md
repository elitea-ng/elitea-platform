# Multi-step token-efficient pipeline authoring & on-demand docs (Wave 4C, PR 3-D, 2026-12-07)

Source mapping for RFC §4 (`Multi-Step Token-Efficient Pipeline Authoring + On-Demand Docs`): zero schema bloat on non-pipeline turns, on-demand docs (`get_pipeline_docs` + `builder_ref` registration), tenant-scoped stateful draft sessions (`0258_pipeline_draft_sessions.sql`), and atomic multi-step DAG authoring (`draft_pipeline_init` -> `add_or_update_nodes` -> `connect_edges` -> `validate_pipeline_yaml` -> `save_pipeline` / `run_pipeline`).

## 1. Business behavior from the current platform & deliberate exclusions

Taken from current Elitea pipeline YAML authoring & execution contracts (`elitea-sdk` + Centry):
- Declarative YAML pipelines define `entry_point`, typed `state` channels (with reducers such as `append`), `interrupt_before` / `interrupt_after`, and graph `nodes` connected via `transition`, `routes` / `default_output`, `branches`, and `worker`.
- Admitted executable node types in replatform match [`libs/proto/contracts/pipeline-node-admission-v1.json`](../../../libs/proto/contracts/pipeline-node-admission-v1.json) and [`libs/proto/contracts/pipeline-node-settings-v1.json`](../../../libs/proto/contracts/pipeline-node-settings-v1.json) (`state_modifier`, `agent`, `llm`, `code`, `http`, `db`, `toolkit`, `mcp`, `decision`, `router`, `hitl`, `parallel`, `map`, `split_out`, `aggregate`, plus deprecated `printer`).
- Existing `internal_builder` (`elitea_core/builder`) tool group gating (`internalTools.ts`, `agent_chat.sql`, `start.go`, `capabilities_handler.go`) already exposes the unified `elitea_core/builder` toolkit without adding another form toggle.

Deliberately NOT ported (hard-refused by `pipelinelimits` and draft authoring):
- Legacy/unsupported node types listed in `pipeline-node-admission-v1.json#refused` (`loop`, `subworkflow`, `tool_caller`, `trigger`, `start`, `end`, `agent_node`).
- `hitl` / `interrupt_before` / `interrupt_after` on non-interactive `schedule` or `webhook` triggers.
- Inline credentials, auth headers, or `CREDENTIALS_VIA_FORM` secrets inside pipeline YAML (`checkSecrets` + `REDACTED_BY_TYPE`).
- Unbounded YAML expansion (alias bombs, excessive scalar bytes, deep nesting), unvalidated Jinja2/f-string template references (`{var}` or `__dunder__`), hallucinated toolkit/agent IDs, and direct writes without optimistic CAS or `builder_changesets` audit linkage.

## 2. Changed paths

- `services/elitea-main/migrations/tenant/0258_pipeline_draft_sessions.sql` — additive tenant-scoped `pipeline_draft_sessions` table (`TTL = 1h`, `revision 1..10000`, `jsonb` payload <= 1 MiB, actor + project indexes).
- `services/elitea-main/internal/infra/db/migrations/001_initial.sql` — baseline project-schema parity for `pipeline_draft_sessions`.
- `services/elitea-main/internal/infra/db/migrate/manifest_test.go` — tenant manifest head updated to `258`.
- `services/elitea-main/internal/domain/pipelinelimits/limits.go` & `node_admission_parity_test.go` — exported `RefusedNodeTypes()` (pinned against `pipeline-node-admission-v1.json#refused`) and `ValidGraphID()`.
- `services/elitea-main/internal/api/v2/mcp/pipeline_docs.go` & `pipeline_docs_test.go` — `get_pipeline_docs` lookup (`overview`, `state_and_mappings`, `example:etl`, `node:<type>`) and `RegisterBuilderRefDoc(...)` registration for `builder_ref`.
- `services/elitea-main/internal/api/v2/mcp/pipeline_draft_store.go` — `PipelineDraftStore`, `MemoryPipelineDraftStore`, `PostgresPipelineDraftStore` (`PipelineDraftTTL = 1h`, `MaxPipelineDraftRevision = 10000`, `MaxPipelineDraftDocBytes = 768 KiB`, atomic CAS + uniform `ErrDraftNotFound`).
- `services/elitea-main/internal/api/v2/mcp/pipeline_validate.go` — `PipelineDraftDoc`, canonical YAML rendering, bounded YAML re-parse (`pipelinelimits.Check`), state/reducer validation, parse-only Jinja2 + `{var}` + code delimiter validation, and topological cycle/reachability/fanout analysis.
- `services/elitea-main/internal/api/v2/mcp/pipeline_draft_execute.go` — handlers for `get_pipeline_docs`, `draft_pipeline_init`, `add_or_update_nodes`, `connect_edges`, `validate_pipeline_yaml`, `save_pipeline`, and `run_pipeline`.
- `services/elitea-main/internal/api/v2/mcp/builder_catalog.go`, `builder_execute.go`, `handler.go`, `internal_obo.go`, `builder_test.go` — tool schemas, OBO endpoint operation classifications (`read` / `build` / `run`), and wiring.
- `services/elitea-main/internal/api/v2/mcp/pipeline_draft_test.go` & `pipeline_draft_postgres_integration_test.go` — workflow, audit-linkage, bounds/amplification/secrets/authz matrix unit tests and Postgres CAS/TTL integration suite.

## 3. Verification summary (counts & skips)

Executed in `services/elitea-main` after the final Go edit:
- `go vet ./...`: exit 0.
- `govulncheck ./...`: exit 0 (0 vulnerabilities affecting repo code or imported packages; 1 unused module advisory reported).
- `node scripts/ci/check-legacy-runtime-name.mjs` (worktree root): exit 0 (`25551` tracked files clean).
- `go test -v -race -count=1`:
  - `./internal/domain/pipelinelimits`: 53 top-level tests (+ 35 subtests) PASS, 0 skipped.
  - `./internal/infra/db/migrate`: 15 top-level tests (+ 6 subtests) PASS, 15 skipped (`ELITEA_TEST_DATABASE_URL` unset).
  - `./internal/infra/db/migrations`: 2 top-level tests PASS, 0 skipped.
  - `./internal/api/v2/toolkits`: 202 top-level tests (+ 365 subtests) PASS, 46 skipped (`ELITEA_TEST_DATABASE_URL` unset).
  - `./internal/application/agentexecution`: 402 top-level tests (+ 293 subtests) PASS, 0 skipped (confirms internal-tool catalogue parity).
  - `./internal/api/v2/mcp`: 215 top-level tests (+ 222 subtests) PASS, 79 skipped (`ELITEA_TEST_DATABASE_URL` unset, including `TestPostgresPipelineDraftSessionsCASAndTTLSweep`).

## 4. Property guarantees (Performance / Durability / Resilience / Security)

| Property | Mechanism (`path:line`) | Proving test | Measured result |
| --- | --- | --- | --- |
| Performance | Bounded node batches (`maxBatchNodesPerCall = 16`, `MaxNodes = 128`), compact response budget (`maxAddOrUpdateNodesResponseChars = 1480`), zero schema injection on non-pipeline turns (`services/elitea-main/internal/api/v2/mcp/pipeline_validate.go:22-31`, `pipeline_draft_execute.go:23`, `builder_catalog.go`) | `TestGetPipelineDocsAndBuilderRefRegistration`, `TestMultiStepPipelineAuthoringWorkflowAndAuditTrail`, `TestUnifiedBuilderSchemasAndCatalog` | Docs average < 1.5 KB per topic; schema count = 12 unified builder tools; 0 pipeline bytes added to non-pipeline agent tool lists. |
| Durability | Tenant-scoped `pipeline_draft_sessions` (`0258_pipeline_draft_sessions.sql`), atomic `CompareAndSwap` on `revision = expected_revision` (`pipeline_draft_store.go:134-168`, `270-351`), bounded `PipelineDraftTTL = 1h` sweep (`pipeline_draft_store.go:19,353-379`), linked `builder_changesets` confirm + `audit.Event` (`pipeline_draft_execute.go:858-1174`) | `TestMultiStepPipelineAuthoringWorkflowAndAuditTrail`, `TestPipelineDraftBoundsAtomicityAmplificationSecretsAndAuthzMatrix`, `TestPostgresPipelineDraftSessionsCASAndTTLSweep` (PG-gated) | Stale revision returns `409 Conflict` without mutating stored nodes; save records confirmed changeset ID + audit event. |
| Resilience | Atomic batch rollback in `executeAddOrUpdateNodes` (`pipeline_draft_execute.go:211-480`) and `executeConnectEdges` (`544-763`), `MaxPipelineDraftDocBytes = 768 KiB` + `MaxPipelineDraftRevision = 10000` (`pipeline_draft_store.go:22-25`), `pipelinelimits.Check` YAML expansion bounds (`131072` nodes, `1 MiB` scalar, `64` depth), parse-only Jinja2/f-string/code checks (`pipeline_validate.go:475-660,662-887`), bounded outputs (`truncateUTF8`, `boundedStringsList`) | `TestPipelineDraftBoundsAtomicityAmplificationSecretsAndAuthzMatrix` (`refused_node_type_loop`, `hitl_on_schedule_trigger`, `http_timeout_over_30s`, `jinja_dunder_blocked`, `jinja_unclosed_tag`, `jinja_undeclared_var`, `fstring_undeclared_var`, `code_unbalanced_brace`, YAML alias bomb, batch-size 17, >128 total nodes, `422` start-unavailable preservation) | Every invalid batch leaves prior draft revision untouched; YAML alias bomb & limit+1 fail fast (`0.20s` total test runtime for full security matrix). |
| Security | Least-privilege OBO classes in `internal_obo.go` (`get_pipeline_docs`/`validate_pipeline_yaml` = `read`; `draft_pipeline_init`/`add_or_update_nodes`/`connect_edges`/`save_pipeline` = `build`; `run_pipeline` = `run`), project/actor ownership enforcement (`(project_id, user_id)` in `Get`/`CompareAndSwap`, uniform `404`/`ErrDraftNotFound` to prevent existence probing), `canMutatePipelineDraft` permission check (`pipeline_draft_execute.go:203-209`), parameterized `pgx` queries (`$1..$N`), raw-secret refusal (`REDACTED_BY_TYPE` / `checkSecrets`) | `TestPipelineDraftBoundsAtomicityAmplificationSecretsAndAuthzMatrix` (owner, foreign-project, other-user, unauthenticated, read-only member, token/OBO vs session, raw-secret refusal, hallucinated toolkit/agent rejection) | Cross-actor/foreign-project lookups return uniform `404` (`ErrDraftNotFound`); read-only and unauthenticated callers are denied before reading or mutating drafts. |

## 5. Recovery guarantee matrix (§2)

| Component × Phase | Guarantee | Enforcing code (`path:line`) | Proving evidence |
| --- | --- | --- | --- |
| Main × Admission / Tool catalog | **I** — Stateless read (`get_pipeline_docs`, `validate_pipeline_yaml`) and OBO capability checks fail closed without state mutation. | `internal_obo.go` (`endpointOperations`), `pipeline_draft_execute.go:26-40,797-856` | `TestUnifiedBuilderSchemasAndCatalog`, `TestPipelineDraftBoundsAtomicityAmplificationSecretsAndAuthzMatrix` |
| Main + PostgreSQL × Draft initialization & step edits (`init`, `add_or_update_nodes`, `connect_edges`) | **R** — Draft state persists in `pipeline_draft_sessions` with monotonic `revision` and `1h` sliding TTL; atomic batching + CAS ensures reconnecting clients resume from exact last valid `revision` or observe deterministic `409 Conflict`. | `0258_pipeline_draft_sessions.sql`, `pipeline_draft_store.go:134-168,202-351`, `pipeline_draft_execute.go:211-480,544-763` | `TestMultiStepPipelineAuthoringWorkflowAndAuditTrail`, `TestPipelineDraftBoundsAtomicityAmplificationSecretsAndAuthzMatrix` (`TestPostgresPipelineDraftSessionsCASAndTTLSweep` skipped without `ELITEA_TEST_DATABASE_URL`) |
| Main + PostgreSQL × `save_pipeline` audit & publish | **I / C** — Re-validates draft against live project invariants, records `builder_changesets` (`confirm`) + `audit.Event`, then marks draft saved; failed persist leaves version untouched. | `pipeline_draft_execute.go:858-1174`, `builder_changesets.go` | `TestMultiStepPipelineAuthoringWorkflowAndAuditTrail` |
| Main + Worker × `run_pipeline` handoff | **R / F** — Delegates through `runAgentToolWithObserver`; returns typed `422` refusal when execution runtime is unavailable (`builder_execute.go` redacts 5xx, so 422 preserves clear operator feedback). | `pipeline_draft_execute.go:1175-1298` | `TestPipelineDraftBoundsAtomicityAmplificationSecretsAndAuthzMatrix` |

## 6. Security review coverage (§3a)

- **Trust boundaries & identity**: Applies; actor & project derived from verified request auth/OBO context (`handler.go`, `internal_obo.go`), cross-validated against draft ownership.
- **Object-level authorization**: Applies & tested; full §3a matrix (owner, member, foreign-project, other user, unauthenticated, OBO scope) enforced in `Get` / `CompareAndSwap` / `canMutatePipelineDraft`.
- **Input, parsing & amplification**: Applies & tested; YAML size, expansion nodes/bytes/depth (`pipelinelimits.Check`), batch <= 16, graph <= 128, Jinja2/f-string/code parse-only bounds.
- **Injection & construction**: Applies & tested; parameterized `pgx` SQL only, no template evaluation (`parse-only`), no shell interpolation.
- **Egress & SSRF / Sandbox / Secrets**: Verified; `save_pipeline` & HTTP nodes checked via `checkSecrets`, `CREDENTIALS_VIA_FORM` preserved, hallucinated toolkit/agent names rejected when inventory is wired.
- **Dependency scan**: `govulncheck ./...` clean (0 active vulnerabilities).

## 7. Fixtures & browser / runtime gaps (honest status)

- All tests executed on this branch use synthetic in-memory draft stores (`MemoryPipelineDraftStore`) and Go `httptest`/stubbed application/toolkit executors.
- PostgreSQL persistence tests (`TestPostgresPipelineDraftSessionsCASAndTTLSweep` and sibling PG suites) were **not executed** locally because `ELITEA_TEST_DATABASE_URL` is unset.
- Real-browser (`elitea-web`) acceptance against a disposable real-model stack was **not executed** in this unit-level change; no UI files (`apps/elitea-web`) were modified because `internal_builder` (`elitea_core/builder`) was already registered in `internalTools.ts`.
