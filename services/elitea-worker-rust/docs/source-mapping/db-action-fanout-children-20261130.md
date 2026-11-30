# DB Action Node Inside Parallel & Map Fan-Out Children (T-5E step 5e-4)

| Item | Value |
| --- | --- |
| Date | 2026-11-30 |
| Branch | `feat/5e4-db-action-fanout-children` (based on `origin/main` `d712fad35`) |
| Design | `services/elitea-worker-rust/docs/source-mapping/http-action-fanout-children-20261129.md` (`5d-3` pattern) & `services/elitea-worker-rust/docs/source-mapping/db-action-node-admitted-20261129.md` (`5e-3` baseline) |
| Scope | Admit `type: db` inside `Parallel` branches, `Map` workers, saved child pipelines (`gold_build.yaml` -> `load_postgres.yaml` / `load_mysql.yaml`, `bronze_ingest.yaml`), and durable Agent pipeline tools (`agent_native`), bound to Main's `execution_saved_child_scopes` (`0152`, `SavedChildPurpose::NestedDb`, zero new SQL migrations). |
| Components | Shared contracts (`libs/proto/contracts`), Go Main (`services/elitea-main`), Rust Worker (`services/elitea-worker-rust`), Web pipeline editor (`apps/elitea-web`), and docs. |

## Business behaviour and architecture

Step `5e-3` admitted `type: db` at the pipeline root while keeping `Parallel`/`Map` fan-out children and durable Agent pipeline tools refused until child-scope verification and saved-child `db_action_snapshot` freeze/materialization were wired. Step `5e-4` lifts those refusals end to end across all four layers by plugging `SavedChildPurpose::NestedDb` directly into the `5d-3` `execution_saved_child_scopes` (`0152`) architecture with zero new SQL migrations:

1. **Shared contract**:
   - `libs/proto/contracts/pipeline-fanout-child-families-v1.json` adds `"db"` to both `parallel_branch` (`["agent","code","db","http","llm"]`) and `map_worker` (`["agent","code","db","http","llm","state_modifier"]`).
2. **Go Main (`services/elitea-main`)**:
   - `internal/domain/executionchildscope/contract.go` adds `NestedDB Purpose = "nested_db"` alongside `NestedHTTP` (updating `Valid()` and purpose-list cap from 5 to 6).
   - `internal/infra/db/repos/execution_child_scopes.go` preserves monotonic non-widening purpose intersection and per-`(execution_id, generation)` `pg_advisory_xact_lock`, proved for `NestedDB` in `execution_child_scopes_test.go`.
   - `internal/infra/storage/runtime_saved_child_scope.go` admits direct `parallel_branch` and `map_item` `type: db` edges alongside `type: http` (bounded by `max_items` / `maxFanoutChildren` and single-segment `p1:`/`m1:` child threads), and `internal/runtimecomposition/code_consumers.go` enables `scope.NestedDB` whenever DB actions are enabled.
   - **Saved-child `db_action_snapshot` freeze & materialization**:
     - `internal/infra/storage/runtime_application_version.go` adds `WithDBActionRules(loader dbaction.RuleLoader)` (wired in `internal/runtimecomposition/composition.go`), strips any incoming `http_action_snapshot` and `db_action_snapshot` before computing `definitionSHA256` and calling `CaptureFrozenSavedChildVersion` (keeping `execution_captured_definitions` strictly pre-secret and `db_action_snapshot`-free), and freezes `db_action_snapshot` strictly for `(authorization.ResourceProjectID, actorID, int64(applicationID), int64(versionID))` before calling `MaterializeCurrentApplicationVersion`.
     - `internal/infra/storage/configurations_materializer.go` extends `MaterializeCurrentApplicationVersion` with `(applicationID, versionID int64)` and redeems `version["db_action_snapshot"]` strictly for `(projectID, actorID, applicationID, versionID)` via `materializeDBActionSnapshot` (strict flat SQL config allowlist, `CurrentFrozenConfigurationMarker`, `configuration_type == "sql"`, `configuration_project_id == projectID`, sealed vault `password` unsecret only).
   - `internal/domain/pipelinelimits/{limits.go,db_nodes.go,node_settings.go}` lifts `type: db` fan-out refusal inside `Parallel` and `Map`, enforces Map `item`/`index`/`broadcast` rules on `statements[*].params[*].from` and `input`, and enforces C4 `node_errors` isolation on owned fan-out DB children.
3. **Rust Worker (`services/elitea-worker-rust`)**:
   - `src/agents/pipeline/saved_child_scope_provider.rs` adds `SavedChildPurpose::NestedDb` (`"nested_db"`), routed through `RegisteredSavedChildScopeProvider`, `RootAgentSavedChildScopeProvider`, and `CompositeSavedChildScopeProvider`; `bind_admitted_saved_pipeline` includes `db_node_ids()` in saved-child owner closure (`SavedChildHttpOwner`), and `parallel_application_resolver.rs` / `application_pipeline.rs` declare `SavedChildPurpose::NestedDb`.
   - `src/agents/graph/db_action_runtime.rs` adds `DbActionAttempt::with_saved_child_scope(provider, require_scope_ref)` with bounded pre-dispatch retry (`resolve_scope_ref_with_retry` on `DependencyUnavailable` within `attempt = 0`), failing closed (`AuthorizationDenied`, 0 DB dials) when `require_scope_ref` is true and the provider is absent or denied. `activation_id`, `<marker_table>` `effect_id`, and `DbSessionJournal` (`d1:` thread key) bind the exact child thread (`p1:`/`m1:`/`/pt1:`) so concurrent branches/items never collide.
   - `src/agents/graph/{parallel_compiler.rs,map_compiler.rs,compiler.rs}` admits `OwnedBranch::Db(Box<DbChild>)` behind `RecoverableNode` + `DbBranchNode` (isolating Class C `UnknownExternalEffect` to that single child with `support_ref` + `WARN` fault so sibling branches/items complete) and lifts `FanoutChildRefusal::Db` and `ToolPipelineCause::Db`.
   - `src/agents/{pipeline.rs,ordinary.rs,application_tools.rs,application_pipeline.rs}` & `src/state/{postgres_checkpointer.rs,postgres_checkpointer/node_attempts.rs,postgres_session.rs}` verify saved-child `db_action_snapshot` strictly against `(claimed_project_id, child_application_id, child_version_id)` via `snapshot.verify_scope(...)`, and propagate the single shared per-execution 4-permit `DbConnectionLimits` semaphore (`Arc<Semaphore>` inside `LiveDbActionExecutor`), worker-wide 32-permit semaphore, claim-fenced `DbSessionJournal`, and `SavedChildScopeProvider` into every nested `Parallel`, `Map`, saved-child pipeline, and durable Agent pipeline tool.
4. **Web Pipeline Editor (`apps/elitea-web`)**:
   - Lifts `Parallel`/`Map` fan-out refusal for `type: db` (`graphExtensions.types.ts`, `graphParallel.helpers.ts`, `graphParallelAdmission.helpers.ts`, `graphMapAdmission.helpers.ts`, `graphDbAdmission.helpers.ts`, `graphAdmission.nodeReads.ts`, `nodeSettings.helpers.ts`), enforces Map `item`/`index`/`broadcast` binding checks on DB `statements[*].params[*].from`, and enforces C4 `node_errors` isolation on owned DB fan-out children while staying within the 400-line file budget (`nodeSettings.helpers.ts`: 396 lines).

## No feature flags & no new SQL migrations

- No feature flag was added. `db` fan-out admission is governed solely by `libs/proto/contracts/pipeline-fanout-child-families-v1.json` across Go, Rust, and Web.
- Zero SQL migrations were added or modified; `NestedDb` reuses `execution_saved_child_scopes` (`0152`) directly.

## ETL acceptance fixture verification

Verified without modifying any fixture file (`db_action_tests::etl_acceptance_fixtures_parse_with_db_nodes`):
- `scripts/acceptance/etl/pipelines/gold_build.yaml`: parses cleanly with `Parallel` fan-out invoking `load_postgres` and `load_mysql` saved children.
- `scripts/acceptance/etl/pipelines/load_postgres.yaml`: parses cleanly with `type: db` write node (`statements`, `<marker_table>`, typed params).
- `scripts/acceptance/etl/pipelines/load_mysql.yaml`: parses cleanly with `type: db` write node (`statements`, `<marker_table>`, typed params).
- `scripts/acceptance/etl/pipelines/bronze_ingest.yaml`: parses cleanly with `Map` fan-out and `type: db` node.

## Changed paths

- **Shared contract & faults gate**:
  - `libs/proto/contracts/pipeline-fanout-child-families-v1.json`
  - `libs/go/faults/legacy-codes.txt` (shrank by 5 non-fault `SavedChildPurpose` wire-name entries after renaming `as_str` -> `wire_name`)
- **Go Main (`services/elitea-main`)**:
  - `internal/domain/executionchildscope/{contract.go,contract_test.go}`
  - `internal/domain/pipelinelimits/{db_nodes.go,db_nodes_test.go,fanout_families_test.go,limits.go,node_settings.go}`
  - `internal/infra/db/repos/{execution_child_scopes.go,execution_child_scopes_test.go}`
  - `internal/infra/storage/{configurations_materializer.go,db_action_materializer_test.go,runtime_application_definition_test.go,runtime_application_version.go,runtime_http_action_test.go,runtime_saved_child_capture_test.go,runtime_saved_child_scope.go,runtime_saved_child_scope_test.go}`
  - `internal/runtimecomposition/{code_consumers.go,code_consumers_config_test.go,composition.go}`
- **Rust Worker (`services/elitea-worker-rust`)**:
  - `src/agents/{application_pipeline.rs,application_tools.rs,native_runtime.rs,ordinary.rs,pipeline.rs}`
  - `src/agents/pipeline/{composition.rs,parallel_application_resolver.rs,saved_child_scope_provider.rs,saved_code_child_tests.rs}`
  - `src/agents/graph/{compiler.rs,db_action_runtime.rs,db_action_tests.rs,fanout_families_parity_tests.rs,map_compiler.rs,parallel_cards_tests.rs,parallel_compiler.rs,parallel_compiler_map_agent_tests.rs,parallel_compiler_map_tests.rs,parallel_compiler_tests.rs}`
  - `src/state/{postgres_checkpointer.rs,postgres_checkpointer/node_attempts.rs,postgres_session.rs}`
- **Web (`apps/elitea-web`)**:
  - `src/features/pipelines/lib/{graphAdmission.nodeReads.ts,graphAdmission.nodes.ts,graphDbAdmission.helpers.ts,graphExtensions.families.test.ts,graphExtensions.types.ts,graphMapAdmission.helpers.test.ts,graphMapAdmission.helpers.ts,graphMapAdmission.v2.test.ts,graphParallel.helpers.ts,graphParallelAdmission.helpers.test.ts,graphParallelAdmission.helpers.ts,nodeSettings.helpers.test.ts,nodeSettings.helpers.ts}`
- **Docs**:
  - `services/elitea-worker-rust/docs/source-mapping/{db-action-fanout-children-20261130.md,README.md}`
  - `services/elitea-worker-rust/docs/recovery-guarantees.md`

## Security self-audit (13 categories, `rules/security.md`)

| Category | Verification / Control |
| --- | --- |
| 1. Trust boundaries & identity | `RegisterSavedChildScope` verifies mTLS workload identity, live claim, fence token, lease epoch, and active `RUNNING` state; `DbActionAttempt` fails closed (`AuthorizationDenied`, 0 DB dials) when `require_scope_ref` is true and scope registration is absent or denied, never falling back to root authority. |
| 2. Authorization (object level) | Main freezes saved-child `db_action_snapshot` strictly for `(authorization.ResourceProjectID, actorID, applicationID, versionID)`, redeems SQL configurations only when `configuration_type == "sql"` and `configuration_project_id == projectID`, and Worker verifies `snapshot.verify_scope(claimed_project_id, child_application_id, child_version_id)` before binding. Foreign project, unauthorized actor, or missing rule loader fail closed (`TestRuntimeApplicationVersionServiceSavedChildDBSnapshotFreezeAndNoSecretCapture`). |
| 3. Input, parsing & amplification | Forged `http_action_snapshot` and `db_action_snapshot` keys in saved-child definitions are stripped before hashing/capture; `RegisterSavedChildScope` keeps `<= 512 KiB`, `MaxFamilyMembers <= 128`, `MaxAncestors <= 25`, `max_items <= 64`, and single-segment `p1:`/`m1:` child thread grammar; DB statement/param/result caps from `5e-3` remain enforced in every child. |
| 4. Injection & construction | All DB execution continues through typed `.bind()` `DbActionSqlClient` with dialect-aware placeholder lexing and database-enforced read-only transactions (`mode: read`); Map `statements[*].params[*].from` bindings are strictly validated against `item`/`index`/`broadcast` in Go, Rust, and Web; SQLite/MySQL/Postgres parameter binding never interpolates untrusted state values. |
| 5. Egress & SSRF | All child DB dials flow through the shared `LiveDbActionExecutor` over `5e-1` egress-guard + verified TLS (`host`/`port`/`tls` come strictly from Main-materialized SQL configurations, never from YAML or state). |
| 6. Secrets | Incoming `db_action_snapshot` is stripped BEFORE `CaptureFrozenSavedChildVersion`, guaranteeing `execution_captured_definitions` never stores `db_action_snapshot` or vault secrets; password unsealing happens strictly inside `materializeDBActionSnapshot` via `CurrentFrozenConfigurationMarker` allowlist; zero secrets or local paths in diff. |
| 7. Supply chain & deployment | Zero dependency changes; `govulncheck ./...` (0 affected vulns), `cargo deny --offline --all-features check advisories` (`advisories ok`), `npm audit --audit-level=high` (0 high/critical). |
| 8. Cross-layer differentials & version skew | Shared `pipeline-fanout-child-families-v1.json` asserted in Go, Rust, and Web; Map DB parameter binding and C4 `node_errors` isolation enforced identically in Go, Rust, and Web; old Main without `NestedDB` or `WithDBActionRules` fails closed before any DB dial. |
| 9. Agentic delegation & untrusted content | Nested `RegisterSavedChild` intersects `candidate.Purposes` with `parent.Purposes` (monotonically non-widening — `TestPostgresExecutionChildScope` proves `NestedDB` cannot widen beyond a `CodeRecovery`-only parent); `SavedChildPurpose::NestedDb` is isolated from `NestedHttp` and `CodeRecovery` in `RegisteredSavedChildScopeProvider` and `CompositeSavedChildScopeProvider`; child `node_errors` remain isolated from parent. |
| 10. TOCTOU, concurrency & effect replay | `RegisterSavedChild` uses `pgx.ReadCommitted` + per-`(execution_id, generation)` `pg_advisory_xact_lock`; Worker retries transient `DependencyUnavailable` during scope registration within `attempt = 0`; per-child `p1:`/`m1:`/`/pt1:` threads derive distinct `activation_id`, `<marker_table>` `effect_id`, and `d1:` `DbSessionJournal` keys; Class C `uncertain` writes stop only that child (`CHILD_EFFECT_UNKNOWN_CODE`, `support_ref`, `WARN`, 0 retries) while sibling branches complete. |
| 11. Sandbox escape & resource isolation | One shared per-execution 4-permit `DbConnectionLimits` semaphore (`Arc<Semaphore>`) and worker-wide 32-permit semaphore are propagated across all nested `Parallel`, `Map`, saved-child pipelines, and durable Agent pipeline tools; `map_max_concurrency_8_caps_at_4_permits_and_distinct_child_effect_ids` proves `Map max_concurrency: 8` caps concurrent DB calls at `<= 4` while items 5..8 queue and succeed. |
| 12. AuthN, OAuth, PAT & crypto hygiene | Domain-separated SHA-256 digests (`visit_id`, `effect_id`, `db-child-visit.v1`, `owned-db.v1`, `fanout-child-input.v1`) bind child thread, node ID, and step; strict 64-hex validation on `scope_id`/`digest_sha256` and `revision == 1`. |
| 13. RCE & infrastructure privilege escalation | Zero eval, shell, dynamic code loading, or privilege escalation paths added; Worker requires no new container or RBAC capabilities. |

## Review hardening follow-up (`SEC-5E4-01`..`SEC-5E4-05`)

- `SEC-5E4-01`: `SavedChildHttpOwner::requested_purposes()` and `ScopedAgentMember::{has_http_nodes,has_db_nodes}` request `SavedChildPurpose::NestedDb` only when DB nodes are actually in scope; Main's `RegisterSavedChild` and `RegisterSavedChildScope` fail closed (`ErrDenied` / `codes.PermissionDenied`, 0 rows inserted) whenever `NestedDB` is requested without explicit grant (disabled operator policy or parent scope lacking `NestedDB`); Worker's `RegisteredSavedChildScopeProvider::for_visit` re-verifies Main's active scope on every `NestedDb` visit before dialing the target DB (`nested_db_re_verifies_scope_each_visit_and_fails_closed_on_revocation_with_zero_dials`, `TestRegisterSavedChildScopeRPC`, `execution_child_scopes_test.go`).
- `SEC-5E4-02`: `DbActionAttempt::execute_attempt_reported` computes `effect_id` upfront for crash-reclaimed writes (`recovering_started()`) so pre-reconciliation deadline expiry (`AttemptTimeout`), cancellation, scope failure, or param error preserve `ReplaySafety::UnknownExternalEffect { effect_id }` instead of downgrading to `NoExternalEffect` (`crash_reclaimed_write_preserves_unknown_external_effect_on_expired_deadline_or_scope_failure`).
- `SEC-5E4-03`: Shared `db_node_activation_id` folds `APPLICATION_VISIT_STATE_KEY` (when present) into a domain-separated child `activation_id` in both `DbActionAttempt::run_write` and `DbActionCommittedProjector::verify_receipt`, keeping root `db_activation_id` unchanged while isolating looped saved-child visits (`looped_saved_child_visits_produce_distinct_effect_ids_and_projector_verifies_exact_visit`, `db_session_journal_thread_id_isolates_siblings_and_loop_visits`).
- `SEC-5E4-04`: `NativeRuntimeAssembler::postgres` shares a single worker-wide 32-permit `db_worker_semaphore` across `OrdinaryNativeAgentAssembler` and `PipelineNativeAgentAssembler`.
- `SEC-5E4-05`: `composition.rs` strips `"db_action_snapshot"` from `AdmittedSavedPipeline.version` immediately after `PipelineExecutionProfile::from_nested_version` parses it into `Zeroizing<String>`.

## Verification commands & results

- **Go Main** (`services/elitea-main` & `libs/go/faults`):
  - `GOMAXPROCS=4 go test -p 2 -count=1 -race ./internal/domain/executionchildscope/... ./internal/domain/pipelinelimits/... ./internal/application/dbaction/... ./internal/application/agentexecution/... ./internal/infra/storage/... ./internal/infra/db/repos/... ./internal/runtimecomposition/...` — PASS across all 11 packages.
  - `go vet ./...` — PASS.
  - `govulncheck ./...` — 0 affected vulnerabilities.
  - `cd libs/go/faults && go test -count=1 ./...` — PASS.
- **Rust Worker** (`services/elitea-worker-rust`, via `slot.sh acquire rust`):
  - `cargo fmt --all -- --check` — PASS.
  - `cargo clippy --offline --locked --all-targets -- -D warnings` — PASS (0 warnings, 0 errors).
  - `cargo test --offline --locked --lib -- agents::graph::db_action_tests agents::graph::fanout_families_parity_tests agents::pipeline::saved_child_scope_provider::tests agents::pipeline::saved_code_child_tests agents::graph::http_action_tests agents::application_pipeline_tests agents::graph::node_settings state::postgres_checkpointer::node_attempts::tests` — **159 passed, 0 failed**.
  - `cargo deny --offline --all-features check advisories` — `advisories ok`.
- **Web** (`apps/elitea-web`, Node 24):
  - `npx vitest run --config vitest.config.ts --project node src/features/pipelines/` — **283 test files passed** (`3,068` passed, `1` pre-existing expected fail).
  - `npx oxlint -c .oxlintrc.json --deny-warnings src/features/pipelines/` — 0 warnings, 0 errors.
  - `npm run typecheck` — PASS.
  - `node scripts/check-budgets.mjs` — OK.
  - `node scripts/i18n-backfill.mjs --check` — OK.
  - `npm audit --audit-level=high` — 0 high/critical vulnerabilities.
- **Hygiene**: Secret scan, local-path scan, ETL fixture integrity check, SQL migration untouched check, and commit-trailer check over `git diff origin/main...HEAD` — CLEAN.

## Live Disposable Stack & Real-Browser Acceptance Receipt (`p5e4v`, `1b97cd7bc` + `038739aff`)

### Live-stack root-cause discovery fixed before final pass

- **`038739aff` (`p5e4v`)**: Real-browser saving of `db5e4-map-conc6` caught a frontend `stateReferenceIssues` validation catch-22 in `apps/elitea-web/src/features/pipelines/lib/graphAdmission.nodes.ts` (`stateReferenceIssues` exempted Map child-local channels `item`/`index` only when `ref.field.startsWith('input')`, blocking Map-owned `type: db` `statements[*].params[*].from` and `type: http` `request.*` bindings). Fixed with type-scoped `isMapOwnedInputRef(nodeType, field)` (`input*`, `http` `request.*`, `db` `statements[*]`; never `output` or `variables_to_clean`), proved by 6 new full-graph `collectGraphAdmissionIssues` regression tests in `graphMapAdmission.helpers.test.ts` and verified live after hot-swapping `elitea-web`.

### Disposable stack `p5e4v` (`verify-profile`: `50 passed, 0 failed`)

- **`ghcr.io/elitea-ng/elitea-main:p5e4-1b97cd7bc`** (`sha256:f9902ff6500ca13930a8b783db5069e71b806614e2561dcdf71ae753b65a60be`, `binary-check` `/elitea-main` marker `nested_db` count=`1`).
- **`ghcr.io/elitea-ng/elitea-worker-rust:p5e4-1b97cd7bc`** (`sha256:f31350f3a9b7bd5980091a3d4db45603449a207894c437c85f87731349b30ed2`, `binary-check` `/usr/local/bin/elitea-worker-rust` marker `nested_db` count=`1`).
- **`ghcr.io/elitea-ng/elitea-web:p5e4-1b97cd7bc`** (`sha256:cae7ece3ed4100197dec089afd1a21399a1ec1ec75189474e6e4351c7fa31e09`) -> hot-swapped after `038739aff` to **`ghcr.io/elitea-ng/elitea-web:p5e4-038739aff`** (`sha256:bb2c86166db24cb33dd2733a886bd91341dfa6467726b3c9020b21584169184f`, `binary-check` `/usr/share/nginx/html/spa` marker `"DB parameter bindings can read only item, index, or approved broadcasts."` count=`1`).
- **Stack & ETL TLS setup**:
  - `p5e4v` (`http://p5e4v.localhost:18590/app/`) `verify-profile`: `50 passed, 0 failed` (both initial boot and after `elitea-web` hot-swap).
  - `elitea-etl-fixtures` (`etlctl.py up && verify`: `"ok": true`): TLS-only PostgreSQL 18 (`warehouse-pg:5432`) and MySQL 8.4 (`warehouse-mysql:3306`); `ELITEA_DB_EGRESS_ALLOWLIST` scoped to container IPs; ETL TLS CA appended to worker `/run/elitea-mcp-trust/mcp-mock-ca-bundle.pem` (`153` certs).
  - Project `1` (`promptlib_public`, user `admin@centry.user` via `oidc.localhost:18598`): SQL credentials `27` (`warehouse-pg-loader`), `28` (`warehouse-mysql-loader`), and 4 enabled DB Action rules (`1: warehouse_pg.write`, `2: warehouse_pg.read`, `3: warehouse_mysql.write`, `4: warehouse_mysql.read`).

### Real-browser verification (0 mocks; hard `page.reload()` and Run History `Restore Test` verified on each)

1. **`db5e4-parallel-pg-mysql`** (Pipeline `1`, v`1`, Exec `1640eb88b20a63aacac123644517e006`): `Parallel` (`max_concurrency: 2`) owning `type: db` branches `pg_write` (`warehouse_pg.write`) + `mysql_write` (`warehouse_mysql.write`) -> **`SUCCEEDED`**, both returning `{affected_counts: [1], committed: true}`; Platform PG `execution_jobs`=`SUCCEEDED`; `2` active `nested_db` rows in `execution_saved_child_scopes`.
2. **`db5e4-saved-children-parallel`** (`child-load-pg` Pipeline `2` v`2`, `child-load-mysql` Pipeline `3` v`3`, parent Pipeline `4` v`4`, Exec `0ec361791df2e87adcfcf06969706187`): `Parallel` (`max_concurrency: 2`) running attached saved pipelines `child-load-pg` (`warehouse_pg.write` -> `warehouse_pg.read` `p5e4-child-pg-1`) and `child-load-mysql` (`warehouse_mysql.write` -> `warehouse_mysql.read` `p5e4-child-my-1`) -> **`SUCCEEDED`**, both returning `first_row` JSON (`child_pg_ok`, `child_my_ok`); Platform PG `execution_jobs`=`SUCCEEDED`; `2` active `nested_db` rows in `execution_saved_child_scopes`. (Note: 4 transient `HTTP 503` responses were observed on `GET /api/v2/elitea_core/toolkit_available_tools/prompt_lib/1/{1,2}` in the editor while `db5e4-saved-children-parallel` saves and run succeeded.)
3. **`db5e4-map-conc6`** (Pipeline `5`, v`5`, Exec `7162099c92255b054b07a046978c83d9`): verified negative guard alert (`"Node fan_map: worker.statements[0].params[0].from: DB parameter bindings can read only item, index, or approved broadcasts."`), then valid `Map` (`max_concurrency: 6`, 6 items `p5e4-map-1..6`, shared 4-permit per-execution DB semaphore) owning `warehouse_pg.write` -> `0` validation errors on Save, **`SUCCEEDED`** with all 6 item receipts (`index: 0..5`, `{affected_counts: [1], committed: true}`), `0` console errors, `0` uncaught `pageerror`, and `0` HTTP `>= 400` responses in that session; Platform PG `execution_jobs`=`SUCCEEDED`; `6` active `nested_db` rows in `execution_saved_child_scopes`.

### Database & log ground-truth audit

- **Platform PG**: `10/10` active `["nested_db"]` `execution_saved_child_scopes` rows across all 3 executions; `0` SQLSTATE `40001`/`25006` errors; `0` worker panics/fatals or password leaks in logs.
- **Warehouse PG 18 (`warehouse-pg`)**: `8` rows in `etl.etl_runs` (`p5e4-par-pg-1`, `p5e4-map-1..6`, `p5e4-child-pg-1`) and `8/8` distinct `effect_id`s in `etl.elitea_effects`.
- **Warehouse MySQL 8.4 (`warehouse-mysql`)**: `2` rows in `etl_runs` (`p5e4-par-my-1`, `p5e4-child-my-1`) and `2/2` distinct `effect_id`s in `elitea_effects`.

### Teardown

- Both `p5e4v` (`--volumes`) and `etlctl.py down` torn down cleanly (`0` remaining `elitea-p5*` / `etl` running containers).
