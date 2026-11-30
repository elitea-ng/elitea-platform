# HTTP Request Node Inside Parallel & Map Fan-Out Children (T-5D step 5d-3)

| Item | Value |
| --- | --- |
| Date | 2026-11-29 |
| Branch | `feat/5d3-http-action-fanout-children` (based on `origin/main` `c96512077`) |
| Design | `services/elitea-worker-rust/docs/http-action-node-design.md` (`scope_ref`, cases 17–18) & `http-action-node-admitted-20261124.md` (5d-2) |
| Scope | Admit `type: http` (`revision: 2`) inside `Parallel` branches, `Map` workers, saved child pipelines (`silver_batch.yaml` `enrich_fx` inside `silver_clean.yaml` Map), and durable Agent pipeline tools (`agent_native`), bound to Main's `execution_saved_child_scopes` (`0152`). |
| Components | Shared contracts & proto (`libs/proto`), Go Main (`services/elitea-main`), Rust Worker (`services/elitea-worker-rust`), Web pipeline editor (`apps/elitea-web`), and docs. |

## Business behaviour and architecture

Step `5d-2` admitted `type: http` (`revision: 2`) at the pipeline root while keeping `Parallel`/`Map` fan-out children refused until child-scope verification was wired. Step `5d-3` lifts that refusal end to end across all four layers without weakening any trust boundary:

1. **Shared contract & gRPC registration RPC**:
   - `libs/proto/contracts/pipeline-fanout-child-families-v1.json` adds `"http"` to both `parallel_branch` (`["agent","code","http","llm"]`) and `map_worker` (`["agent","code","http","llm","state_modifier"]`).
   - `libs/proto/elitea/runtime/v1/content.proto` adds `RegisterSavedChildScope(RegisterSavedChildScopeRequestV1) returns (RegisterSavedChildScopeResponseV1)` on `RuntimeContentService` so Worker registers claim-bound `execution_saved_child_scopes` (`0152`) rows and receives immutable `scope_ref` (`{scope_id, revision: 1, digest_sha256}`). The existing `http-action-invocation.schema.json` contract (`additionalProperties: false`, optional `scope_ref`) stays 100% unchanged.
2. **Rust Worker (`SavedChildPurpose::NestedHttp` & extensible pattern for `5e-4` `NestedDb`)**:
   - `saved_child_scope_provider.rs` implements `SavedChildScopeRegistrar`, `ClaimSavedChildScopeRegistrar`, `RegisteredSavedChildScopeProvider` (lazy registration + caching per family, exact purpose & `(thread_id, node_id)` allowlist, parent-scope chaining for nested tool pipelines), `RootAgentSavedChildScopeProvider`, and `CompositeSavedChildScopeProvider` (composing `CodeRecovery` and `NestedHttp` without widening either). Step `5e-4` can plug `SavedChildPurpose::NestedDb` into `RegisteredSavedChildScopeProvider` directly without duplicating registration, caching, or parent-chaining logic.
   - `HttpActionAttempt::with_saved_child_scope(provider, require_scope_ref)` binds `invocation.scope_ref` via `SavedChildPurpose::NestedHttp` and fails closed (`AuthorizationDenied`, zero RPCs) whenever `require_scope_ref` is true and a provider is absent, denied, or returns an invalid scope ref — never falling back to root authority.
   - `parallel_compiler.rs` & `map_compiler.rs` admit `OwnedBranch::Http(Box<HttpChild>)` on `p1:`/`m1:` child threads behind `RecoverableNode` + `HttpBranchNode` (isolating Class C `uncertain` `CHILD_EFFECT_UNKNOWN_CODE` into a typed `NodeExecutionFailed` with `support_ref` and a `WARN` fault so only that child stops while siblings continue), and lift the saved-child & durable Agent pipeline tool HTTP refusals (`compiler.rs::durable_tool_refusal`, `application_pipeline.rs::invoke_durable`).
3. **Go Main (`scope_ref` verification, monotonic delegation, pool saturation, recovery)**:
   - `M/domain/pipelinelimits/{limits.go, http_nodes.go, node_settings.go}` admits `type: http` inside `Parallel`/`Map` fan-out children and enforces C4 `node_errors` boundary isolation across `request.*.from` bindings.
   - `M/application/httpaction/{contract.go, frozen.go, service.go}` validates `ScopeRef`, rejects root-thread calls targeting `Parallel`/`Map`-owned HTTP nodes (`IsFanoutOwnedNode`), and enforces exact `(inv.ScopeRef == nil) == (admitted.SavedChildScope == nil)` matching.
   - `M/infra/storage/{content_server.go, runtime_saved_child_scope.go, runtime_http_action.go}` serves `RegisterSavedChildScope`, supports direct `map_item`/`parallel_branch` HTTP edges (including `max_items` ordinal bounds), emits `retry-after: 1` gRPC header on per-execution pool saturation (`<= 8` in flight -> `codes.Unavailable` / 503), and verifies `scope_ref` in `httpAdmitter.Admit` via `ReadRegisteredSavedChildScope(..., scope.NestedHTTP, inv.ThreadID)` + `VerifySavedChildHTTPSnapshot` while keeping root `ToolkitGuardrails` monotonically enforced.
   - `M/infra/db/repos/{execution_child_scopes.go, http_action_effects.go, http_action_recovery.go}` enforces monotonic non-widening purpose intersection on nested scopes, persists migration `0152` `saved_child_scope_*` columns on `execution_http_effects` with an atomic `FOR SHARE` active-scope check inside `Begin`, verifies exact saved-child scope equality in `Lookup`, and verifies saved-child HTTP recovery owner proofs in `http_action_recovery.go`.
   - `M/runtimecomposition/{code_consumers.go, http_actions.go, composition.go}` fixes the discarded `WithSavedChildCatalog` return value, enables `scope.NestedHTTP` whenever HTTP actions are enabled, and wires `codeSources` into `httpActions`, `httpRecovery`, and `contentServer`.
4. **Web Pipeline Editor (`apps/elitea-web`)**:
   - Lifts the `Parallel`/`Map` fan-out refusal for `type: http` (`graphExtensions.types.ts`, `graphParallel.helpers.ts`, `graphParallelAdmission.helpers.ts`, `graphMapAdmission.helpers.ts`, `graphHttpAdmission.helpers.ts`, `nodeSettings.helpers.ts`), enforces Map `item`/`index`/`broadcast` binding checks on HTTP `request.*.from`, and enforces C4 `node_errors` isolation on owned HTTP fan-out children.

## No feature flags

No feature flag was added (`HTTP_ACTION_INTEGRATION_READY` does not exist). `http` fan-out admission is governed solely by `libs/proto/contracts/pipeline-fanout-child-families-v1.json` across Go, Rust, and Web.

## ETL acceptance fixture verification

Verified without modifying fixture files:
- `scripts/acceptance/etl/pipelines/silver_batch.yaml` (`enrich_fx`, `operation: fx_reference.rates`, `settings.{retry_on_fail, max_tries, wait_between_tries_ms, timeout_ms: 5000}`) parses and compiles cleanly with `enrich_fx` declared in `http_node_ids()` and admitted inside `silver_clean.yaml`'s `per_batch` Map (`max_items: 64`, `max_concurrency: 8`).
- `scripts/acceptance/etl/pipelines/etl_job.yaml` (`publish` Parallel branch `send_webhook`, `operation: etl_webhook.complete`, `settings.{execute_once, timeout_ms: 10000, on_error: continue, always_output_data: true}`) parses cleanly on HTTP Parallel fan-out rules (the sibling `write_report` branch is a `toolkit` node, outside 5d-3 scope).

## Changed paths

- **Shared contracts & proto**:
  - `libs/proto/contracts/pipeline-fanout-child-families-v1.json`
  - `libs/proto/elitea/runtime/v1/content.proto`
  - `libs/proto/gen/go/elitea/runtime/v1/{content.pb.go,content_grpc.pb.go}`
  - `libs/proto/gen/python/elitea/runtime/v1/{content_pb2.py,content_pb2.pyi}`
- **Go Main (`services/elitea-main`)**:
  - `internal/transport/internal_listener_allowlist.txt` (adds reviewed content-listener entry for `RegisterSavedChildScope`)
  - `internal/domain/pipelinelimits/{limits.go,http_nodes.go,node_settings.go,fanout_families_test.go,http_nodes_test.go}`
  - `internal/application/httpaction/{contract.go,frozen.go,service.go,frozen_test.go}`
  - `internal/infra/storage/{content_server.go,runtime_saved_child_scope.go,runtime_http_action.go,runtime_http_action_test.go,runtime_saved_child_scope_test.go}`
  - `internal/infra/db/repos/{execution_child_scopes.go,execution_child_scopes_test.go,http_action_effects.go,http_action_effects_saved_child_test.go,http_action_recovery.go,http_action_recovery_test.go,http_saved_child_shape_postgres_integration_test.go,node_recovery_http_owner_integration_test.go}`
  - `internal/runtimecomposition/{code_consumers.go,code_consumers_config_test.go,http_actions.go,composition.go}`
- **Rust Worker (`services/elitea-worker-rust`)**:
  - `src/transport/{runtime_context.rs,platform_client.rs,content_fake.rs,runtime_context_tests.rs}`
  - `src/agents/pipeline/{saved_child_http.rs,saved_child_scope_provider.rs,parallel_application_resolver.rs,scoped_runtime.rs}`
  - `src/agents/graph/{http_action_runtime.rs,http_action_tests.rs,map_compiler.rs,parallel_compiler.rs,compiler.rs,application.rs,fanout_families_parity_tests.rs,parallel_compiler_tests.rs,parallel_cards_tests.rs,parallel_compiler_map_tests.rs,parallel_compiler_map_agent_tests.rs}`
  - `src/agents/{pipeline.rs,ordinary.rs,application_tools.rs,application_pipeline.rs,application_pipeline_tests.rs}`
- **Web (`apps/elitea-web`)**:
  - `src/features/pipelines/lib/{graphExtensions.types.ts,graphAdmission.nodeReads.ts,graphHttpAdmission.helpers.ts,graphParallel.helpers.ts,graphParallelAdmission.helpers.ts,graphMapAdmission.helpers.ts,nodeSettings.helpers.ts}`
  - `src/features/pipelines/lib/{graphExtensions.families.test.ts,graphMapAdmission.v2.test.ts,graphParallelAdmission.helpers.test.ts,nodeSettings.helpers.test.ts}`
- **Docs**:
  - `services/elitea-worker-rust/docs/source-mapping/{http-action-fanout-children-20261129.md,README.md}`
  - `services/elitea-worker-rust/docs/recovery-guarantees.md`

## Security self-audit (13 categories, `rules/security.md`)

| Category | Verification / Control |
| --- | --- |
| 1. Trust boundaries & identity | `RegisterSavedChildScope` and `ExecuteHTTPAction` verify mTLS workload identity, live claim, fence token, lease epoch, and active `RUNNING` job state; `scope_ref` selects immutable Main DB state and never grants authority by itself. |
| 2. Authorization (object level) | `Admit` verifies `execution_id`, `generation`, `tenant_id`, `resource_project_id`, `projection_project_id`, `actor_id`, `root_input_sha256`, exact `thread_id`, `AllowsNode(node_id)`, and active scope row inside a transaction; foreign actor/project/thread/node and revoked scopes fail closed (`policy_denied`). |
| 3. Input, parsing & amplification | `RegisterSavedChildScope` enforces `<= 512 KiB` (`scope.MaxWireBytes`), `DisallowUnknownFields`, strict EOF, `MaxFamilyMembers <= 128`, `MaxAncestors <= 25`, `max_items <= 64`, and `scope_ref` response `<= 4 KiB`. |
| 4. Injection & construction | Parameterized SQL only in `execution_child_scopes.go`, `http_action_effects.go`, and `http_action_recovery.go`; no URL/method/credential surface added to YAML or Web. |
| 5. Egress & SSRF | All fan-out HTTP calls dispatch strictly through Main's existing HTTPS-only, no-redirect, no-proxy, DNS-rebinding-closed `ExecuteHTTPAction` transport; Worker has zero outbound HTTP egress for `type: http`. |
| 6. Secrets | Credentials remain server-side on Main rules; `PreRedemptionVersion` captures precede secret redemption; zero secrets or local paths in tracked diff (secret scan clean). |
| 7. Supply chain & deployment | Zero dependency upgrades; `govulncheck ./...` (0 affected vulns), `cargo deny --all-features check advisories` (`advisories ok`), `npm audit --audit-level=high` (0 high/critical). |
| 8. Cross-layer differentials & version skew | Shared `pipeline-fanout-child-families-v1.json` asserted in Go, Rust, and Web tests; C4 `node_errors` HTTP `request.*.from` check enforced in Go, Rust, and Web; mixed old Main + new Worker fails closed (`Unimplemented`/`PolicyDenied`, never falls back to root). |
| 9. Agentic delegation & untrusted content | Nested `RegisterSavedChild` intersects `candidate.Purposes` with `parent.Purposes` (monotonically non-widening); root `ToolkitGuardrails` stay enforced on every child HTTP invocation; child `node_errors` isolated from parent. |
| 10. TOCTOU, concurrency & effect replay | `Begin` re-locks the active `execution_saved_child_scopes` row `FOR SHARE` inside the effect transaction and persists `saved_child_scope_*` columns (FK enforced by `0152`); `Lookup` verifies exact scope match; per-child `p1:`/`m1:` threads produce distinct `activation_id` & `effect_id_v3` (T-5D case 17); Class C `uncertain` stops only that child with 0 retries (T-5D case 18). |
| 11. Sandbox escape & resource isolation | Per-execution HTTP pool cap (`<= 8` in flight under Map concurrency 8) returns `codes.Unavailable` + `retry-after: 1` without starving content reads (`TestHTTPActionPoolSaturationEmitsRetryAfterHeader`, `TestHTTPActionPoolIsolationFromContentReads`). |
| 12. AuthN, OAuth, PAT & crypto hygiene | Domain-separated SHA-256 digests (`visit_id`, `effect_id_v3`, `http-child-visit.v1`, `owned-http.v1`, `tool-thread.v1`); strict 64-hex validation on `scope_id`/`digest_sha256` and `revision == 1`. |
| 13. RCE & infrastructure privilege escalation | No untrusted input (YAML, JSON, `scope_ref`, `registration_json`, or HTTP responses) reaches eval, shell, dynamic loader, or host/cluster privileges; Worker executes zero privileged operations and binds no new container/RBAC capabilities. |

## Review hardening follow-up (`SEC-5D3-01`..`SEC-5D3-07`)

- `SEC-5D3-01`: `savedChildEdge` (`agent_graph`) enforces `savedOwnedNodeIDs` exclusion for fan-out-owned `agent` nodes.
- `SEC-5D3-02`: `HTTPActionRepository.Begin` `FOR SHARE`-locks the leaf scope, its `execution_saved_child_definitions` binding, and the full active `parent_scope_id` ancestor chain inside the effect transaction, and enforces `rowMatchesSavedChildScope` on retry attempts (`inv.Attempt > 0`).
- `SEC-5D3-03`: `ContentServer.RegisterSavedChildScope` acquires a content-plane concurrency slot; `RegisterSavedChild` bounds `GraphStep` and per-`(execution_id, generation)` scope row/byte totals; `map_item` enforces `< maxFanoutChildren` even when `max_items` is absent; `map_item`/`parallel_branch` enforce single-segment `m1:`/`p1:` child thread grammar.
- `SEC-5D3-04`: `httpaction.FreezeSnapshot` and `httpaction.IsFanoutOwnedNode` enforce bounded strict YAML checks rejecting anchors, aliases, merge keys, and malformed fan-out node fields.
- `SEC-5D3-05`: Rust Worker passes real `activation_step()` as `graph_step`, propagates `SavedChildScopeProvider` recursively into nested `Pipeline` and `ScopedAgent` participants, includes saved non-pipeline Agent members in `SavedChildHttpOwner` closure, and enforces `require_scope_ref` + `/static-v1:` `agent_native` scope binding for root Ordinary Agent pipeline tools.
- `SEC-5D3-06`: Added Go unit tests covering saved-child HTTP recovery proofs, `RegisterSavedChild` monotonic purpose narrowing, caps, authz matrix, Go↔Rust `durableToolPipelineThread` golden parity, `http_action_effects` saved-child `Lookup`/`Begin`, and `configureCodeSourceCapture`.
- `SEC-5D3-07`: `ExecuteHTTPAction` emits `retry-after: 1` as both gRPC header and trailer on pool saturation; Rust Worker parses bounded `retry-after` (`1..=5s`) on `Unavailable` and honors it as the backoff floor within `attempt_deadline`.

## Verification commands & results

- **Shared proto**: `scripts/contract/generate_proto.sh` — exit 0.
- **Go Main** (`services/elitea-main`):
  - `GOMAXPROCS=4 go test -p 2 -count=1 -race ./internal/domain/pipelinelimits/... ./internal/application/httpaction/... ./internal/infra/storage/... ./internal/infra/db/repos/... ./internal/runtimecomposition/... ./internal/transport/...` — PASS across all 23 packages (includes internal listener allowlist, pool cap 8/9 + `retry-after: 1` header/trailer, `RegisterSavedChildScope` slot cap & RPC, `Admit` scope_ref verification, `Begin` active ancestor chain + cross-scope retry, saved-child HTTP recovery proofs, monotonic purpose narrowing & caps, and Go↔Rust `/pt1:` golden parity).
  - `go vet ./...` — PASS.
  - `govulncheck ./...` — 0 affected vulnerabilities.
  - Note: Real PostgreSQL integration tests (`*_postgres_integration_test.go`) were skipped locally because no local Postgres server is running in this environment (`pg_isready` unavailable); they execute in Draft PR CI (`ci-go.yml`).
- **Rust Worker** (`services/elitea-worker-rust`, via `slot.sh acquire rust`):
  - `cargo fmt --all -- --check` — PASS.
  - `cargo clippy --offline --locked --all-targets -- -D warnings` — PASS (0 warnings, 0 errors).
  - `cargo test --offline --locked --lib -- agents::graph::http_action_tests agents::pipeline::saved_child_scope_provider::tests transport::runtime_context_tests::execute_http_action transport::runtime_context_tests::register_saved_child_scope agents::graph::fanout_families_parity_tests agents::graph::node_settings_fanout_tests agents::application_pipeline_tests` — 84 passed, 0 failed (proves T-5D cases 17 & 18, fail-closed missing registrar, depth-2 nested saved pipeline scope propagation, distinct loop `graph_step`, saved non-pipeline Agent member closure, saved-tool `require_scope_ref`, `retry-after` backoff floor, durable HTTP tool pipeline admission, `etl_job.yaml` `publish.send_webhook`, `silver_batch.yaml` `enrich_fx`, and `register_saved_child_scope` transport bounds).
  - `cargo deny --offline --all-features check advisories` — `advisories ok`.
- **Web** (`apps/elitea-web`, Node 24):
  - `npx vitest run --config vitest.config.ts --project node src/features/pipelines/` — 280 test files passed (3,055 passed, 1 pre-existing expected fail).
  - `npx oxlint -c .oxlintrc.json --deny-warnings src/features/pipelines/` — 0 warnings, 0 errors across 661 files.
  - `npm run typecheck` — PASS.
  - `node scripts/check-budgets.mjs` — OK (7,800 files).
  - `node scripts/i18n-backfill.mjs --check` — OK.
  - `npm audit --audit-level=high` — 0 high/critical vulnerabilities.
- **Hygiene**: Secret scan & local-path/AI-trailer check over `git diff origin/main...HEAD` — CLEAN. Strict file boundary vs `5e-3` (`db_action*`, `SQL/*`, `db_nodes.go`, `pipeline-node-admission-v1.json`, `pipelines.lifecycle.spec.ts`) — CLEAN.

## Live Disposable Stack & Real-Browser Acceptance Receipt (`4e3b67c6450bec875dc7e306ee5e3632c49a2f21`)

### Live-stack root-cause discoveries fixed before final pass

1. **`3890abf02` (`p5d3v`)**: PostgreSQL 18 rejected `SELECT ... FOR SHARE` inside `ReadRegisteredSavedChildScope`'s `pgx.ReadOnly` transaction with SQLSTATE `25006`. Fixed by switching `ReadRegisteredSavedChildScope` to default read-write `pgx.TxOptions{}` (matching `http_action_effects.go`), enforcing a `pgx.ReadOnly` + `FOR SHARE`/`FOR UPDATE` SQLSTATE `25006` guard in `mockScopeStore`, and adding real-PostgreSQL integration test `TestPostgresSavedChildHTTPScopeRegisterReadBeginCommitLookup`.
2. **`4e3b67c64` (`p5d3r`)**: PostgreSQL 18 SSI aborted concurrent `RegisterSavedChild` calls under `Parallel` `max_concurrency: 2` with SQLSTATE `40001`, and Worker's `resolve_scope_ref` lacked pre-dispatch retry on transient `DependencyUnavailable`. Fixed by switching `RegisterSavedChild` to `pgx.ReadCommitted` + per-`(execution_id, generation)` `pg_advisory_xact_lock('elitea.saved_child_scope:' || ...)`, mapping non-`ErrDenied` `WithinTx`/commit errors to `scope.ErrUnavailable`, adding 8-goroutine real-PostgreSQL test `TestPostgresSavedChildHTTPScopeConcurrentRegistrations`, and wrapping Worker `resolve_scope_ref` in bounded pre-dispatch retry `resolve_scope_ref_with_retry` inside `attempt = 0`.

### Disposable stack `p5d3c` (`4e3b67c64`, `verify-profile`: `50 passed, 0 failed`)

- **`elitea-main:p5d3-4e3b67c64`** (`sha256:fca13a7e327f148ead9184ae59f00760cb0ef279806e9b3721fe29c6fc98ef4a`, `binary-check` `/elitea-main` marker `elitea.saved_child_scope:` count=`1`).
- **`elitea-worker-rust:p5d3-4e3b67c64`** (`sha256:24b83456b3048d5a5ab1ba64172ab09e766d862637ba4c62b6eabe7f2471c201`, `binary-check` `/usr/local/bin/elitea-worker-rust` marker `resolve_scope_ref_with_retry` count=`1`).
- **`elitea-web:p5d3-3c8464dc6`** (`sha256:98109554b797cfa872903f2bbbd08af91f9fe2841ffb5d82c332fa63473128d7`, `binary-check` `/usr/share/nginx/html` marker `HTTP request bindings can read only item, index, or approved broadcasts.` count=`1`).

### Real-browser verification

- **Environment**: Project `1` (`promptlib_public`), user `admin@centry.user`, UI HTTP rule `github.rate_limit` (`id=1`, `GET https://api.github.com/rate_limit`).
- **`http5d3-parallel-conc2`** (App `3`, Version `1` `base`, Exec `05f70409b46124312812e3e8b4ffc8db`, Conv `8`): `Parallel` `fetch_both` (`max_concurrency: 2`, branches `http_a`, `http_b`) — **SUCCEEDED on first run** against live GitHub HTTP `200`; hard reload and Run History `Restore Test` verified.
- **`http5d3-map-conc2`** (App `4`, Version `2` `base`, Exec `6145aa0b62ac1560acf338f79264fa0a` + resumed `447ea3a0bf58cd30da03417eddbd490b`, Conv `9`): `Map` `map_http` (`items: ["one", "two"]`, `max_concurrency: 2`, `http_worker` -> `printer`) — **SUCCEEDED on first run**, returning 2 live GitHub HTTP `200` JSON entries (`index: 0`, `index: 1`); hard reload and Run History `Restore Test` verified.
- **Browser diagnostics**: `0` console errors, `0` uncaught `pageerror`, `0` post-login HTTP `>= 400` responses on final saves/runs/reloads/restores.

### PostgreSQL database & log proof

- `elitea_runtime.execution_saved_child_scopes`: `4` active `nested_http` scopes (`ceb1c27bb9ac`, `0d0c561a5d06`, `6bc4cd68294c`, `d9511bc8c6fe`).
- `elitea_runtime.execution_http_effects`: `4` effects, all `4` with non-null `saved_child_scope_id` and `state = 'completed'`.
- PostgreSQL server logs: `0` occurrences of `40001` / `could not serialize` / `25006` (`cannot execute ... in a read-only transaction`).
- Draft PR `#3161` CI on `4e3b67c64`: `45/45` checks green (including `CI/ci-go / Test (db-store)` executing both new real-PostgreSQL integration tests and `CI/fast-gate`).

### Teardown

- Disposable stack `p5d3c` torn down cleanly with `--volumes` (`0` containers remaining).
