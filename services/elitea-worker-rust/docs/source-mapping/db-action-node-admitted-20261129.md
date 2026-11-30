# DB Action node admitted end-to-end (`type: db`, T-5E step 5e-3)

| Item | Value |
| --- | --- |
| Date | 2026-11-30 |
| Status | Verified end-to-end — XHigh 4-pass security review PASS, Draft PR #3162 CI 45/45 GREEN, and live disposable stack (`p5e3v`) + real-browser PG 18 / MySQL 8.4 TLS acceptance PASS on `23f37538d5ef` |
| Branch | `feat/5e3-db-action-node-admitted` (from `origin/main` `c96512077`) |
| Migration | None needed (per T-5E §9 D2: Worker claim-fenced journal + target-DB `<marker_table>` is the effect ledger; `0288_db_action_rules.sql` landed in `5e-2`) |
| Spec | `handoffs/point5-wave1-20261008/T-5E-db-node.md`, `services/elitea-worker-rust/docs/database-action-node-design.md` |
| Foundations | `5e-1` (`sql-guarded-dial-egress-20261123.md`), `5e-2` (`db-action-main-foundation-20261124.md`), `5b-1` (node settings), `5d-2` (`http-action-node-admitted-20261124.md`) |
| Components | Shared contracts (`libs/proto/contracts`, `libs/go/faults`), Rust runtime (`libs/rust/agent-runtime`), Rust Worker (`services/elitea-worker-rust`), Go Main (`services/elitea-main`), Web editor (`apps/elitea-web`) |

## Business behaviour and what was not ported

Legacy `elitea_sdk/tools/sql/api_wrapper.py` executed raw `text(sql)` with no parameter binds, no TLS verification setting, unbounded `fetchall()`, and unconditional commits — none of that was ported. `type: db` is a first-class replatform node:

- Authors reference a project DB action rule by `operation:` name only (never host, port, username, password, database name, dialect, marker table, or `configuration_id`).
- Statements use strict dialect-aware parameter placeholders (`$1..$n` for PostgreSQL with reuse support as in `load_postgres.yaml`/`gold_build.yaml`; `?` for MySQL) bound exclusively through typed `sqlx` `.bind()` (`text`, `int8`, `numeric`, `bool`, `timestamptz`, `date`, `uuid`, `json`) — zero string interpolation.
- Read mode (`mode: read`, default) runs exactly 1 statement inside a database-enforced read-only transaction (`BEGIN READ ONLY` / `START TRANSACTION READ ONLY`), with lexer DML/DDL early refusal and an independent test bypass seam proving the database transaction itself is the authority.
- Write mode (`mode: write`) runs `1..=16` statements plus an atomic `INSERT INTO <marker_table>` inside one transaction, persists the backend session id (`pg_backend_pid()` / `CONNECTION_ID()`) in a claim-fenced Worker journal before statement 1, and reconciles uncertain outcomes via bounded (`<= 60 s`) session-gone wait + marker lookup (`Committed` -> R without re-running, `VerifiedNoEffect` -> I, `Undecidable` -> Class C Reconcile card with exact `effect_id`, `MarkerTableMissing` -> typed failure `db.marker_table_missing`).
- `type: db` inside `Parallel`/`Map` fan-out children is explicitly refused across Main, Worker, and Web naming the node and `5e-4`.

## Changed paths

- **Shared contracts & faults**:
  - `libs/proto/contracts/pipeline-node-admission-v1.json` (`"db"` added to `admitted`, 16 node types total)
  - `libs/proto/contracts/pipeline-node-settings-v1.json` (`max_db_timeout_ms: 120000`, `"db"` family, `db_timeout_range`)
  - `libs/go/faults/registry/worker.json`, `libs/go/faults/codes_gen.go`, `docs/errors/README.md` (`pipeline.db.failed`, `pipeline.db.timeout`)
- **Rust runtime (`libs/rust/agent-runtime`)**:
  - `Cargo.toml`, `libs/rust/Cargo.lock` (`sqlx` switched to `tls-rustls-ring-native-roots`, zero new crates, `webpki-roots 1.0.9` removed)
  - `src/graph/db_action.rs`, `src/graph/db_action_tests.rs`, `src/graph/mod.rs`
  - `src/graph/node_settings.rs`, `src/graph/node_settings_tests.rs`
  - `src/toolkits/families/sql/{lexer.rs,client.rs,tools.rs,db_action_driver.rs,mod.rs}`, `src/toolkits/{mod.rs,sql_tests.rs}`
- **Rust Worker (`services/elitea-worker-rust`)**:
  - `Cargo.toml`, `Cargo.lock` (`sqlx` switched to `tls-rustls-ring-native-roots`, zero new crates)
  - `src/agents/graph/{db_action_runtime.rs,db_action_tests.rs,compiler.rs,map_compiler.rs,parallel_compiler.rs,node_recovery_owner.rs,node_settings_definition.rs,node_settings_runtime.rs,node_settings_tests.rs,mod.rs}`
  - `src/state/postgres_checkpointer/node_attempts.rs` (`DbSessionJournal` on `PostgresCheckpointer` & `ApplicationCheckpointers`, domain-separated `d1:` threads)
  - `src/agents/{pipeline.rs,pipeline/composition.rs,session.rs}` (`db_action_snapshot` parsing & scope verification, `public_application_details` redaction, worker-wide 32-permit semaphore + per-execution 4-permit semaphore, `LiveDbActionExecutor`, `DbSessionJournal` wiring)
- **Go Main (`services/elitea-main`)**:
  - `internal/domain/pipelinelimits/{limits.go,db_nodes.go,db_nodes_test.go,node_settings.go,node_settings_test.go,node_types_test.go}`
  - `internal/infra/db/repos/{applications.go,applications_db_action_test.go}`, `internal/api/v2/mcp/internal_applications_version.go`
  - `internal/application/agentexecution/{db_action_snapshot.go,db_action_snapshot_test.go,start.go,regenerate.go,continue.go}`, `internal/runtimecomposition/composition.go`
- **Web (`apps/elitea-web`)**:
  - `src/features/pipelines/lib/flow-editor/constants/{flowEditor.constants.ts,runtimeContract.constants.ts,runtimeContract.constants.test.ts,nodeDefaults.constants.ts,nodeDocs.constants.ts,nodeFieldInfo.constants.ts}`
  - `src/features/pipelines/lib/flow-editor/helpers/node.helpers.tsx`
  - `src/features/pipelines/lib/{nodeSettings.helpers.ts,nodeSettings.helpers.test.ts,graphDbAdmission.helpers.ts,graphDbAdmission.helpers.test.ts,graphAdmission.nodes.ts,graphAdmission.nodeReads.ts}`
  - `src/features/pipelines/ui/nodes/{DbNode.tsx,DbNode.test.tsx}`
  - `src/features/pipelines/ui/settings/db-action/{DbActionSettings.tsx,DbStatementsEditor.tsx,dbAction.helpers.ts,dbAction.helpers.test.ts}`
  - `src/features/pipelines/ui/settings/NodeSettings.tsx`, `src/features/pipelines/ui/node-card-v2/nodeCardV2.helpers.ts`, `src/features/pipelines/ui/useFlowEditorNodeTypes.tsx`, `src/features/pipelines/ui/add-node/{nodeTypeDescriptions.ts,NodeTypeSelector.test.tsx,nodeTypeSelector.helpers.test.ts}`, `src/features/pipelines/ui/{AddNodeMenu.test.tsx,GraphExtensionsAdmission.test.tsx,ParallelAuthoringGate.test.tsx}`
  - `src/shared/i18n/en.json`, `e2e/journeys/pipelines/pipelines.lifecycle.spec.ts`

## Delivery gate properties

### Performance

- **Named bounds (`libs/rust/agent-runtime/src/graph/db_action.rs`, `services/elitea-main/internal/domain/pipelinelimits/db_nodes.go`)**:
  - Max raw node YAML: `64 KiB`; max SQL per statement: `64 KiB`; max statements per write tx: `16` (read: `1`); max params per statement: `100`; max scalar param: `64 KiB`; max `numeric` param: `1,024 B` and exponent `<= 16,383`; max `json` param: `4 MiB`, `10,000` elements, depth `32`.
  - Result bounds: inline rows `<= 1,000`, inline payload `<= 512 KiB` (overflow returns typed `db.result_too_large`); `result.mode: artifact` is explicitly refused across Rust, Go, and Web until a dedicated large-artifact upload path is wired.
  - Timeouts: read statement `<= 30 s`, write transaction `<= 120 s` (5b `settings.timeout_ms` cap `120,000 ms`), lock wait `5 s` (`SET LOCAL lock_timeout = '5000ms'` / `SET SESSION innodb_lock_wait_timeout = 5`), reconcile session-gone wait `<= 60 s`.
  - Concurrency: `DbConnectionLimits` bounds connections to `<= 4` per execution and `<= 32` per Worker across runs (`PipelineNativeAgentAssembler.db_worker_semaphore`); 5th concurrent request queues cleanly until a permit releases or its timeout expires.
- **Zero extra DB queries on non-DB saves**: `CheckDBActionOperations` returns immediately with 0 queries when a pipeline contains no `type: db` nodes (`repos/applications.go`).

### Durability

- **Read nodes**: Class **I** (idempotent retry inside 5b `settings:` budget; crash after `Started` re-runs cleanly).
- **Write nodes**:
  1. `RecoverableNode` appends a durable, claim-fenced `Started` journal entry before dispatch.
  2. `DbActionSqlClient::execute_write` starts the transaction, queries the backend session id (`pg_backend_pid()` / `CONNECTION_ID()`), preflights `SELECT effect_id FROM <marker_table> WHERE 1 = 0`, and persists the session id to the claim-fenced `DbSessionJournal` (`d1:` checkpoint thread on `PostgresCheckpointer`) **before** statement 1 executes.
  3. Statements `1..=16` (restricted to transactional DML: `INSERT`/`UPDATE`/`DELETE`/`MERGE`/`REPLACE`/`WITH`, refusing DDL and server/file/procedural commands) and `INSERT INTO <marker_table> (effect_id) VALUES (...)` commit atomically in one transaction.
  4. On crash recovery (`authority.recovering_started()`) or uncertain commit (`DbActionError::UnknownOutcome`), `reconcile_write` loads any recorded session id (failing closed to Class **C** if the session journal cannot be read), polls `pg_stat_activity` / `information_schema.processlist` bounded by `<= 60 s` until the backend session exits, then reads `<marker_table>` by `effect_id`:
     - Marker present -> **R** (`{committed: true, affected_counts: null}`, 0 re-runs).
     - Session gone & marker absent -> **I** (`VerifiedNoEffect`, runs write once).
     - Session alive past 60 s or unreadable -> **C** (`Interrupt::Dynamic` Reconcile card with exact `effect_id`, 0 blind repeats).
  5. `DbActionCommittedProjector` implements `NodeResultRecovery` (`DB_RECEIPT_AUDIENCE`) for operator-supplied `CommittedResult` and `VerifiedNoEffect` receipts.

### Resilience

- **Fail-closed admission & binding**: Missing or malformed `db_action_snapshot`, missing `DbSessionJournal`, disabled/unknown rule, write node against a read rule, or PG/MySQL placeholder mismatch fail closed at save, start, or compile/bind time.
- **Policy errors never swallowed**: `PolicyDenied`, `EgressRefused`, `Authentication`, and `Authorization` map to non-continuable failure classes even when `settings.on_error: continue` is set (`db_read_policy_denied_and_egress_refused_never_continue_even_with_on_error_continue`).
- **Desktop feature parity**: `cargo check --offline --locked -p elitea-agent-runtime` (without `toolkit-sql`) stays green.

### Security

- **Typed binds only**: `no_bind_free_execute_on_db_action_driver_path` asserts zero bind-free `sqlx::Executor::execute` / `raw_sql` calls on the DB action driver path. All user state enters through `BoundDbParam` and `sqlx` `.bind()`.
- **Egress guard & verified TLS**: `DbActionSqlClient::from_frozen_rule` reuses the `5e-1` `SqlClient` guarded dialer (`elitea-egress-guard` `DbEgressPermitSet` + `RunEgress`), DNS-rebinding-safe IP checks, and mandatory verified TLS (`VerifyFull` PG / `VerifyIdentity` MySQL, keeping RUSTSEC-2023-0071 unreachable).
- **Credentials by reference & redaction**: `type: db` YAML refuses host/port/username/password/url/dsn/configuration_id; Main freezes `db_action_snapshot` at start/regenerate/continue (after `freezeCurrentHTTPActionRequests` strips any caller-supplied `db_action_snapshot`) and unsecrets strictly `password` at claim time (`CurrentConfigurationsMaterializer`). Worker wraps password in `Zeroizing<String>`, redacts `Debug`, and `db_execution_never_logs_sentinel_password_sql_params_or_rows` captures `TRACE`-level logs proving 0 leaks.

## Recovery-guarantee rows

| Component × phase | Class | Enforced by | Proven by |
| --- | --- | --- | --- |
| Worker × P04 DB read node (`mode: read`) | **I** (read-only tx + 5b retry) | `db_action_runtime.rs` (`DbActionAttempt::run_read`), `db_action_driver.rs` (`execute_read` `BEGIN READ ONLY`/`START TRANSACTION READ ONLY`) | `db_read_class_i_retries_on_transient_timeout_then_succeeds`, `db_write_crash_window_all_cases` case 6 |
| Worker × P05 DB write node (`mode: write`) | **R / I / C** (session journal + bounded `<= 60 s` session-gone wait + `<marker_table>` lookup + `DB_RECEIPT_AUDIENCE` owner proof) | `db_action_runtime.rs` (`DbActionAttempt::run_write`, `DbActionCommittedProjector`), `node_attempts.rs` (`DbSessionJournal`), `db_action_driver.rs` (`execute_write`, `reconcile_write`) | `db_write_crash_window_all_cases` (cases 1–5), `db_committed_projector_verifies_receipt_and_rejects_tamper` (unit/mocked driver; live PG/MySQL crash acceptance pending stack run) |
| Main × P01 DB pipeline save & start snapshot freeze | **F** (fail closed on missing/disabled rule, mode/dialect mismatch, fan-out child, or unverified snapshot) | `pipelinelimits/db_nodes.go`, `repos/applications.go` (`CheckDBActionOperations`), `agentexecution/db_action_snapshot.go` (`attachFrozenDBActionSnapshot`) | `pipelinelimits/db_nodes_test.go`, `repos/applications_db_action_test.go`, `agentexecution/db_action_snapshot_test.go` |

## `rules/security.md` 13-category status

| Category | Status | Mechanism & Proving Test / Justification |
| --- | --- | --- |
| 1. Trust boundaries and identity | Applicable | Main strips caller-supplied `db_action_snapshot` (`http_action_snapshot.go:23`) before `attachFrozenDBActionSnapshot` freezes rules bound to `(projectID, applicationID, versionID)`; Worker verifies `DbActionFrozenSnapshotV1` `PolicyDigest` and `BindingDigest` before binding; `DbSessionJournal` enforces `StateWriterLease::ensure_current()` on `d1:` threads. Proven by `db_action_snapshot_test.go`, `frozen_snapshot_verifies_digests_redacts_secrets_and_rejects_tampering`, `db_committed_projector_verifies_receipt_and_rejects_tamper`. |
| 2. Authorization (object level) | Applicable | Save-time `CheckDBActionOperations` scopes rule lookup to route `projectID` (`repos/applications.go`); start-time `attachFrozenDBActionSnapshot` delegates to `5e-2` `DBActionCredentials.LoadFrozenRule` (live actor RBAC + private `sql` config ownership); Web editor calls only redacted `listDbActionRuleNames`. Proven by `applications_db_action_test.go`, `db_action_snapshot_test.go`. |
| 3. Input, parsing and amplification | Applicable | `deny_unknown_fields` + merge-key refusal + T-5E §3.5 bounds enforced identically in Rust (`db_action.rs`), Go (`db_nodes.go`), and Web (`graphDbAdmission.helpers.ts`); `DbConnectionLimits` (4/exec, 32/worker); inline rows `<= 1,000` / `<= 512 KiB`, JSON `<= 4 MiB` / 10k elems / depth 32. Proven by `enforces_statement_param_and_yaml_limits_at_boundary_and_plus_one`, `db_nodes_test.go`, `per_execution_connection_semaphore_caps_at_4_and_5th_waits_until_release`, `per_worker_connection_semaphore_caps_at_32_across_executions`. |
| 4. Injection and construction | Applicable | Zero SQL interpolation (`no_bind_free_execute_on_db_action_driver_path`); dialect-aware single-statement lexer + placeholder counter (`$1..$n` PG, `?` MySQL); `marker_table` validated against strict ASCII identifier regex and quoted per dialect; exact typed parameter coercion. Proven by `typed_param_binding_enforces_exact_types_bounds_and_injection_safety`, `dialect_aware_placeholder_counter_and_read_only_lexer`, `db_nodes_test.go`. |
| 5. Egress and SSRF | Applicable | `DbActionSqlClient` routes exclusively through `5e-1` `SqlClient` (`elitea-egress-guard` `DbEgressPermitSet` + `RunEgress`, DNS-rebinding protection, mandatory verified TLS `VerifyFull`/`VerifyIdentity`); `EgressRefused` never continued. Proven by `toolkits::sql_tests::sql_egress_guard_*`, `db_read_policy_denied_and_egress_refused_never_continue_even_with_on_error_continue`. |
| 6. Secrets | Applicable | Node YAML forbids host/port/username/password/url/dsn/configuration_id; `DbActionFrozenRuleV1` stores password in `Zeroizing<String>` and redacts `Debug`; sentinel log capture proves 0 leaks of password/SQL/params/rows. Proven by `rejects_unknown_fields_credentials_and_merge_keys`, `frozen_snapshot_verifies_digests_redacts_secrets_and_rejects_tampering`, `db_execution_never_logs_sentinel_password_sql_params_or_rows`, diff secret scan clean (`0` hits). |
| 7. Supply chain and deployment | Applicable | Zero new Rust, Go, or npm dependencies; `cargo deny --offline --all-features check advisories` (`advisories ok` in both workspaces); `govulncheck ./...` (`0` called vulnerabilities); `npm audit --audit-level=high` (`0` high/critical, 21 pre-existing moderate dev-dep advisories). |
| 8. Cross-layer differentials and version skew | Applicable | Single source of truth in `pipeline-node-admission-v1.json` and `pipeline-node-settings-v1.json` verified by all 3 layer parity tests (Rust, Go, Web); Go and Rust share exact `PolicyDigest` and `BindingDigest` wire encodings and PG `$n` reuse / MySQL `?` rules; ETL fixtures (`bronze_ingest.yaml`, `load_postgres.yaml`, `load_mysql.yaml`, `gold_build.yaml`) parse identically in Rust and Go. |
| 9. Agentic delegation and untrusted content isolation | Applicable | Untrusted pipeline state enters only as typed bind values, never SQL text or identifiers; `type: db` inside `Parallel`/`Map` fan-out children and saved child pipelines beneath fan-out is refused until `5e-4`; Main strips `db_action_snapshot` on saved child freeze. Proven by `db_node_in_parallel_and_map_fanout_refused_naming_node_and_5e4`, `db_nodes_test.go`. |
| 10. TOCTOU, concurrency races, and effect replay | Applicable | Per-execution (4) and per-Worker (32) semaphores; claim-fenced `DbSessionJournal` persisted before statement 1; atomic tx + `<marker_table>` insert; bounded `<= 60 s` session-gone wait + marker lookup prevents duplicate writes; Go tests `-race` clean. Proven by `db_write_crash_window_all_cases`, `db_action_driver::tests::per_*_connection_semaphore_*`. |
| 11. Sandbox escape and resource isolation | N/A | DB nodes run on Worker over guarded network SQL sockets (no local filesystem paths, no SQLite, no container/sandbox execution). |
| 12. AuthN, OAuth, PAT, and cryptographic hygiene | Applicable | Domain-separated SHA-256 digests (`elitea.db.rule.v1`, `elitea.runtime.db-frozen-rule.v1`, `elitea.db.statements.v1`, `elitea.db.params.v1`, `elitea.db.activation.v1`, `elitea.db.effect.v1`, `elitea.pipeline.db-session-journal.v1`) bind rule policy, snapshot scope, statements, and typed params; `DB_RECEIPT_AUDIENCE` verified on owner-proof receipts. |
| 13. RCE and infrastructure privilege escalation | Applicable | `type: db` cannot execute OS commands, read host files, load dynamic extensions, or reach internal cluster/metadata services: PostgreSQL `options_new_without_env` eliminates ambient `PG*` env/file seams (`postgres_options_new_without_env_eliminates_ambient_tls_file_seam`), SQLite/file DBs are out of scope, `egress-guard` blocks loopback/private/link-local/metadata/IPv4-mapped/NAT64 targets unless explicitly allowlisted, `mode: read` enforces DB-level read-only transactions (`BEGIN READ ONLY` / `START TRANSACTION READ ONLY`), and `mode: write` requires an admin-provisioned rule + `<marker_table>` and cannot run DDL/transaction control (`BEGIN`/`COMMIT`/`SET`/`COPY` etc. refused by single-statement lexer). |

## Verification, test counts, and skips

- **Rust `libs/rust`**:
  - `cargo fmt --all -- --check`: **PASS**
  - `cargo check --offline --locked -p elitea-agent-runtime` (desktop, no `toolkit-sql`): **PASS**
  - `cargo test --offline --locked -p elitea-agent-runtime --features toolkit-sql -- graph::db_action graph::node_settings toolkits::families::sql::db_action_driver toolkits::sql_tests`: **56 passed, 0 failed**
  - `cargo clippy --offline --locked -p elitea-agent-runtime --features toolkit-sql --all-targets -- -D warnings`: **PASS**
  - `cargo deny --offline --all-features check advisories`: **advisories ok**
- **Rust `services/elitea-worker-rust`**:
  - `cargo fmt --all -- --check`: **PASS**
  - `cargo test --offline --locked --lib -- agents::graph::db_action_tests agents::graph::node_admission_parity_tests agents::graph::fanout_families_parity_tests agents::graph::node_settings_tests agents::graph::http_action_tests agents::graph::node_recovery_owner`: **62 passed, 0 failed**
  - `cargo clippy --offline --locked --all-targets -- -D warnings`: **PASS**
  - `cargo deny --offline --all-features check advisories`: **advisories ok**
- **Go (`libs/go/faults` & `services/elitea-main`)**:
  - `libs/go/faults`: `go test ./... && go vet ./...` **PASS** (including `TestLegacyCodesOnlyShrink`, `TestEveryRegisteredCodeIsUsed`)
  - `services/elitea-main`: `go test -p 2 -count=1 -race` on `pipelinelimits`, `dbaction`, `agentexecution`, `storage/...`, `repos`, `mcp`, `runtimecomposition`: **PASS**
  - `go vet ./...`: **PASS**
  - `govulncheck ./...`: **0 called vulnerabilities** (`1` pre-existing uncalled module advisory)
- **Web (`apps/elitea-web`, Node `v24.19.0`)**:
  - `npm run typecheck`: **PASS** (`0` errors)
  - `npx oxlint -c .oxlintrc.json --deny-warnings`: **PASS** (`0` warnings, `0` errors across 6,909 files)
  - `npx vitest run --maxWorkers=2` on `src/features/pipelines/` (3,059 existing + 10 targeted files including `DbNode.test.tsx`, `dbAction.helpers.test.ts`, `graphDbAdmission.helpers.test.ts`, `runtimeContract.constants.test.ts`, `nodeSettings.helpers.test.ts`, `NodeTypeSelector.test.tsx`, `nodeTypeSelector.helpers.test.ts`, `AddNodeMenu.test.tsx`, `GraphExtensionsAdmission.test.tsx`, `ParallelAuthoringGate.test.tsx`): **ALL PASS**
  - Static gates (`check-budgets`, `i18n-backfill --check`, `check-testid-namespace`, `check-layer-cycle`, `check-dead-code`, `check-parity-manifest`, `theme-gate` 9/9 + 5 brandPack tests): **ALL PASS**
  - `npm audit --audit-level=high`: **0 high/critical** (21 pre-existing moderate dev-dep advisories)
- **Fixtures honesty & live acceptance**:
  - Unit tests use scripted `PipelineDbActionExecutor` / `MemorySessionJournal` doubles in Worker and fake `RuleLoader` in Main; `sql_tests.rs` proves live `sqlx` TLS handshakes (`VerifyFull` PG / `VerifyIdentity` MySQL) including `SSL_CERT_FILE` native root-CA loading. End-to-end live PostgreSQL 18 + MySQL 8.4 TLS execution, atomic `<marker_table>` writes, UI authoring, `5e-4` Parallel gate, and reload/restore persistence are verified below on disposable stack `p5e3v`.

## Live Disposable Stack & Real-Browser Acceptance Receipt (`23f37538d5ef`)

- **Verified HEAD**: `23f37538d5ef66e359c1037fe682f7b68333a792` (Draft PR #3162 CI: `45/45` green, `0` failing).
- **ETL TLS Warehouse Fixtures (`elitea-etl-fixtures`, `scripts/acceptance/etl/etlctl.py init && material && up && verify`)**: `"ok": true` — verified TLS-only PostgreSQL 18 (`warehouse-pg:5432`) and TLS-only MySQL 8.4 (`warehouse-mysql:3306`); `ELITEA_DB_EGRESS_ALLOWLIST` scoped to exact container IPs on `elitea-etl-fixtures`; test CA appended to Worker `SSL_CERT_FILE=/run/elitea-mcp-trust/mcp-mock-ca-bundle.pem` bundle (`153` certs).
- **Disposable Stack `p5e3v` (`verify-profile`: `50 passed, 0 failed`)**:
  - `elitea-main:p5e3-23f37538d` (`sha256:a718c0b62acf52d6ca16ca9ebdf2f1e23b438842ea63049882848a5088400317`, `binary-check` `/elitea-main` marker `db_action_snapshot` count=`2`)
  - `elitea-worker-rust:p5e3-23f37538d` (`sha256:89c4eb9bc359f7497370eb0346cfad813726f731a8733b6e926fe431824fefdf`, `binary-check` `/usr/local/bin/elitea-worker-rust` marker `db.marker_table_missing` count=`1`)
  - `elitea-web:p5e3-23f37538d` (`sha256:fe041e064d71197060a9afdbde0abb4d36f937c77dec23ad55d2f2d58cdcd2f5`, `binary-check` `/usr/share/nginx/html/spa` marker `belongs on the project DB action rule or SQL credential, never on the pipeline node.` count=`1`)
- **Real-browser verification (Project `1` `promptlib_public`, user `admin@centry.user`)**:
  - **SQL credentials (`type: sql`, `shared: true`)**: `warehouse-pg-loader` (`id=27`, `warehouse-pg:5432`, `etl_loader`) and `warehouse-mysql-loader` (`id=28`, `warehouse-mysql:3306`, `etl_loader`).
  - **Project `1` `Settings > DB actions` rules (`database_name: warehouse`, enabled)**:
    - `warehouse_pg.write` (`id=1`, `postgres`, `write`, `configuration_id=27`, `marker_table: etl.elitea_effects`)
    - `warehouse_pg.read` (`id=2`, `postgres`, `read`, `configuration_id=27`)
    - `warehouse_mysql.write` (`id=3`, `mysql`, `write`, `configuration_id=28`, `marker_table: elitea_effects`)
    - `warehouse_mysql.read` (`id=4`, `mysql`, `read`, `configuration_id=28`)
  - **Authoring UI & `5e-4` gate**: `Add node > DB` selectable, `DbActionSettings` rendered cleanly, and placing `type: db` inside `Parallel` surfaced the typed `5e-4` refusal issue in the editor without crashing.
  - **Live pipeline `db5e3-pg-mysql-live`** (App `1`, Version `1`, Execution `5a14a77d0d218aba22ed8bb0a2c11acf`, no `printer` node — direct terminal state output):
    - **SUCCEEDED** (`1s`, `TERMINAL`) chaining PG 18 `write` (`VerifyFull`) -> PG 18 `read` (`VerifyFull`) -> MySQL 8.4 `write` (`VerifyIdentity`) -> MySQL 8.4 `read` (`VerifyIdentity`), emitting `PG={"run_id":"p5e3-live-run-1","status":"merged"} | MYSQL={"run_id":"p5e3-live-run-1","status":"merged"}`.
    - Hard reload persistence (`page.reload()`), second hard reload, and Run History `Restore Test` verified (`0` console errors, `0` uncaught `pageerror`s, `0` post-login HTTP >= 400 responses, `0` Worker DB/TLS error logs).
- **Warehouse user & atomic `<marker_table>` verification**:
  - PostgreSQL 18 (`warehouse-pg`, TLS `verify-full`): `etl.etl_runs` confirmed `p5e3-live-run-1|merged`; `etl.elitea_effects` count `1` (`effect_id: e75905414b8506de4f1557cb004eeeb23465c252ac5c1e7805e14b0f101ee1d9`).
  - MySQL 8.4 (`warehouse-mysql`, TLS `VERIFY_IDENTITY`): `etl_runs` confirmed `p5e3-live-run-1` / `merged`; `elitea_effects` count `1` (`effect_id: 39461fbc24bcadf4609d518fc24c0dd09dbd36633ceff783f59a0ddb7afea856`).
- **Teardown**: Both `p5e3v` (`--volumes`) and `elitea-etl-fixtures` (`etlctl.py down`) torn down cleanly (`0` remaining containers).

## Review hardening items closed

- **SEC-01**: Static continuation (`continue_static.go`) and fan-out wake admission (`fanout_wake_admitter.go`) re-freeze and re-authorize `db_action_snapshot` on every resume/wake, and `freezeDBActionSnapshotOnInput` strips any pre-existing `db_action_snapshot` before validation.
- **SEC-02**: `DbActionAttempt::run_write` fails closed to Class **C** (`UnknownExternalEffect`) when `session_journal.load_session` returns an error on uncertain write outcomes, without skipping session-gone wait.
- **SEC-03**: Worker binds `DbActionFrozenSnapshotV1` against claimed `(project_id, application_id, version_id)` at profile validation, runtime binding (`ClaimBoundRuntimeContextAuthority`), and nested composition; `public_application_details` strips `db_action_snapshot` so claim-materialized credentials never enter public event metadata.
- **SEC-04**: SQL lexers treat PostgreSQL `U&"..."` and MySQL backtick identifiers with literal backslashes, MySQL session validation refuses `ANSI_QUOTES` alongside `NO_BACKSLASH_ESCAPES`, and `mode: write` restricts statements to transactional DML (`INSERT`/`UPDATE`/`DELETE`/`MERGE`/`REPLACE`/`WITH`), refusing DDL, `INTO OUTFILE`/`DUMPFILE`, and server/file/procedural commands.
- **SEC-05**: Missing user tables map to `InvalidInput` (reserving `MarkerTableMissing` strictly for marker preflight/insert/reconcile), write preflight validates `SELECT effect_id FROM <marker_table> WHERE 1 = 0` and pre-validates all `numeric` parameters before dispatch, and exact decimal inputs are bounded to `1,024` bytes and exponent magnitude `<= 16,383`.
- **SEC-06**: `result.mode: artifact` is explicitly refused across Rust, Go, and Web until a dedicated large-artifact upload transport is wired.
- **SEC-07**: Cross-layer parity tightened for explicit YAML `null` fields, control characters in SQL, required `result.mode`, `result.max_rows` scope, and documentation accuracy.

## Follow-ups

- **5e-4**: Admit `type: db` inside `Parallel` and `Map` fan-out children (`scope_ref`, child-scoped `effect_id`, per-execution connection semaphore vs Map concurrency).
- **Large-result artifact upload**: Wire streaming artifact upload for `result.mode: artifact` once a >64 KiB upload path exists.
