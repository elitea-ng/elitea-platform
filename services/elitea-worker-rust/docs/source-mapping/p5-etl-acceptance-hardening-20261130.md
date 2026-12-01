# Point 5 ETL Live Acceptance Hardening (`p5etl`, PR 1)

| Item | Value |
| --- | --- |
| Date | 2026-11-30 |
| Branch | `fix/p5-etl-acceptance-bugs` (based on `origin/main` `6fa565a96`) |
| Scope | Fix 6 runtime/UI defects uncovered by live Point 5 ETL acceptance (`etl_job` on `p5etl`): (1) `execution_jobs` vs `execution_claims` AB-BA deadlock (`SQLSTATE 40P01`) + misclassified transient DB errors on `RegisterSavedChildScope`, (2) false `SizeLimit` rejection for multi-output `structured_output: true` Code nodes, (3) legacy `llm_settings.integration_uid` Main/Worker schema skew, (4) `/toolkit_available_tools` 400s for `type: 'application'` toolkits, (5) mislabeled `llm - <name>` fan-out member actions & blank modal panes, and (6) `agent_event.invalid_state` when an LLM node transitions to a `printer` pause node (`compose_answer -> print_answer`). |
| Components | Go Main (`services/elitea-main`), Rust Worker (`services/elitea-worker-rust`), Web (`apps/elitea-web`), Docs (`services/elitea-worker-rust/docs/source-mapping`). |
| Migrations | Zero new SQL migrations. Zero new feature flags. |

## Business behaviour and root causes fixed

1. **Issue 1 — `execution_jobs -> execution_claims` AB-BA lock ordering (`40P01`) and error classification:**
   - **Root cause (`p5etl` execution `516b8ccaf1632cf8e2479dcc6a774e43`):** Canonical claim/job lock ordering across Main (`codeAccessSQL`, `agent_claim_authority.go`, `agent_steering.go`, `node_events.go`, `output_inbox.go`) locks `elitea_runtime.execution_jobs j` first and `elitea_runtime.execution_claims c` second. Three queries inverted that order (`FOR SHARE OF c,j...` in `savedChildClaimSQL`, `lockHTTPActionClaim`, `lockCodeCallClaim`), and `CaptureFrozenSavedChildVersion` upgraded `execution_jobs` from `FOR SHARE` to `FOR UPDATE`. When `publish -> send_webhook` called `RegisterSavedChildScope` concurrently with a sandbox/code lock, PostgreSQL hit `SQLSTATE 40P01` after `1.0 s` `deadlock_timeout`, and `readSavedChildClaim` / `readRegistered` / `CaptureFrozenSavedChildVersion` collapsed all DB errors to `scope.ErrDenied` (`PermissionDenied` -> `NodeFailureClass::AuthorizationDenied`).
   - **Fix:** Unified `FROM execution_jobs j JOIN execution_claims c ... FOR SHARE OF j,c...` across `execution_child_scopes.go`, `http_action_effects.go`, and `code_platform_calls.go`; replaced the `FOR UPDATE` upgrade in `execution_child_captures.go` with per-`(execution_id, generation)` `pg_advisory_xact_lock`; preserved `ErrUnavailable` via `classifyScopeQueryErr` and `normalizeScopeTxErr` across `execution_child_scopes.go`, `execution_child_captures.go`, `http_action_effects.go`, and `code_platform_calls.go`; added safe `WARN` logging (`execution_id`, `generation`, `family_kind`, `node_id`, `owned_node_id`, `grpc_code`, `reason`) on Main `RegisterSavedChildScope` refusal and Worker `HttpActionAttempt`/`DbActionAttempt` `resolve_scope_ref` failures.
2. **Issue 2 — Structured multi-output Code node `SizeLimit` false positive (`code_result.rs`):**
   - `project_code_receipt` multiplied total `result_bytes.len()` by `outputs.len()` even when `structured_output: true` distributed disjoint fields across outputs (e.g. `silver_transform` 7 outputs). Now bounds `result_bytes.len() <= 512 KiB`, `outputs.len() <= 256`, `values.len() <= 256`, pre-clone fallback amplification for missing declared keys, and final serialized patch `MAX_STATE_BYTES` (`512 KiB`) in `CodeStateBoundary::validate_updates`.
3. **Issue 3 — `llm_settings.integration_uid` Main/Worker schema skew (`tools.go`):**
   - `CurrentApplicationToolSnapshotService.resolveCurrentAgentModel` deleted `openai_compatible` but left legacy `integration_uid` in `llm_settings`, which Rust Worker `validate_model` rejects on strict key allowlist. Main now deletes `integration_uid` alongside `openai_compatible` and never honors caller-supplied `integration_uid`.
4. **Issue 4 — Flow editor `/toolkit_available_tools` 400s on `type: 'application'` toolkits (`useFunctionInputMapping.ts`, `LoopToolSelect.tsx`):**
   - Added `toolkit.type === 'application'` exclusion to `shouldReadToolCatalogue` and `LoopToolSelect` dynamic tool query gating, avoiding spurious backend `400 toolkit.settings_unresolved` requests for saved application references.
5. **Issue 5 — Web Run View fan-out member type and modal details (`chatStreamFanoutFrames.ts`, `ActionView.tsx`, `ToolModal.tsx`, `fanoutMemberDetails.ts`):**
   - Stopped hardcoding `TOOL_ACTION_TYPES.Llm` in `memberAction`; now uses `status.fanout_v1.kind === 'map' ? 'map' : 'parallel'`, sets `isError: status.status === 'failed'`, and records `fanout_status`. `ActionView` and `ToolModal` display safe plain-text status/JSON metadata fallbacks when a direct `HTTP`/`DB` member or empty restored fan-out pin has no text delta or trace body, without raw HTML or spurious `traceStepDetail` fetches.
6. **Issue 6 — `printer_pause` after completed LLM turn rejected with `agent_event.invalid_state` (`events.rs`):**
   - **Root cause (`p5etl` execution `0f520d49700867a1c451c768a5bda368`):** `AgentEventProjector::project_pipeline_printer` (`events.rs:2539`) only accepted `ProjectionState::Started`, unlike `project_pipeline_static` (`events.rs:2514`), `project_pipeline_hitl` (`events.rs:2563`), and `project_fanout_parked` (`events.rs:2015`) which all allow `ProjectionState::Started | ProjectionState::Complete(_)`. When an LLM node (`compose_answer`) completed its model turn (`ProjectionState::Complete(_)`) and transitioned into a `printer` pause node (`print_answer`), `project_pipeline_printer` rejected the valid `elitea.pipeline.printer_pause` interrupt with `AgentEventProjectionError::invalid_state()`.
   - **Fix:** Allowed `ProjectionState::Started | ProjectionState::Complete(_)` (still failing closed when `!self.active_tools.is_empty()`) in `project_pipeline_printer` (`events.rs:2544`).

## Changed paths

- **Go Main (`services/elitea-main`)**:
  - `internal/infra/db/repos/{execution_child_scopes.go,execution_child_scopes_test.go,execution_child_captures.go,http_action_effects.go,code_platform_calls.go,http_saved_child_shape_postgres_integration_test.go}`
  - `internal/infra/storage/{runtime_saved_child_scope.go,runtime_http_action_test.go}`
  - `internal/application/agentexecution/{tools.go,tools_test.go}`
- **Rust Worker (`services/elitea-worker-rust`)**:
  - `src/agents/{events.rs,events_tests.rs}`
  - `src/agents/graph/{http_action_runtime.rs,db_action_runtime.rs,code_result.rs}`
- **Web (`apps/elitea-web`)**:
  - `src/features/pipelines/lib/flow-editor/hooks/{useFunctionInputMapping.ts,useFunctionInputMapping.test.tsx}`
  - `src/features/pipelines/ui/select/LoopToolSelect.tsx`
  - `src/features/chat-messages/lib/{chatStreamFanoutFrames.ts,chatStreamFanoutFrames.test.ts,fanoutMemberDetails.ts}`
  - `src/features/chat-messages/ui/{ActionView.tsx,ActionView.test.tsx,ToolModal.tsx,ToolModal.test.tsx}`

## Performance, Durability, Resilience & Security Controls

| Property | Mechanism (`path:line`) | Proving Test / Evidence | Measured Result |
| --- | --- | --- | --- |
| Performance | Lock acquisition takes `pg_advisory_xact_lock` only inside `CaptureFrozenSavedChildVersion` (`execution_child_captures.go:37`) and `RegisterSavedChild` (`execution_child_scopes.go:267`) without `FOR UPDATE` lock upgrades on `execution_jobs`; `shouldReadToolCatalogue` (`useFunctionInputMapping.ts:212`) eliminates spurious catalogue HTTP calls. | `TestPostgresSavedChildAndCodeLockOrderHasZeroDeadlocks`, `useFunctionInputMapping.test.tsx` | Concurrency proof in `0.33 s` with 0 deadlocks on PG 18; 0 `/toolkit_available_tools` 400s in live Flow Editor check across all 8 `etl_job` nodes. |
| Durability | Transient DB/tx errors (`40P01`/`40001`/reset) in `readSavedChildClaim`, `readSavedChildWire`, `readRegistered`, `ReadRegisteredSavedChildScope`, `RegisterSavedChild`, `CaptureFrozenSavedChildVersion`, `ReadFrozenSavedChildVersion`, `lockHTTPActionClaim`, `lockActiveSavedChildScopeChain`, `lockCodeCallClaim` return retryable `ErrUnavailable` (`Unavailable`) while preserving Worker journal `NoExternalEffect` safety until pre-dispatch retry succeeds. | `TestSavedChildAndClaimQueriesClassifyTransientDBErrorsAsUnavailable`, `http_action_tests::scope_registration_retries_transient_unavailable_within_attempt_zero` | `40P01` classified as `ErrUnavailable`; `pgx.ErrNoRows` fails closed (`ErrDenied` / `ErrUnauthorized`). |
| Resilience | Canonical `execution_jobs -> execution_claims` lock order prevents AB-BA deadlocks across HTTP, DB, SavedChild, and Code transactions (`execution_child_scopes.go:51`, `http_action_effects.go:312`, `code_platform_calls.go:30`). `project_code_receipt` (`code_result.rs:92`) avoids false `SizeLimit` on structured multi-outputs while capping fallback cloning + total patch at `<= 512 KiB`. `project_pipeline_printer` (`events.rs:2539`) handles `LLM -> printer` transitions cleanly. | `structured_multi_output_projects_without_false_size_multiplication`, `structured_output_enforces_size_limit_and_missing_key_amplification`, `printer_pause_after_completed_llm_turn_projects_and_finishes_cleanly` | 7x15 KiB structured output passes; >512 KiB or missing-key amplification fails with `SizeLimit`; live `etl_job` `smoke-3` settles `SUCCEEDED`. |
| Security | Fail-closed authz preserved when rows are absent (`pgx.ErrNoRows` -> `ErrDenied`/`ErrUnauthorized`/`CodePolicyDenied`) and when `active_tools` is non-empty on `project_pipeline_printer`; `integration_uid` + `openai_compatible` stripped unconditionally (`tools.go:771`); `WARN` logs contain only bounded IDs/codes/reasons (`runtime_saved_child_scope.go`, `http_action_runtime.rs`, `db_action_runtime.rs`); Web renders plain text / CodeMirror text with zero raw HTML or `style` injection (`fanoutMemberDetails.ts`). | `TestFreezeCurrentApplicationVersionStripsLegacyIntegrationUIDAndOpenAICompatible`, `TestRegisterSavedChildScopeRPC`, `ToolModal.test.tsx`, `ActionView.test.tsx` | `integration_uid` stripped; log capture verified free of URL/payload secrets; `govulncheck` / `cargo-deny` / `npm audit`: 0 affected findings. |

## Recovery Guarantees (§2)

| Component × Phase | Class | Enforcing Code (`path:line`) | Proving Test |
| --- | --- | --- | --- |
| Main × `RegisterSavedChildScope` & `CaptureFrozenSavedChildVersion` | **I — Idempotent retry** | `execution_child_scopes.go:51-395`, `execution_child_captures.go:20-97` | `TestPostgresSavedChildAndCodeLockOrderHasZeroDeadlocks`, `TestSavedChildAndClaimQueriesClassifyTransientDBErrorsAsUnavailable` |
| Main × `ExecuteHTTPAction` (`lockHTTPActionClaim` / `lockActiveSavedChildScopeChain`) | **I — Idempotent retry** (pre-dispatch) / **C — Reconcile** (post-`Begin`) | `http_action_effects.go:312-415` | `TestSavedChildAndClaimQueriesClassifyTransientDBErrorsAsUnavailable`, `TestPostgresSavedChildHTTPScopeConcurrentRegistrations` |
| Worker × `HttpActionAttempt` / `DbActionAttempt` `resolve_scope_ref_with_retry` | **I — Idempotent retry** | `http_action_runtime.rs:154-230`, `db_action_runtime.rs:387-455` | `scope_registration_retries_transient_unavailable_within_attempt_zero`, `fanout_db_child_fails_closed_without_or_denied_scope_and_retries_transient_unavailable` |
| Worker × `project_code_receipt` (`structured_output: true` multi-output) | **R — Resume** | `code_result.rs:92-186` | `structured_multi_output_projects_without_false_size_multiplication`, `structured_output_enforces_size_limit_and_missing_key_amplification` |
| Worker × `project_pipeline_printer` (after completed LLM turn) | **R — Resume** | `events.rs:2539-2561` | `printer_pause_after_completed_llm_turn_projects_and_finishes_cleanly` |
| Main × `resolveCurrentAgentModel` (`integration_uid` strip) | **I — Idempotent retry** (start/freeze) | `tools.go:768-775` | `TestFreezeCurrentApplicationVersionStripsLegacyIntegrationUIDAndOpenAICompatible` |
| Web × Fan-out Run View & Flow Editor | **R — Resume** (UI frame projection) | `chatStreamFanoutFrames.ts:99-118`, `ActionView.tsx`, `ToolModal.tsx:117-125`, `useFunctionInputMapping.ts:212` | `chatStreamFanoutFrames.test.ts`, `ActionView.test.tsx`, `ToolModal.test.tsx`, `useFunctionInputMapping.test.tsx` |

## Verification, Scans & Live Evidence

- **Go Main** (`-count=1`, uncached after final edits):
  - `ELITEA_TEST_DATABASE_URL="<disposable-pg18-dsn>" go test -count=1 -v ./internal/infra/db/repos -run 'TestRegisterSavedChild|TestDurableToolPipelineThread|TestVerifyCapturedSavedToolFamily|TestSavedChildAndClaimQueries|TestPostgresSavedChildHTTPScopeConcurrentRegistrations|TestPostgresSavedChildAndCodeLockOrderHasZeroDeadlocks'`: PASS (`17.271 s`; concurrent registration `0.24 s`, zero deadlocks `0.33 s` on PostgreSQL 18)
  - `go test -count=1 -v ./internal/infra/storage -run 'TestRegisterSavedChildScope|TestHTTPAdmitter'`: PASS (`26.192 s`)
  - `go test -count=1 -v ./internal/application/agentexecution -run 'TestFreezeCurrentApplicationVersion|TestContinuePipelineStaticHTTPOrDB|Test.*DBAction'`: PASS (`14.451 s`, 5 tests passed)
  - `go vet ./...`: PASS
  - `govulncheck ./...`: `0` affected vulnerabilities (`1` unused dependency vuln in module graph)
- **Clean-context 4-pass security & code review**: PASS (`0` runtime/code vulnerabilities across Go/Rust/Web; Finding 1 doc redaction & Findings 2–3 test/README polish closed prior to PR submission)
- **Rust Worker** (after final edits):
  - `cargo fmt --all -- --check`: PASS
  - `cargo clippy --offline --locked --all-targets -- -D warnings`: PASS
  - `cargo test --offline --locked --lib -- agents::graph::code_result agents::graph::http_action agents::graph::db_action agents::events_tests agents::graph::printer_tests`: `117 passed; 0 failed` (`3290 filtered out`, `1.08 s`)
  - `cargo-deny --offline --all-features check advisories`: `advisories ok`
- **Web (`apps/elitea-web`)** (after final edits, Node v24):
  - `npx vitest run --config vitest.config.ts --project node ...` (`useFunctionInputMapping.test.tsx` 28, `chatStreamFanoutFrames.test.ts` 18, `ActionView.test.tsx` 4, `ToolModal.test.tsx` 14): `4 passed` files, `64 passed` tests
  - `npm run typecheck` (`tsc --noEmit`): PASS
  - `npx oxlint -c .oxlintrc.json --deny-warnings` on all 10 touched files: `0` warnings, `0` errors
  - `node scripts/check-budgets.mjs`: OK (`7809` files within §3.5 budgets)
  - `npm audit --omit=dev`: `0` vulnerabilities
- **Secret scan**: Clean (`0` secret patterns in `git diff` + new untracked files)
- **Built images & `#1160` binary checks (`--platform linux/arm64`)**:
  - `ghcr.io/elitea-ng/elitea-main:etl-fix1` (`sha256:fb3403ec899e18d37b50f748a072b89576d368633c6e5940e7d3309d63dd4233`): `stack.sh binary-check --path /elitea-main` marker `"saved child scope registration refused"` -> `OK (count=1)`
  - `ghcr.io/elitea-ng/elitea-worker-rust:etl-fix1` (`sha256:9c65fd47035c831c843c9a5ce2ffeef3c5f279b6247565723df167cbf0972ac1`): `stack.sh binary-check --path /usr/local/bin/elitea-worker-rust` marker `"scope_provider_missing"` -> `OK (count=1)`
  - `ghcr.io/elitea-ng/elitea-web:etl-fix1` (`sha256:f456424adaf03e2c39636c03a552a795981287d76c45f6941a4635a61beb4ccc`): `stack.sh binary-check --path /usr/share/nginx/html/spa` marker `"Parallel branch"` -> `OK (count=3)`
- **Live `p5etl` acceptance (`orders-1k smoke-3`, no response mocks)**:
  - Stack `p5etl` (`http://p5etl.localhost:18600/app/`), `verify-profile --name p5etl`: `50 passed, 0 failed`.
  - Issue 4 Flow Editor check on `etl_job` (app 8, ver 8) across all 8 nodes (`bronze_ingest`, `per_batch`, `batch_worker`, `load_both`, `load_pg`, `load_my`, `publish`, `write_report`): `0` `/toolkit_available_tools` 400s, `0` console errors, `0` `toolkit.settings_unresolved` warnings in `elitea-main`.
  - Real browser run on `http://p5etl.localhost:18600/app/chat/15`, Execution ID `d1533faef38589218119d9219e8de956`, `run_id = smoke-3-0e914db580d015e2`: completed cleanly with **zero** error banner (`The runtime operation failed.` did not appear), displaying full summary (1,000 rows, 988 valid, 12 rejected, gold totals `988` orders / `5,451` qty / `USD 1,253,957.30`, report `/etl/reports/report-smoke-3-0e914db580d015e2.json`, webhook status `201`) and printer prompt.
  - Live Run View & `ToolModal`: `map - silver_batch`, `parallel - publish_report`, and `parallel - send_webhook` rendered with non-empty `INPUT` JSON metadata and `OUTPUT` status summaries.
  - Hard `page.reload()` on `/app/chat/15`: `0` HTTP `>= 400` responses (50 requests), `0` console errors, final summary persisted cleanly, reopened persisted `tool - publish_report` modal rendered full `INPUT` and `OUTPUT`.
  - Backend ground truth:
    - `elitea_runtime.execution_jobs`: `state = 'SUCCEEDED'`, `terminal_error_code` empty.
    - `elitea_runtime.execution_settlements`: `disposition = 'SUCCEEDED'`, `error_code` empty (`terminal_sequence = 577`).
    - `elitea_runtime.execution_http_effects`: 4 `completed` effects (`enrich_fx` x3 `200`, `etl_webhook.complete` `201`, `seq: 16`).
    - `elitea_runtime.execution_saved_child_scopes`: 7 `active` scopes.
    - `warehouse-pg` `etl.fact_orders`: `988` rows, `qty_sum = 5451`, `net_sum = 1253957.30` for `smoke-3-0e914db580d015e2`; `0` PG `40P01` deadlocks; `0` worker/main scope or projection errors.
  - Fixture origin: `etl_job` (app 8, ver 8) + project 1 resources were created/seeded on `p5etl` prior to this fix branch via authenticated API/ETL fixture harness, then executed live through the real browser UI against `warehouse-pg`, `warehouse-mysql`, `etl-mocks`, and `llm-gateway`.

## Follow-ups

1. **Persisted trace steps for `agent_fanout_member` and direct `type: http` / `type: db` nodes across chat reload:** Today `p_<id>.chat_message_trace_step` (`agent_trace.go:315`) persists `partial_message.tool_calls` and `thinking_steps`, while `agent_fanout_member` frames and direct `type: http` / `type: db` branches without nested `tool_call` events only stream live and do not appear in the post-reload persisted trace tree (observed on `send_webhook` after `/app/chat/14` & `/app/chat/15` reload). Handle in a dedicated persistence PR.
2. **PR 2 (`pipeline.saved_code.nested`):** Nested saved-application Code execution (`silver_clean -> silver_batch`).
3. **PR 3 (`Parallel` direct `type: toolkit` branch):** Allow direct `type: toolkit` nodes inside `Parallel` (`etl_job -> publish -> write_report` without wrapper sub-pipeline).
