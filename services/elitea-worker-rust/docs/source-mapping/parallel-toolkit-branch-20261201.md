# Direct `type: toolkit` Nodes as Fixed `Parallel` Branches (PR 3)

| Item | Value |
| --- | --- |
| Date | 2026-12-01 |
| Branch | `feat/parallel-toolkit-branch` (based on `origin/main`) |
| Scope | Admit direct `type: toolkit` nodes as fixed `Parallel` branches ONLY across the shared contract, Go Main, Rust Worker, and Web pipeline editor. Keep `Map` worker `type: toolkit` and all `type: mcp` fan-out children explicitly refused. |
| Components | Shared contract (`libs/proto/contracts/pipeline-fanout-child-families-v1.json`), Go Main (`services/elitea-main`), Rust Worker (`services/elitea-worker-rust`), Web pipeline editor (`apps/elitea-web`), and docs. |

## Business behaviour and deliberate exclusions

- **Admitted behaviour from current platform / ETL fixtures**:
  - A fixed `Parallel` branch (`type: parallel`) can directly own a `type: toolkit` node (for example `scripts/acceptance/etl/pipelines/etl_job.yaml`'s `publish` node running `write_report` (`type: toolkit`, `output: [output]`) alongside `send_webhook` (`type: http`)).
  - Owned `type: toolkit` branches resolve their `input_mapping` (`fixed`, `variable`, and `fstring` placeholders) and declared `input` keys from parent state, write declared outputs (including builtin keys such as `output`), support automatic `settings:` (`retry_on_fail`, `max_tries`, `wait_between_tries_ms`, `on_error`, `always_output_data`, `execute_once`, `timeout_ms`), and support sensitive-tool HITL confirmation (`approve`, `reject`, `block_with_comment`).
- **Deliberately not ported / excluded**:
  - **Legacy unjournaled effectful execution**: effectful `type: toolkit` tools inside `Parallel` branches never execute without a current fenced `NodeAttemptJournal`; missing journal fails closed with `EFFECT_WRITER_UNAVAILABLE_CODE` (`graph.fanout.child_tool_unavailable` in `Parallel`), and mid-write lease loss / uncommitted `Started` journals never repeat (`CALL_MAY_HAVE_STARTED_CODE` -> `BRANCH_MAY_HAVE_STARTED_CODE`).
  - **Cross-boundary `node_errors` leakage**: owned `type: toolkit` nodes cannot map `node_errors` via `input_mapping` (refused at save/compile time across Main, Worker, and Web), and runtime `project_input` strips `node_errors` from `parent_view`.
  - **`Map` `type: toolkit` and all `type: mcp` fan-out children**: explicitly kept refused with `FanoutChildRefusal::Kind` / `PIPELINE_PARALLEL_BRANCH_UNSUPPORTED` / `PIPELINE_MAP_FORM_UNSUPPORTED`.

## Changed paths

- **Shared contract**:
  - `libs/proto/contracts/pipeline-fanout-child-families-v1.json`
- **Go Main (`services/elitea-main`)**:
  - `internal/domain/pipelinelimits/limits.go`
  - `internal/domain/pipelinelimits/node_settings.go`
  - `internal/domain/pipelinelimits/fanout_families_test.go`
  - `internal/domain/pipelinelimits/node_types_test.go`
  - `internal/domain/pipelinelimits/node_settings_test.go`
  - `internal/domain/pipelinelimits/start_test.go`
- **Rust Worker (`services/elitea-worker-rust`)**:
  - `src/agents/graph/direct_tool.rs`
  - `src/agents/graph/node_settings_definition.rs`
  - `src/agents/graph/parallel_compiler.rs`
  - `src/agents/graph/mod.rs`
  - `src/agents/graph/fanout_families_parity_tests.rs`
  - `src/agents/graph/parallel_compiler_tests.rs`
  - `src/agents/graph/parallel_compiler_map_tests.rs`
  - `src/agents/graph/parallel_compiler_map_agent_tests.rs`
  - `src/agents/graph/parallel_cards_tests.rs`
  - `src/agents/graph/parallel_toolkit_tests.rs`
- **Web (`apps/elitea-web`)**:
  - `src/features/pipelines/lib/graphExtensions.types.ts`
  - `src/features/pipelines/lib/graphParallelAdmission.helpers.ts`
  - `src/features/pipelines/lib/nodeSettings.helpers.ts`
  - `src/features/pipelines/ui/settings/parallel/ParallelBranches.tsx`
  - `src/shared/i18n/en.json`
  - `src/features/pipelines/lib/graphExtensions.families.test.ts`
  - `src/features/pipelines/lib/graphParallelAdmission.helpers.test.ts`
  - `src/features/pipelines/lib/nodeSettings.helpers.test.ts`
  - `src/features/pipelines/ui/settings/parallel/ParallelSettings.test.tsx`
- **Docs**:
  - `services/elitea-worker-rust/docs/source-mapping/parallel-toolkit-branch-20261201.md`
  - `services/elitea-worker-rust/docs/source-mapping/README.md`

## Properties (Performance, Durability, Resilience, Security)

| Property | Mechanism (`path:line`) | Proving test | Measured result |
| --- | --- | --- | --- |
| **Performance** | `ToolkitChild::read_keys` (`parallel_compiler.rs:1134-1155`) and `project_visit_child_input` (`parallel_compiler.rs:2615-2634`) project only declared `input_keys()`, `mapped_variables()`, and known `template_keys()` into a strict 1-node `StateSchema` (`compile_toolkit_branch`, `parallel_compiler.rs:1891-1963`) with `with_max_concurrency(1)` and `with_strict_channels()`, avoiding full parent-state copies or nested subgraphs. | `parallel_toolkit_tests::parallel_toolkit_alongside_http_and_etl_publish_fixture_execute_cleanly` | Only `report_name` and `report_json` mapped/copied; 1 tool call + 1 HTTP call completed cleanly. |
| **Durability** | Visit-scoped child journal identity via `toolkit_child_visit` (`b"elitea.graph.fanout.toolkit-child-visit.v1\0"`, `parallel_compiler.rs:2636-2652`) inserted as `APPLICATION_VISIT_STATE_KEY`; domain-separated branch definition digest `b"elitea.graph.fanout.owned-toolkit.v1\0"` folded with `settings_digest` (`parallel_compiler.rs:2093-2100`); `DirectToolNode` binds `execution.node_recovery()` (`parallel_compiler.rs:1906-1908`); `DIRECT_TOOL_RESUME_STATE_KEY` omits `.with_default(Value::Null)` so sensitive-tool resume maps survive checkpoint/restore cleanly (`parallel_compiler.rs:1929-1930`). | `parallel_toolkit_tests::effectful_toolkit_branch_recovery_replay_may_have_started_and_writer_unavailable`, `parallel_toolkit_tests::sensitive_toolkit_branch_pause_approve_and_reject_blocking` | Class R replay after cleared checkpoints performs `0` tool repeats (`effect_calls == 1`); mid-write lease loss fails closed with `BRANCH_MAY_HAVE_STARTED_CODE` and `0` repeats; sensitive pause/approve executes `1` time and pause/reject executes `0` times. |
| **Resilience** | `compile_toolkit_branch` sets `.with_events(None)` (`parallel_compiler.rs:1904`) so branch failures stay branch-scoped (`Parallel` join/settings) rather than emitting `ExecutionFailed` on the root event channel; read-only tools admit `settings:` (`retry_on_fail`, `on_error: continue`, `always_output_data`, `parallel_compiler.rs:1909-1911`, `1931-1944`); `project_result` treats both boolean `true` and non-empty string `_pipeline_blocked` as `ParallelBranchTerminal::Blocked` (`parallel_compiler.rs:2360-2365`) and mirrors `builtin_state_type` validation (`direct_tool.rs:2460`, `parallel_compiler.rs:2379-2388`). | `parallel_toolkit_tests::read_only_toolkit_branch_settings_and_c4_node_errors_isolation`, `parallel_toolkit_tests::sensitive_toolkit_branch_pause_approve_and_reject_blocking`, `pipelinelimits/node_settings_test.go::TestNodeSettingsParallelToolkitAdmitsAutomaticAndRefusesNodeErrorsBoundary` | Transient read-only tool failure retried once (`2` calls); permanent failure under `on_error: continue` + `always_output_data: true` produced neutral `""` without emitting root `ExecutionFailed`; sensitive reject returned `graph.parallel.branch_blocked` with `0` tool calls. |
| **Security** | Contract & compiler admission guard `node.selection().kind() == DirectToolNodeKind::Toolkit` (`parallel_compiler.rs:404`, `1062`), keeping `mcp` Parallel branches and `toolkit`/`mcp` Map workers refused (`FanoutChildRefusal::Kind`); save-time & start-time checks in Go Main (`limits.go:198`, `limits.go:247`, `node_settings.go:348`) and Web (`graphExtensions.types.ts:18`, `graphParallelAdmission.helpers.ts:20-35`, `nodeSettings.helpers.ts:260`) match Rust parity; C4 `node_errors` boundary check blocks `input_mapping` key/variable references at compile/save time (`node_settings_definition.rs:237-240`, `node_settings.go:348`, `nodeSettings.helpers.ts:260`) and strips `node_errors` from `parent_view` at runtime (`parallel_compiler.rs:2129-2142`); start-time attachment check refuses unattached Parallel `toolkit` nodes (`PIPELINE_TOOLKIT_NOT_ATTACHED`); missing journal fails closed with `EFFECT_WRITER_UNAVAILABLE_CODE` (`parallel_toolkit_tests.rs`). | `fanout_families_parity_tests::{the_compiler_admits_exactly_the_contract_fanout_families, parallel_mcp_and_map_toolkit_stay_refused_with_kind}`, `pipelinelimits/start_test.go::TestCheckStartRefusesUnattachedParallelToolkitAndAdmitsWhenAttached`, `pipelinelimits/fanout_families_test.go`, `nodeSettings.helpers.test.ts`, `parallel_toolkit_tests::read_only_toolkit_branch_settings_and_c4_node_errors_isolation` | `mcp` Parallel and `toolkit` Map worker refused across Go/Rust/Web; unattached Parallel `toolkit` refused with `PIPELINE_TOOLKIT_NOT_ATTACHED`; `node_errors` mapping refused at save/compile and isolated at runtime; unjournaled effectful branch executes `0` calls. |

## Recovery guarantees (§2)

| Component × Phase | Class | Enforcing code (`path:line`) | Proving evidence |
| --- | --- | --- | --- |
| **Worker — Parallel `toolkit` branch execution (effectful, committed journal)** | **R** | `parallel_compiler.rs:1906-1908` (binds `execution.node_recovery()`), `parallel_compiler.rs:2636-2652` (`toolkit_child_visit`) | `parallel_toolkit_tests::effectful_toolkit_branch_recovery_replay_may_have_started_and_writer_unavailable` (cleared checkpoints, `0` repeats on replay) |
| **Worker — Parallel `toolkit` branch execution (effectful, uncommitted `Started` / mid-write lease loss)** | **C / F** | `direct_tool.rs:1205-1232`, `parallel.rs:2695-2697` (`CALL_MAY_HAVE_STARTED_CODE` -> `BRANCH_MAY_HAVE_STARTED_CODE`) | `parallel_toolkit_tests::effectful_toolkit_branch_recovery_replay_may_have_started_and_writer_unavailable` (`0` repeats, fails closed with `graph.fanout.may_have_started`) |
| **Worker — Parallel `toolkit` branch execution (effectful, no journal bound)** | **F** | `direct_tool.rs:576-581`, `parallel.rs:2701-2703` | `parallel_toolkit_tests::effectful_toolkit_branch_recovery_replay_may_have_started_and_writer_unavailable` (`0` tool calls, `EFFECT_WRITER_UNAVAILABLE_CODE` / `graph.fanout.child_tool_unavailable`) |
| **Worker — Parallel `toolkit` branch execution (read-only with `settings:`)** | **I** | `parallel_compiler.rs:1909-1911`, `direct_tool.rs:818-948` | `parallel_toolkit_tests::read_only_toolkit_branch_settings_and_c4_node_errors_isolation` (transient failure retried once; permanent failure settled under `on_error: continue`) |
| **Worker — Parallel `toolkit` sensitive-tool HITL pause & decision** | **R** | `parallel_compiler.rs:1929-1930`, `parallel_compiler.rs:2360-2365`, `parallel_compiler.rs:2412-2428` | `parallel_toolkit_tests::sensitive_toolkit_branch_pause_approve_and_reject_blocking` (pauses with `0` calls; approve -> `1` call; reject -> `graph.parallel.branch_blocked` with `0` calls) |
| **Main — Save & Start admission** | **F** | `limits.go:198`, `limits.go:247`, `node_settings.go:348` | `pipelinelimits` tests (`fanout_families_test.go`, `node_types_test.go`, `node_settings_test.go`, `start_test.go`) |

## Security self-audit (`rules/security.md`)

| Category | Status / Check |
| --- | --- |
| 1. Trust boundaries & identity | Checked: no identity headers or auth parsing modified; start-time toolkit attachment check still enforced for Parallel-owned `toolkit` nodes (`start_test.go`). |
| 2. Authorization (object level) | Checked: unattached toolkit refused with `PIPELINE_TOOLKIT_NOT_ATTACHED` (`start_test.go`); runtime resolver/tool scopes unchanged and enforced by `DirectToolNode`. |
| 3. Input, parsing & amplification | Checked: no new YAML fields or unbounded buffers; `DirectToolNodeDefinition` and `bounded_yaml` caps remain enforced. |
| 4. Injection & construction | Checked: no SQL, shell, or template evaluation changes; `render_fstring` and `fstring_keys` only inspect `[A-Za-z0-9_]` keys passing `valid_output_key`. |
| 5. Egress & SSRF | N/A — no outbound HTTP client or URL construction touched. |
| 6. Secrets | Checked: secret/path grep scan over `git diff` + untracked files returned 0 matches. |
| 7. Supply chain & deployment | Checked: zero dependency changes; `govulncheck ./...` (0 affected vulns), `cargo deny --offline --all-features check advisories` (`advisories ok`), `npm audit --omit=dev` (0 vulnerabilities). |
| 8. Cross-layer differentials & version skew | Checked: `pipeline-fanout-child-families-v1.json`, refusal text (`..., a DB node or a Toolkit node.`), and C4 `node_errors` `input_mapping` checks verified in Go, Rust, and Web parity tests. |
| 9. Agentic delegation & untrusted content | Checked: `mcp` remains refused in `Parallel` and `Map`; `toolkit` remains refused in `Map`; `node_errors` cannot cross into/out of owned `toolkit` branches; `DirectToolNode` runs with `.with_events(None)`. |
| 10. TOCTOU, concurrency & effect replay | Checked: visit-scoped journal (`toolkit_child_visit`), Class R replay (0 repeats), mid-write lease loss (`BRANCH_MAY_HAVE_STARTED_CODE`, 0 repeats), and missing journal fail-closed (`EFFECT_WRITER_UNAVAILABLE_CODE`). |
| 11. Sandbox escape & resource isolation | N/A — no sandbox container/filesystem paths modified. |
| 12. AuthN, OAuth, PAT & crypto hygiene | Checked: domain-separated SHA-256 hashes (`b"elitea.graph.fanout.owned-toolkit.v1\0"`, `b"elitea.graph.fanout.toolkit-child-visit.v1\0"`). |
| 13. RCE & infrastructure privilege escalation | Checked: no eval/command execution or runtime privilege changes. |

## Verification commands & results

- **Go Main (`services/elitea-main`)**:
  - `go test -v -count=1 ./internal/domain/pipelinelimits/...` — PASS (`0.516s`, includes `TestFanoutChildFamiliesMatchTheSharedContract`, `TestCheckAdmitsToolkitParallelBranchAndRefusesMcpAndToolkitMapWorker`, `TestTheBranchRefusalSentenceNamesCodeAsTheWebEditorDoes`, `TestCheckRefusesAParallelBranchThatIsNotAnAgentOrLLMNode`, `TestCheckAdmitsAgentAndLLMBranchesAndLeavesMalformedBranchesToTheCompiler`, `TestNodeSettingsParallelToolkitAdmitsAutomaticAndRefusesNodeErrorsBoundary`, `TestCheckStartRefusesUnattachedParallelToolkitAndAdmitsWhenAttached`).
  - `go vet ./...` — PASS.
  - `govulncheck ./...` — `0` affected vulnerabilities (`Your code is affected by 0 vulnerabilities`).
- **Rust Worker (`services/elitea-worker-rust`)**:
  - `cargo fmt --all -- --check` — PASS.
  - `cargo test --offline --locked --lib -- agents::graph::fanout_families_parity_tests agents::graph::parallel_toolkit_tests agents::graph::parallel_compiler agents::graph::direct_tool agents::graph::node_settings` — `91 passed; 0 failed; 0 ignored; 0 measured; 3317 filtered out`.
  - `cargo clippy --offline --locked --all-targets -- -D warnings` — PASS (`0` errors, `0` warnings in `elitea-worker-rust`).
  - `cargo deny --offline --all-features check advisories` — `advisories ok`.
- **Web (`apps/elitea-web`, Node `v24.19.0` / npm `11.17.0`)**:
  - `npx vitest run --config vitest.config.ts --project node src/features/pipelines/lib/graphExtensions.families.test.ts src/features/pipelines/lib/graphParallelAdmission.helpers.test.ts src/features/pipelines/lib/graphMapAdmission.helpers.test.ts src/features/pipelines/lib/nodeSettings.helpers.test.ts src/features/pipelines/ui/settings/parallel/ParallelSettings.test.tsx` — `5` test files passed, `133` passed (`133/133`).
  - `npm run typecheck` — PASS.
  - `npx oxlint -c .oxlintrc.json --deny-warnings ...` (8 touched files) — `Found 0 warnings and 0 errors`.
  - `node scripts/check-budgets.mjs` — `OK — 7830 files`.
  - `node scripts/i18n-backfill.mjs --check` — `OK`.
  - `npm audit --omit=dev` — `found 0 vulnerabilities`.

## Fixture creation & real-browser evidence

- **Fixtures**: All unit/component test fixtures are inline YAML/TypeScript/Go test definitions in the repository tests, plus direct parsing of the repository fixture `scripts/acceptance/etl/pipelines/etl_job.yaml` (`publish`, `write_report`, `send_webhook`). On the live disposable rehearsal stack `p5etl` (`http://p5etl.localhost:18600`), the 7-pipeline `etl_job` hierarchy (`app 8, ver 8`, attached tools `ETL artifacts`, `bronze_ingest`, `silver_clean`, `gold_build`) was saved via the Web Flow Editor.
- **Real-browser evidence (`p5etl`, production-profile `:etl-fix2` combined PR 2 + PR 3 rehearsal)**:
  - Stack & image digests (`#1160` binary checks verified):
    - `ghcr.io/elitea-ng/elitea-main:etl-fix2` (`sha256:f54baad82fa249287caef9a893e2dcc5bb769295167c207361cd65a356700ecf`, `"a DB node or a Toolkit node"` count=1)
    - `ghcr.io/elitea-ng/elitea-web:etl-fix2` (`sha256:cb2c2ada8fe2a22f180453d2afae15a3a2d4ca17841f53d5dea0c5817aadee56`, `"a DB node or a Toolkit node"` count=1)
    - `ghcr.io/elitea-ng/elitea-worker-rust:etl-fix2` (`sha256:c74daf9e3d1966613dc4d13612cd5a42aa62152d914050ae55baa46604947fb4`, `"Scoped Code runtime authority is unavailable"` count=1, `"elitea.graph.fanout.owned-toolkit.v1"` count=1)
  - Flow Editor (`etl_job`, `app 8, ver 8`): rendered `publish` Parallel Toolkit branch summary (`Toolkit node write_report runs ETL artifacts.create_file...`) and saved cleanly (`PUT` `201`, `0` `/toolkit_available_tools` 400s, `0` console errors).
  - Live chat run `orders-1k full-2` (`/app/chat/17`, `execution_id = de1226a43380ad053a546d69d8c6bd9c`, `run_id = full-2-0e914db580d015e2`): completed `SUCCEEDED` (`Thought for 3 min and 6 sec`) with `publish` running `write_report` (`Parallel branch "report" (1/2) — end`, creating `/etl/reports/report-full-2-0e914db580d015e2.json`) and `send_webhook` (`Parallel branch "notify" (2/2) — end`, `POST /hooks/v1/etl-complete` `201`), verified across `page.reload()`, with warehouse oracle parity across PG and MySQL (`988` rows, `qty = 5451`, `net_amount_usd = 1253957.30`, `order_ids_sha256 = b1042e3dcac4b734524371b47833cb37d2004334e9685a489cf167cea280ca7b`).

## Follow-ups

- None for PR 3 admission/runtime; remaining ETL acceptance suites (`orders-gate`, `orders` 24k, crash recovery) run after PR 2/3 CI completion.
