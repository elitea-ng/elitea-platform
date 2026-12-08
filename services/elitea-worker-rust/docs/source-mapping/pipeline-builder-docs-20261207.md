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
  - `./internal/api/v2/mcp`: 216 top-level tests (+ 224 subtests) PASS, 79 skipped (`ELITEA_TEST_DATABASE_URL` unset, including `TestPostgresPipelineDraftSessionsCASAndTTLSweep`).

## 4. Property guarantees (Performance / Durability / Resilience / Security)

| Property | Mechanism (`path:line`) | Proving test | Measured result |
| --- | --- | --- | --- |
| Performance | Bounded node batches (`maxBatchNodesPerCall = 16`, `MaxNodes = 128`), compact response budget (`maxAddOrUpdateNodesResponseChars = 1480`), paginated toolkit/app lookup beyond 100 entries (`maxLookupPageSize = 100`, `maxLookupPages = 20`), zero schema injection on non-pipeline turns (`services/elitea-main/internal/api/v2/mcp/pipeline_validate.go:22-31`, `pipeline_draft_execute.go:22-27`, `builder_catalog.go`) | `TestGetPipelineDocsAndBuilderRefRegistration`, `TestMultiStepPipelineAuthoringWorkflowAndAuditTrail`, `TestSavePipelineConcurrentRaceAndW4C04BoundsAndPagination`, `TestUnifiedBuilderSchemasAndCatalog` | Docs average < 1.5 KB per topic; schema count = 12 unified builder tools; 0 pipeline bytes added to non-pipeline agent tool lists. |
| Durability | Tenant-scoped `pipeline_draft_sessions` (`0258_pipeline_draft_sessions.sql`), atomic `CompareAndSwap` / `CompareAndSwapWithTarget` (`pipeline_draft_store.go:135-189`, `291-394`), pre-mutation atomic draft claim + fingerprint-deduplicated `builder_changesets` confirm + target `application_id`/`version_id` persistence (`pipeline_draft_execute.go:911-1264`), bounded `PipelineDraftTTL = 1h` sweep (`pipeline_draft_store.go:19,396-422`) | `TestMultiStepPipelineAuthoringWorkflowAndAuditTrail`, `TestSavePipelineConcurrentRaceAndW4C04BoundsAndPagination`, `TestPostgresPipelineDraftSessionsCASAndTTLSweep` (PG-gated) | Stale revision returns `409 Conflict` without mutating stored nodes; 8 concurrent `save_pipeline` calls yield 1 save + 7 `409` conflicts; post-save CAS errors surface explicitly; saved IDs resolve via `run_pipeline(draft_id)`. |
| Resilience | Atomic batch rollback in `executeAddOrUpdateNodes` (`pipeline_draft_execute.go:214-460`) and `executeConnectEdges` (`589-815`), fail-closed toolkit/agent lookup (`486-550`), `MaxPipelineDraftDocBytes = 768 KiB` + `MaxPipelineDraftRevision = 10000` (`pipeline_draft_store.go:22-25`), `pipelinelimits.Check` YAML expansion bounds (`131072` nodes, `1 MiB` scalar, `64` depth), parse-only Jinja2 (including `{# ... #}` comment skip + filter args/trailing expression checks) + Python triple-quoted code delimiter checks (`pipeline_validate.go:476-688,1209-1275`), bounded `run_pipeline` outputs (`maxRunPipelineOutputRunes = 16384`, `pipeline_draft_execute.go:26,1370-1399`) | `TestPipelineDraftBoundsAtomicityAmplificationSecretsAndAuthzMatrix`, `TestSavePipelineConcurrentRaceAndW4C04BoundsAndPagination` | Every invalid batch leaves prior draft revision untouched; filter-arg & trailing undeclared vars fail `R_JINJA_VAR`; >16 KiB output sets `truncated: true`; toolkit lookup errors fail closed. |
| Security | Least-privilege OBO classes in `internal_obo.go` (`get_pipeline_docs`/`validate_pipeline_yaml` = `read`; `draft_pipeline_init`/`add_or_update_nodes`/`connect_edges`/`save_pipeline` = `build`; `run_pipeline` = `run`), target `agent_type` verification preventing classic-agent overwrite (`pipeline_draft_execute.go:1032-1048`), project/actor ownership enforcement (`(project_id, user_id)` in `Get`/`CompareAndSwap`, uniform `404`/`ErrDraftNotFound`), `canMutatePipelineDraft` permission check (`pipeline_draft_execute.go:206-212`), parameterized `pgx` queries (`$1..$N`), raw-secret refusal (`CREDENTIALS_VIA_FORM` on init/add/connect/save/run) | `TestPipelineDraftBoundsAtomicityAmplificationSecretsAndAuthzMatrix` (owner, foreign-project, other-user, unauthenticated, read-only member, token/OBO vs session, classic-agent save refusal, connect-edges secret refusal, hallucinated toolkit/agent rejection) | Cross-actor/foreign-project lookups return uniform `404` (`ErrDraftNotFound`); read-only and unauthenticated callers are denied before reading or mutating drafts. |

## 5. Recovery guarantee matrix (§2)

| Component × Phase | Guarantee | Enforcing code (`path:line`) | Proving evidence |
| --- | --- | --- | --- |
| Main × Admission / Tool catalog | **I** — Stateless read (`get_pipeline_docs`, `validate_pipeline_yaml`) and OBO capability checks fail closed without state mutation. | `internal_obo.go` (`endpointOperations`), `pipeline_draft_execute.go:29-42,850-909` | `TestUnifiedBuilderSchemasAndCatalog`, `TestPipelineDraftBoundsAtomicityAmplificationSecretsAndAuthzMatrix` |
| Main + PostgreSQL × Draft initialization & step edits (`init`, `add_or_update_nodes`, `connect_edges`) | **R** — Draft state persists in `pipeline_draft_sessions` with monotonic `revision` and `1h` sliding TTL; atomic batching + CAS ensures reconnecting clients resume from exact last valid `revision` or observe deterministic `409 Conflict`. | `0258_pipeline_draft_sessions.sql`, `pipeline_draft_store.go:135-189,223-394`, `pipeline_draft_execute.go:214-460,589-815` | `TestMultiStepPipelineAuthoringWorkflowAndAuditTrail`, `TestPipelineDraftBoundsAtomicityAmplificationSecretsAndAuthzMatrix` (`TestPostgresPipelineDraftSessionsCASAndTTLSweep` skipped without `ELITEA_TEST_DATABASE_URL`) |
| Main + PostgreSQL × `save_pipeline` audit & publish | **I / C** — Pre-mutation atomic draft CAS serializes concurrent saves, re-validates target `agent_type` and live invariants, links fingerprint-deduplicated `builder_changesets` + `audit.Event`, then persists target `application_id`/`version_id` via `CompareAndSwapWithTarget` (with explicit error handling on `casErr`). | `pipeline_draft_execute.go:911-1264`, `pipeline_draft_store.go:146-189,302-394`, `builder_changesets.go` | `TestMultiStepPipelineAuthoringWorkflowAndAuditTrail`, `TestSavePipelineConcurrentRaceAndW4C04BoundsAndPagination` |
| Main + Worker × `run_pipeline` handoff | **R / F** — Resolves persisted `application_id`/`version_id` from `pipeline_draft_sessions`, delegates through `runAgentToolWithObserver`, bounds returned output to 16 KiB runes, and returns typed `422` refusal when execution runtime is unavailable. | `pipeline_draft_execute.go:1266-1403` | `TestMultiStepPipelineAuthoringWorkflowAndAuditTrail`, `TestPipelineDraftBoundsAtomicityAmplificationSecretsAndAuthzMatrix`, `TestSavePipelineConcurrentRaceAndW4C04BoundsAndPagination` |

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

---

## 8. Addendum — Wave 4 Live Rehearsal Fixes & Verification (2026-12-08)

### Changes Applied (`dad882225`, `5ceb5778f`, `4c7e782fc`, `5e71f5167`)
- `services/elitea-main/internal/api/v2/mcp/pipeline_draft_execute.go`: Fixed `positiveIDFromResponse` and `extractCreatedVersionID` to accept stringified numeric IDs from `internalCreateApplication`/`internalCreateVersion` (resolving `application_id: 0, version_id: 0` on `save_pipeline`); added fail-closed `linkPipelineReferencedAgents` (requires `models.applications.application_relation.patch`, checks existing `entity_tool_mapping`, and invokes `internalUpdateAgentRelation` for referenced `type: agent` nodes).
- `services/elitea-main/internal/api/v2/mcp/pipeline_docs.go`: Aligned `node:llm` / `example:etl` to `task:` (instead of `prompt:`), `node:printer` to `printer:` (instead of `text:`), `node:code` / `example:etl` to read `elitea_state`, return expression values (no top-level `return`), and set `structured_output: true` when unpacking dict outputs into typed state keys.
- `services/elitea-main/internal/api/v2/mcp/pipeline_validate.go`: Added `R_LLM_INPUT_MAPPING_KEY`, `R_PRINTER_INPUT_MAPPING_KEY`, top-level Python `return` rejection in `validateCodeSyntax`, and `W_CODE_STRUCTURED_OUTPUT` warning for multi-output `code` nodes missing `structured_output: true`.
- `services/elitea-main/internal/api/v2/mcp/handler.go` & tests (`pipeline_draft_test.go`, `pipeline_docs_test.go`): Added `pipelineAgentLookup` test hook and tests covering string ID parsing, key allowlists, Python top-level `return`, `W_CODE_STRUCTURED_OUTPUT`, and fail-closed agent auto-linking.

### Verification (After Final Edit)
- Go checks: `gofmt -l internal/api/v2/mcp/` clean; `go test -race ./internal/api/v2/mcp/...` **PASS** (`4.458s`).
- Combined `elitea-main:w4-verify` image (`sha256:3b65792d...`, ARM64, binary-check `W_CODE_STRUCTURED_OUTPUT`: `1`) + live browser & DB verification on disposable `w4verify` stack:
  - Built, validated, and saved multi-node pipelines via `Elitea Builder` (`Sonnet 5.5` & `gpt-5.4`): `Wave 4 Support Router Pipeline` (`app=3, ver=3`), `Wave 4 Multi-Stage Research Pipeline` (`app=4, ver=4`), and `Wave 4 Support Router Pipeline v2` (`app=5, ver=5`, `linked_agents: ["w3a-saved-analyst"]` persisted in `p_1.entity_tool_mapping`).
  - Executed `Wave 4 Support Router Pipeline v2` end-to-end across BOTH branches in live chat:
    - `critical` branch (`/app/chat/27`): `classify_ticket` (LLM) -> `route_by_urgency` (Router) -> `handle_critical` (saved Agent `w3a-saved-analyst` on `gpt-5.4`) -> `print_resolution` (SEV-1 outage resolution).
    - `standard` branch (`/app/chat/32`): `classify_ticket` (LLM) -> `route_by_urgency` (Router) -> `format_standard` (Pyodide Python Code node with `elitea_state` + `structured_output: true`) -> `print_resolution` (completed cleanly with zero Worker errors).
