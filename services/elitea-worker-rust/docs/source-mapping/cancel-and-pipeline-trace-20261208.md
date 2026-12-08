# Wave 5B: Immediate Suspended-Run Cancellation & Bounded Code/Pipeline Node Trace Contracts (2026-12-08)

## Summary

Wave 5B closes two operational and trace-fidelity gaps on `elitea-ng/elitea-platform` (`feat/w5b-cancel-and-pipeline-trace`, branched from `origin/main` `027bc175b`):

1. **Immediate `CANCELLED` settlement on `node_recovery_suspended` (`Part 1`):**
   - When an agent/pipeline run pauses at a recoverable node (`NativeStreamOutcome::NodeRecoverySuspended`), the Rust Worker now stops only local lease renewal via `close_node_recovery_suspended()` (without releasing the active claim) and returns `AgentAuthorizedLifecycleDisposition::NodeRecoverySuspended` holding the un-retired `CommandDelivery` and `VerifiedAgentCommand` in-process.
   - `AgentDeliveryProcessor::finish_invocation` immediately invokes `process_node_recovery_verified(delivery, verified)` in-process when `node_recovery` is enabled, hitting Go Main's same-session reclaim (`claims.go:229-237`): if `desired_state == CANCELLED` already raced ahead, Main immediately returns `ClaimRecoverRunningNoACK` and `process_output_recovery` settles `CANCELLED` immediately with zero 60 s JetStream NAK delay; if `SUSPENDED`, Main atomically transitions to `NODE_RECOVERY` with 0 s wait.
   - Inside `NodeRecoveryServices::run`, `NodeRecoveryJournalLease::renew` explicitly distinguishes `DesiredExecutionState::Cancelled` / `ControlSemanticError::Cancelled` / `RuntimeControlRejectionKind::Cancelled` via typed `NodeRecoveryLeaseError::Cancelled` (never generic `AuthorizationFailed`), `RecoveryLeaseGuard` polls on a `500 ms` 3-state watch (`Active | Cancelled | Lost`) returning `Some(handle)` on `Cancelled`, and `settle_cancelled` enforces `BoundSandboxStop` (retaining `sandbox.stop_delivery_pending` when pending, preserving `durable_stop_retains_delivery_when_sandbox_stop_is_pending`), starts `ClaimLeaseMonitor::start_output_recovery`, mints `Cancelled`-only `into_cancelled_authorities`, and settles `RuntimeFailureKind::Cancelled`.

2. **Bounded, reload-durable Code and pipeline node trace contracts (`Part 2`):**
   - **`code_result_v1` sibling `tool_call` rows:** Emitted via `code_result_trace.rs` + `events_code_result.rs` after phase boundaries settle in `code_runtime.rs`, capturing monotonic phase timings (`preparation`, `hydration`, `execution`) in `code_trace.rs`, deterministic `run_id` (`code-result-<sha256>`), metadata `<= 2048 B` (`deny_unknown_fields`), static catalog-only `phase_error`, and redacted JSON user outputs (`<= 20 KiB` in `tool_output`, stripping `__elitea_*`, `messages`, `chat_history`, and reserved state keys). Existing `code_lifecycle_v1` rows and `agent_code_trace.go` are untouched.
   - **`pipeline_node_v1`, `pipeline_state_v1`, and `node_type: "llm"`:** Emitted via `pipeline_node_trace.rs` + `events_pipeline_trace.rs` + `state_modifier_trace.rs` + `compiler.rs` for `router`, `decision`, `state_modifier` (including when `transition` is `None`), `split_out`, `aggregate`, and `printer`, plus terminal `pipeline_state_v1` (`<= 64 KiB` redacted user state in `tool_output`, keeping `content` from `pipeline_result.rs` 100% backwards-compatible), and `"node_type": "llm"` on thinking steps (`events.rs`).
   - **`fanout_v1` extension + `fanout_summary_v1`:** Extended `FanoutMemberV1` with optional `join`, `destination`, `max_concurrency` (`fanout_frames.rs`), added `FanoutSummaryTracker` (`parallel_frames.rs`, `parallel.rs`, `parallel_compiler.rs`) seeded from durable branch replay state, and projected parent container `tool_call` rows (`fanout-<kind>-<activation>`) via `partial_message` so Map counters and Reduce metadata survive reload.
   - **Go Main validators & pipeline marker (`services/elitea-main/internal/infra/db/repos/`):** Added `agent_code_result.go` (`DisallowUnknownFields()`, signed `(execution_id, generation)` binding, `<= 2048 B` metadata, `<= 20 KiB` output, depth/node amplification and secret-pattern guards), updated `agent_trace.go` (allowlisted contracts + `node_type: "llm"` thinking step preservation + `normalizeCurrentAgentFanoutV1`), and updated `agent_execution_results.go` (`markPipelineMessage` setting `chat_message_group.meta.is_pipeline = true` with zero SQL/sqlcgen changes).

## Business Behaviour Alignment & Deliberate Exclusions

- **From current platform:** Immediate UI stop responsiveness while a pipeline node is paused/recovering; visibility into node inputs/outputs, router/decision target selection, Map progress/Reduce summary, and final pipeline state across reloads.
- **Deliberately NOT ported:** Unbounded state dumps, raw stderr/traceback/secret echoes in Code error traces, mutating already-written `code_lifecycle_v1` phase rows, or holding un-acked JetStream deliveries across 60 s NAK timers when an execution is cancelled in-flight.

## Changed Paths

- Rust Worker (`services/elitea-worker-rust`):
  - `src/protocol/sandbox_authority.rs`, `src/protocol/control.rs`, `src/protocol/node_recovery_inspection.rs`
  - `src/agents/node_recovery_checkpoint.rs`
  - `src/execution/agent_invocation.rs`, `src/execution/agent_preparation.rs`, `src/execution/native_agent_lifecycle.rs`, `src/execution/agent_coordinator.rs`, `src/execution/agent_delivery_processor.rs`, `src/execution/node_recovery.rs`, `src/execution/output_delivery_tests.rs`
  - `src/agents/events.rs`, `src/agents/events_code_result.rs` (new), `src/agents/events_pipeline_trace.rs` (new), `src/agents/events_tests.rs`, `src/agents/pipeline_tests.rs`
  - `src/agents/graph/mod.rs`, `src/agents/graph/code_trace.rs`, `src/agents/graph/code_result_trace.rs` (new), `src/agents/graph/code_runtime.rs`, `src/agents/graph/code_trace_tests.rs`, `src/agents/graph/code_debug_tests.rs`
  - `src/agents/graph/state_modifier_trace.rs`, `src/agents/graph/pipeline_node_trace.rs` (new), `src/agents/graph/compiler.rs`
  - `src/agents/graph/fanout_frames.rs`, `src/agents/graph/fanout_frames_tests.rs`, `src/agents/graph/parallel_cards_tests.rs`, `src/agents/graph/parallel_frames.rs`, `src/agents/graph/fanout_source.rs`, `src/agents/graph/parallel.rs`, `src/agents/graph/parallel_compiler.rs`
  - `docs/source-mapping/cancel-and-pipeline-trace-20261208.md` (new), `docs/source-mapping/README.md`
- Go Main (`services/elitea-main/internal/infra/db/repos`):
  - `agent_code_result.go` (new), `agent_code_result_test.go` (new)
  - `agent_trace.go`, `agent_trace_test.go`
  - `agent_execution_results.go`, `agent_execution_results_test.go`

## Verification Summary (Post-Final-Edit)

- `services/elitea-worker-rust`:
  - `cargo fmt --all -- --check`: passed (`0` diffs).
  - `cargo clippy --offline --locked --all-targets -- -D warnings`: passed (`0` errors, `0` crate warnings).
  - `cargo clippy --offline --locked --all-targets --features sandbox-supervisor -- -D warnings`: passed (`0` errors, `0` crate warnings).
  - `RUSTDOCFLAGS="-D warnings" cargo doc --offline --locked --no-deps`: passed.
  - `cargo deny --offline --locked --all-features check advisories`: `advisories ok`.
  - `cargo test --offline --locked --lib protocol::control::node_recovery_inspection`: `4` passed, `0` failed.
  - `cargo test --offline --locked --lib execution::node_recovery`: `2` passed, `0` failed.
  - `cargo test --offline --locked --lib execution::output_delivery_tests`: `117` passed, `0` failed (`0` ignored).
  - `cargo test --offline --locked --lib agents::events_tests`: `64` passed, `0` failed (`0` ignored).
  - `cargo test --offline --locked --lib agents::graph`: `877` passed, `0` failed (`3` pre-existing ignored).
  - `cargo test --offline --locked --lib agents::pipeline_tests`: `290` passed, `0` failed (`4` pre-existing ignored).
- `services/elitea-main`:
  - `go test -race ./internal/infra/db/repos/...`: passed (`ok`).
  - `govulncheck ./...`: `No vulnerabilities found. Your code is affected by 0 vulnerabilities.`

## §1 Delivery Gate Matrix

| Property | Mechanism (`path:line`) | Proving Test | Result |
| --- | --- | --- | --- |
| **Performance** | `node_recovery.rs` `500 ms` `RECOVERY_LEASE_POLL_INTERVAL` + immediate in-process `agent_delivery_processor.rs:712`; bounded metadata `<= 2048 B`, `code_result_v1`/`pipeline_node_v1` `tool_output <= 20 KiB`, `pipeline_state_v1 <= 64 KiB`, `output_keys/changed_keys <= 64`, `state keys <= 256` (`code_result_trace.rs`, `pipeline_node_trace.rs`, `agent_code_result.go`, `agent_trace.go:1408-1573`) | `node_recovery_suspended_settles_cancelled_in_process_without_nak`, `parked_node_recovery_settles_cancelled_at_500ms_poll_without_nak`, `TestValidateCurrentAgentCodeResultDelta`, `TestValidateCurrentAgentPipelineTraceDelta` | Verified in unit tests (`0 s` NAK wait; `500 ms` parked poll; bounds enforced) |
| **Durability** | Un-retired claim handoff (`agent_preparation.rs:1501`), `BoundSandboxStop` fencing before terminal (`node_recovery.rs:349-410`), deterministic `run_id` hashes (`code_result_trace.rs:61`, `pipeline_node_trace.rs:79,394`), `partial_message` -> `chat_message_trace_step` upsert (`events_code_result.rs`, `events_pipeline_trace.rs`, `agent_trace.go:180-190`), `chat_message_group.meta.is_pipeline` (`agent_execution_results.go:953`), `FanoutSummaryTracker` initialized from `PreparedParallelBranch.replay` (`parallel.rs`) | `parked_node_recovery_retains_when_sandbox_stop_is_pending`, `durable_stop_retains_delivery_when_sandbox_stop_is_pending`, `fanout_summary_tracker_counts_transitions_and_preserves_total`, `projects_fanout_summary_into_parent_tool_call_container_updates` | Verified in unit/lifecycle tests |
| **Resilience** | `NodeRecoveryLeaseError::Cancelled` separated from `Lost` (`node_recovery_inspection.rs:515-618`), 3-state `RecoveryLeaseHealth` watch (`node_recovery.rs:411-525`), shrink-to-fit key trimming + `_truncated: true` fallback (`code_result_trace.rs`, `pipeline_node_trace.rs`), JSON depth (`<= 32`) & node (`<= 2048`) amplification guards (`agent_code_result.go`), `#[serde(deny_unknown_fields)]` & `DisallowUnknownFields()` | `renew_distinguishes_cancelled_from_lease_loss_and_mints_cancelled_only_authorities`, `code_result_redacts_secrets_strips_internal_keys_and_bounds_output`, `TestValidateCurrentAgentCodeResultDelta` (oversized, deep JSON, unknown fields) | Verified in unit tests |
| **Security** | `Cancelled`-only `into_cancelled_authorities` verified against `VerifiedAgentCommand` + `lease.is_cancelled()` (`node_recovery_inspection.rs:270-310`); Go signed `(execution_id, generation)` frame binding (`agent_code_result.go:179`); static catalog-only `safe_code_phase_error` (`code_result_trace.rs:152`); deep secret redaction & `__elitea_*`/`messages`/`chat_history` omission (`state_modifier_trace.rs`, `code_result_trace.rs`, `pipeline_node_trace.rs`, `agent_code_result.go`, `agent_trace.go`) | `renew_distinguishes_cancelled_from_lease_loss_and_mints_cancelled_only_authorities`, `emit_code_result_produces_deterministic_run_id_and_safe_catalog_error`, `pipeline_state_event_omits_internal_keys_from_output_and_redacts_secrets`, `TestValidateCurrentAgentCodeResultDelta` (forged generation/execution, secret leakage, internal keys) | Verified in positive + negative tests |

## §2 Recovery Guarantees

| Component × Phase | Guarantee | Enforcing Code (`path:line`) | Proving Test / Evidence |
| --- | --- | --- | --- |
| Worker × HITL / Node recovery pause (`node_recovery_suspended`) | **R** (when `SUSPENDED`) / **I** (immediate `CANCELLED` if already cancelled) | `native_agent_lifecycle.rs:650`, `agent_preparation.rs:1501`, `agent_delivery_processor.rs:712` | `node_recovery_suspended_settles_cancelled_in_process_without_nak` |
| Worker × Node recovery parked loop | **I** (`500 ms` poll -> `BoundSandboxStop` -> `CANCELLED` terminal) | `node_recovery_inspection.rs:270,515`, `node_recovery.rs:82,349,411` | `parked_node_recovery_settles_cancelled_at_500ms_poll_without_nak`, `parked_node_recovery_retains_when_sandbox_stop_is_pending`, `durable_stop_retains_delivery_when_sandbox_stop_is_pending` |
| Worker × Code execution (`code_result_v1`) | **I** (deterministic `code-result-<sha256>` upsert; emitted only after phase boundaries bind) | `code_trace.rs:177`, `code_result_trace.rs:61,210`, `code_runtime.rs:410`, `events_code_result.rs:15` | `actual_code_node_emits_distinct_phase_boundaries_without_payloads`, `emit_code_result_produces_deterministic_run_id_and_safe_catalog_error` |
| Worker × Pipeline node & terminal state (`pipeline_node_v1`, `pipeline_state_v1`) | **I** (deterministic `run_id` keyed on thread/step or thread/pipeline; `partial_message` persisted to `chat_message_trace_step`) | `pipeline_node_trace.rs:79,209,394`, `state_modifier_trace.rs:159`, `compiler.rs:2437,2857`, `events_pipeline_trace.rs:15` | `pipeline_node_trace_emits_bounded_decision_and_split_out_events`, `state_modifier_result_survives_common_runner_projection_and_eos_completion` |
| Worker × Fan-out container (`fanout_summary_v1`) | **R** (counters seeded from `PreparedParallelBranch.replay`; parent `tool_call` upserted by `fanout-<kind>-<activation>`) | `fanout_frames.rs:107`, `parallel_frames.rs:89`, `parallel.rs:2226`, `events_pipeline_trace.rs:125` | `fanout_summary_tracker_counts_transitions_and_preserves_total`, `projects_fanout_summary_into_parent_tool_call_container_updates` |
| Go Main × Trace persistence & `is_pipeline` flag | **I** (strict schema + size/amplification/redaction checks + idempotent upsert) | `agent_code_result.go:179`, `agent_trace.go:180,1605`, `agent_execution_results.go:775,953` | `TestValidateCurrentAgentCodeResultDelta`, `TestValidateCurrentAgentPipelineTraceDelta`, `TestFinalizeCurrentAgentFullMessageMarksPipelineMeta` |

## Real-Browser Evidence & Fixtures

- **Real-browser stack run:** Deferred to Wave 5 integration (Web `apps/elitea-web` trace-rendering consumers land on sibling Wave 5C branch). All Worker + Main contracts were proved via Rust unit/lifecycle tests using signed fixture vectors (`agent_control_vectors.txt`, `agent_application_input.hex`, `node_recovery_required_v1.fixture.json`) and Go unit tests (`go test -race`).
- **Follow-ups:** Wave 5C consumes `code_result_v1`, `pipeline_node_v1`, `fanout_summary_v1`, `pipeline_state_v1`, `node_type: "llm"`, and `chat_message_group.meta.is_pipeline`; end-to-end Compose browser rehearsal across 5A + 5B + 5C should verify live pause/cancel latency and post-reload trace rendering.
