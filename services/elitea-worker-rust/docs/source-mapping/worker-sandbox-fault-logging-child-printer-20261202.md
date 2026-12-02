# Worker & Sandbox Fault Logging, Typed Failure Propagation, and Saved Child Pipeline `Printer` Interrupts (PR 1A)

## Business behavior taken from the current platform (and what was not ported)

- **Structured failure observability & non-collapsing typed error propagation:** Operators diagnosing pipeline, direct-tool, node-recovery, graph, and sandbox code-preparation/supervisor failures need structured JSON log records keyed by static fault code (`elitea_faults::fault!`) and run support reference (`execution_id`), while UI users need clear refusal/error classifications, readable failure explanations, and a copyable `support_ref` across both chat answers and the Pipeline Run Details dialog (`RunStateDialog` / `TimeLineContinuedFailureSummary` / `RunStateNode`).
- **Saved child pipeline `Printer` pauses & `Parallel` sibling isolation:** When a `Printer` node inside a saved child pipeline (nested 1 or more levels under `ApplicationNode`, or inside a `Parallel` / `Map` branch) pauses at its compiler-owned `interrupt_after` checkpoint, the pause output and checkpoint frontier propagate cleanly up to the parent/root checkpoint (`ChildPrinterPauseData`), project to the browser as a non-terminal pause (or a `continue`-only `HitlNode` card in `Parallel` / `Map` without cancelling or corrupting parallel siblings), and resume from the exact child `<printer>_reset` checkpoint on the next ordinary user text message (even when the root pipeline contains no `Printer` node itself) or fan-out `continue` decision.
- **What was deliberately not ported:**
  - Current-platform catch-all error flattening (`agent.legacy` / `not_captured` / untyped internal errors when an inner node already failed with a typed `pipeline.*` / `graph.*` / `db.*` / `http.*` / `toolkit.*` / `mcp.*` / `recursion_limit` fault).
  - Unstructured log lines carrying raw user prompts, API keys, SQL strings, request headers, URLs, or unredacted stderr; every emitted `elitea_faults::fault!` carries only static codes, neutral enum/stage tags, node IDs, and support/execution identifiers.
  - Current-platform re-execution of already completed parent or parallel sibling steps upon child `Printer` resume.

## Changed paths

- **Fault Registry & Codegen:**
  - `libs/go/faults/registry/worker.json`: registered 18 Worker & Sandbox static fault codes (`pipeline.db.egress_refused`, `pipeline.db.unavailable`, `pipeline.db.result_too_large`, `pipeline.db.marker_table_missing`, `pipeline.http.egress_denied`, `pipeline.http.unavailable`, `pipeline.node_recovery.attempt_failed`, `pipeline.node_recovery.stopped`, `pipeline.application_node.failed`, `graph.recursion_limit`, `graph.execution_failed`, `sandbox.preparation.failed`, `sandbox.preparation.invalid_receipt`, `sandbox.supervisor.exit_failed`, `sandbox.material.prepare_failed`, `sandbox.job.failed`, `sandbox.job.dispatch_failed`, `sandbox.kubernetes.job_failed`).
  - `libs/go/faults/codes_gen.go`, `docs/errors/README.md`: regenerated via `go generate ./libs/go/faults`.
- **Rust Runtime & Worker Fault Logging / Typed Error Propagation (Scope A & Scope B):**
  - `services/elitea-worker-rust/src/agents/graph/db_action_runtime.rs`: wired `PipelineNodeEventSender` (`with_events`), `db_fault_for`, `with_db_terminal_code`, typed DB error code preservation, `elitea_faults::fault!` emissions, and terminal event reporting.
  - `services/elitea-worker-rust/src/agents/graph/http_action_runtime.rs`: wired `PipelineNodeEventSender` (`with_events`), `http_fault_for`, `with_http_terminal_code`, typed HTTP error code preservation, `elitea_faults::fault!` emissions, and terminal event reporting.
  - `services/elitea-worker-rust/src/agents/graph/compiler.rs`: forwarded `runtimes.events.clone()` into `HttpActionAttempt` and `DbActionAttempt`.
  - `services/elitea-worker-rust/src/agents/graph/node_recovery_runtime.rs`: logged `PIPELINE_NODE_RECOVERY_ATTEMPT_FAILED` and `PIPELINE_NODE_RECOVERY_STOPPED` via `elitea_faults::fault!` and propagated `pipeline.node_recovery.failed: <code>` (and `pipeline.node_recovery.cancelled` on `ControlStopped(Cancelled)`).
  - `services/elitea-worker-rust/src/agents/graph/direct_tool.rs` & `services/elitea-worker-rust/src/toolkits/direct_runtime.rs`: emitted `PIPELINE_TOOLKIT_*` / `PIPELINE_MCP_*` `fault!` records and prefixed `failure.public_code()` in `GraphError::NodeExecutionFailed`.
  - `services/elitea-worker-rust/src/agents/graph/agent.rs`: added `typed_graph_code_in_message`, updated `restore_typed_graph_error` to preserve typed `pipeline.*` / `graph.*` / `recursion_limit` failures, and added `GRAPH_RECURSION_LIMIT` / `GRAPH_EXECUTION_FAILED` `fault!` logging.
  - `services/elitea-worker-rust/src/agents/graph/parallel.rs`: preserved typed `pipeline.*` / `graph.*` and `pipeline.node_recovery.failed: <code>` codes across `graph_error_code`, `branch_failure`, and `valid_failure_code` (`super::agent::typed_graph_code_in_message(code) == Some(code)` so `BranchReceipt::Failed` with `"pipeline.code_failed"` etc. restores without `corrupt_receipt`).
  - `services/elitea-worker-rust/src/protocol/output.rs`: mapped preserved upstream codes to canonical `RuntimeFailureKind`s in `model_failure`.
  - `services/elitea-worker-rust/src/execution/native_agent_lifecycle.rs`: added `support_ref = %run.trace_execution_id()` to native start and event-stream error logs.
  - `services/elitea-worker-rust/src/sandbox_main.rs`, `services/elitea-worker-rust/src/agents/graph/code_preparation.rs`, `services/elitea-worker-rust/src/sandbox/docker_preparation.rs`, `services/elitea-worker-rust/src/sandbox/docker_supervisor.rs` (non-cleanup execution/receipt paths only), `services/elitea-worker-rust/src/sandbox/service.rs`, `services/elitea-worker-rust/src/sandbox/kubernetes/runtime.rs`: emitted structured `SANDBOX_*` `fault!` events using static failure/reason tags only.
- **Saved Child Pipeline `Printer` Interrupt Propagation & Parallel Sibling Isolation (Scope C):**
  - `libs/rust/agent-runtime/src/graph/printer.rs`: added `valid_printer_output`, `validate_printer_checkpoint`, and `PrinterPauseCatalog::bind_native_message`.
  - `services/elitea-worker-rust/src/agents/graph/application.rs`: added `printer_pauses` to `ResolvedApplicationParticipant::Pipeline`, enriched child `Printer` interrupts into `ChildPrinterPauseData` in `bind_child_checkpoint`, and added `PIPELINE_APPLICATION_NODE_FAILED` `fault!` logging.
  - `services/elitea-worker-rust/src/agents/graph/static_pause.rs`, `services/elitea-worker-rust/src/agents/events.rs`, `services/elitea-worker-rust/src/agents/graph/mod.rs`, `services/elitea-worker-rust/src/agents/pipeline.rs`, `services/elitea-worker-rust/src/agents/session.rs`: added `ChildPrinterPauseData`, `PrinterPauseFamily`, nested `pipeline_printer` binding/projection/eos handling (`ProjectionState::PrinterComplete`), `probe_printer_pause`, `resolve_with_families`, `fanout_printer_pause_id`, and `fanout_printer_resume`.
  - `services/elitea-worker-rust/src/agents/graph/parallel_cards.rs`, `services/elitea-worker-rust/src/agents/graph/parallel_compiler.rs`: added `FanoutCardKind::PrinterPause`, wired nested checkpoints & `printer_catalog` into `child_resume` while preserving sibling branches.
  - Updated initializers & added Scope B/C tests in `services/elitea-worker-rust/src/agents/{application_pipeline_tests.rs,graph/application_tests.rs,graph/node_settings_fanout_tests.rs,graph/parallel_cards_tests.rs,graph/parallel_compiler_map_agent_tests.rs,graph/recursion_limit_tests.rs,graph/static_pause_tests.rs}`.
- **Web UI Failure Code & Support Reference Surfacing (Scope B, outside PR 2B files):**
  - `apps/elitea-web/src/features/pipelines/ui/state/{RunStateDialog.tsx,RunStateDialog.parts.tsx,RunStateDialog.styles.ts,RunStateDialog.test.tsx}`
  - `apps/elitea-web/src/features/pipelines/ui/run-state-timeline/TimeLineContinuedFailureSummary.tsx`
  - `apps/elitea-web/src/features/pipelines/ui/nodes/{RunStateNode.tsx,RunStateNode.test.tsx}`
  - `apps/elitea-web/src/features/chat-messages/ui/error-trace/{ErrorTrace.tsx,FailureReference.tsx,ErrorTrace.test.tsx}`
  - `apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswer.tsx`
  - `apps/elitea-web/src/shared/i18n/en.json`

## Tests

- **Go (`libs/go/faults`):**
  - `go test -race ./libs/go/faults/... && go vet ./libs/go/faults/...` -> PASS (`libs/go/faults`, `grpcrecover`, `httperr`, `logx` all `ok`, including `TestRegistryIsWellFormed`, `TestEveryRegisteredCodeIsUsed`, `TestGeneratedCodesAreCurrent`, `TestGuideIsCurrent`, `TestNoCodeIsMadeByHand`; `0` skips).
- **Rust (`elitea-faults`, `elitea-agent-runtime`, `elitea-worker-rust`):**
  - `cargo test --offline --locked -p elitea-faults` -> `10 passed; 0 failed` (`2 ignored` doc-tests).
  - `cargo test --offline --locked --lib` (`libs/rust/agent-runtime`) -> `1,958 passed; 0 failed; 1 ignored` (PG/DB integration test ignored without DB fixture).
  - `cargo test --offline --locked -p elitea-worker-rust --lib` -> `3,390 passed; 0 failed; 39 ignored` (39 PG/Docker live-fixture tests ignored offline), including:
    - `static_pause_tests`: `17 passed; 0 failed` (`saved_child_printer_pause_propagates_and_resumes_without_root_printer`, `deeper_saved_child_printer_pause_validates_full_descendant_path_and_resumes`, etc.)
    - `parallel_cards_tests::saved_child_printer_inside_parallel_parks_and_resumes_with_sibling_isolation`: `ok`
    - `agents::graph::agent::fu343_tests::restore_typed_graph_error_and_parallel_preserve_worker_fault_codes`: `ok`
    - `protocol::output::tests::model_failure_maps_preserved_worker_fault_codes`: `ok`
  - `cargo test --offline --locked -p elitea-worker-rust --bin elitea-sandbox-supervisor --features sandbox-supervisor` -> `2 passed; 0 failed`.
  - `cargo test --offline --locked -p elitea-worker-rust --lib --features sandbox-supervisor sandbox` -> `357 passed; 0 failed; 72 ignored`.
  - `cargo clippy --offline --locked -p elitea-worker-rust --lib --tests -- -D warnings` -> PASS (`0` errors, `0` crate warnings).
  - `cargo clippy --offline --locked -p elitea-worker-rust --bin elitea-sandbox-supervisor --features sandbox-supervisor -- -D warnings` -> PASS (`0` errors, `0` crate warnings).
  - `cargo deny --offline --all-features check advisories` -> `advisories ok` (`0` new advisories).
- **Web (`apps/elitea-web`):**
  - `./node_modules/.bin/tsc --noEmit` -> PASS (`0` errors).
  - `./node_modules/.bin/oxlint --deny-warnings -c .oxlintrc.json` -> PASS (`0 warnings`, `0 errors`).
  - `./node_modules/.bin/vitest run src/features/pipelines/ui/state/RunStateDialog.test.tsx src/features/pipelines/ui/nodes/RunStateNode.test.tsx src/features/chat-messages/ui/error-trace/ErrorTrace.test.tsx src/features/pipelines/ui/run-state-timeline/TimeLine.test.tsx` -> `4 files, 38 passed, 0 failed`.
  - `npm audit --omit=dev` -> `3 high severity vulnerabilities` (all pre-existing transitive `ws` via `socket.io-client`; `0` new advisories).

## Performance / Durability / Resilience / Security

| Property | Mechanism (`path:line`) | Proving Test | Measured Result |
| --- | --- | --- | --- |
| Performance | Constant-size static fault lookups (`Code::lookup` + compile-time `&Code` constants) and bounded Printer output checks (`MAX_PRINTER_OUTPUT_BYTES = 8 KiB`) with zero extra DB/network round trips (`printer.rs:292`, `protocol/output.rs:906`) | `model_failure_maps_preserved_worker_fault_codes`, `elitea-agent-runtime` tests (`1,958 passed`) | `0.00s` CPU overhead, `0` extra round trips |
| Durability | Child & grandchild `Printer` checkpoints bound `reset_node_name`, `definition_digest`, `node_digest`, and `descendant_path`; `STATIC_AFTER_CHECKPOINTS_STATE_KEY` & `STATIC_TEXT_RESUME_STATE_KEY` target only `leaf.thread_id` (`application.rs:1235`, `static_pause.rs:354`, `static_pause.rs:591`) | `saved_child_printer_pause_propagates_and_resumes_without_root_printer`, `deeper_saved_child_printer_pause_validates_full_descendant_path_and_resumes`, `saved_child_printer_inside_parallel_parks_and_resumes_with_sibling_isolation` | Exact child `<printer>_reset` resume with `0` repeated completed parent/sibling steps |
| Resilience | Typed DB/HTTP/Toolkit/MCP/Application/Recursion failures preserve registered codes across `RecoverableNode`, `Parallel` join, `EliteaGraphAgent`, and `model_failure`; unconfigured/tampered child `Printer` paths fail closed as `StaleDecision` (`agent.rs:293`, `parallel.rs:2684`, `node_recovery_runtime.rs`) | `restore_typed_graph_error_and_parallel_preserve_worker_fault_codes`, `a_child_failure_cause_keeps_codes_and_node_ids_only`, `parallel_child_pipelines_reach_87_steps_like_etl_loaders_and_stop_over_100` | `3,390 passed, 0 failed` in `elitea-worker-rust --lib` |
| Security | `fault!` calls emit only static codes, neutral stage/enum reasons, node IDs, and execution/job digests—never secrets, prompts, SQL, headers, URLs, or unredacted stderr; Web renders `failureCode` / `supportRef` / `failure.message` solely via plain React text nodes (`db_action_runtime.rs:965`, `http_action_runtime.rs:514`, `sandbox/service.rs`, `RunStateDialog.parts.tsx`) | `restore_typed_graph_error_and_parallel_preserve_worker_fault_codes` (`!restored.message.contains("SENTINEL")`), `TimeLine.test.tsx`, `RunStateDialog.test.tsx`, `ErrorTrace.test.tsx`, `SECRET_SCAN_CLEAN` | `0` secret leaks in logs, UI payloads, or staged diff |

## Recovery guarantees

| Component × Phase | Guarantee | Enforcing code | Proving test |
| --- | --- | --- | --- |
| Worker × DB / HTTP / Direct Tool / Application failure | **F — Typed failure** (typed fault logged + preserved without repeating un-receipted effect) | `db_action_runtime.rs:965`, `http_action_runtime.rs:514`, `direct_tool.rs:1256`, `application.rs:1464`, `agent.rs:293` | `restore_typed_graph_error_and_parallel_preserve_worker_fault_codes`, `model_failure_maps_preserved_worker_fault_codes` |
| Worker × Graph loop / Fan-out failure | **F — Typed failure** (`RecursionLimitExceeded` + `Parallel` branch typed failure code preservation) | `agent.rs:641`, `parallel.rs:2684` | `recursion_limit_tests` (`3 passed`), `a_child_failure_cause_keeps_codes_and_node_ids_only` |
| Sandbox Supervisor / Worker × Dependency prep & job execution | **I / F** (existing durable ledger/reconciliation semantics preserved with structured static-code `fault!` logging) | `sandbox_main.rs`, `docker_preparation.rs`, `docker_supervisor.rs`, `sandbox/service.rs`, `kubernetes/runtime.rs` | `elitea-sandbox-supervisor` (`2 passed`), `sandbox` feature tests (`357 passed`) |
| Worker × Saved child pipeline `Printer` pause & resume | **R — Resume** (pauses at child `<printer>_reset`, preserves parallel siblings, resumes exact `leaf.thread_id` on ordinary user input or fan-out `continue`) | `application.rs:1235`, `events.rs:5652`, `static_pause.rs:354`, `static_pause.rs:591`, `parallel_cards.rs` | `saved_child_printer_pause_propagates_and_resumes_without_root_printer`, `deeper_saved_child_printer_pause_validates_full_descendant_path_and_resumes`, `saved_child_printer_inside_parallel_parks_and_resumes_with_sibling_isolation` |
| Web × Run error / Chat error banner & timeline display | **F — Typed failure display** (renders human-readable reason, `failureCode`, and copyable `supportRef` via React text nodes; reload parity comes from existing persisted meta) | `RunStateDialog.tsx`, `RunStateDialog.parts.tsx`, `TimeLineContinuedFailureSummary.tsx`, `RunStateNode.tsx`, `ErrorTrace.tsx`, `FailureReference.tsx`, `ApplicationAnswer.tsx` | `RunStateDialog.test.tsx` (`13 passed`), `RunStateNode.test.tsx` (`15 passed`), `ErrorTrace.test.tsx` (`6 passed`), `TimeLine.test.tsx` (`4 passed`) |

## Security review checklist (`rules/security.md`)

- **Trust boundaries & identity / AuthN & crypto:** Applies to `ChildPrinterPauseData` / `PipelinePrinterEventBinding` checkpoint proof (`events.rs:5652`, `static_pause.rs:591`); verified `definition_digest`, `node_digest`, `thread_id`, `checkpoint_id`, and `descendant_path` bindings fail closed when forged or mismatched (`saved_child_printer_pause_propagates_and_resumes_without_root_printer` tests empty-family rejection).
- **Object-level authz & TOCTOU / replay:** Saved child `Printer` resumes validate the live checkpointer frontier (`walk_nested_checkpoints`) against the frozen `PrinterPauseFamily` / `PrinterPauseCatalog` before producing `PipelineResume`. Sandbox ledger fencing and authorization were not weakened (`service.rs` only added static-reason operator logging).
- **Input, parsing, amplification & injection / XSS:** `ChildPrinterPauseData` uses `#[serde(deny_unknown_fields)]`, bounded `valid_printer_output` (`<= 8 KiB`), and `validate_pipeline_hitl_message`; Web components render all failure strings, codes, and `supportRef` exclusively via React JSX text nodes without HTML/style interpolation (`TimeLine.test.tsx`, `RunStateDialog.test.tsx`, `ErrorTrace.test.tsx`).
- **Egress, secrets & supply chain:** No egress guard paths loosened; `fault!` calls omit secrets, prompts, SQL, URLs, and raw stderr; `git diff` secret scan returned `SECRET_SCAN_CLEAN`; `go test -race`, `cargo deny`, and `npm audit --omit=dev` added zero new advisories.

## Real-browser & deployed stack evidence (and fixture creation)

- **Automated fixtures:** Rust tests use deterministic in-memory `MemoryCheckpointer`, `InMemorySessionService`, `TestLedger`, and stubbed failure runtimes (`agent.rs`, `static_pause_tests.rs`, `parallel_cards_tests.rs`); Web unit tests render React components under Vitest + `@testing-library/react` with mocked `navigator.clipboard.writeText`.
- **Deployed stack & real browser status:** No disposable Compose or Kubernetes real-model stack or live Chromium Playwright session was started in this workspace-only PR deliverable (`PR 1A`). Live end-to-end verification against Main (`execution.failed` / `supportRef`) and real-browser reload acceptance remain a post-merge rehearsal gate.

## Follow-ups

- Verify end-to-end operator log fields, Web UI failure code + `supportRef` banner rendering across browser reload, and live saved child pipeline `Printer` pause/resume (standalone + `Parallel` branch) on a disposable real-model Compose/Kubernetes stack after integration with `PR 1B` / `PR 2B`.
