# Narrative Action Logs, Cross-Service Observability, and Static-Resume Polish (2026-12-02)

Implements Track A (`W1b`) across Go Main, Go LLM Gateway, `libs/go/observability`, Rust Worker (`elitea-worker-rust` and `elitea-sandbox-supervisor`), `libs/rust/model-rpc`, `libs/rust/model-client`, standalone Compose wiring, and Web `FailureReference`.

---

## 1. Business Behaviour Reference & Scope Boundaries

### Carried forward from the current platform

- **Operator action narrative alongside structured correlation fields**:
  - Go Main API handlers, Go Main execution lifecycle services, Rust Worker node/model/assembly dispatchers, Sandbox Supervisor RPC/container runners, and Go LLM Gateway inference handlers emit human-readable `msg` sentences describing the exact operation in progress (`Admitting application agent execution turn`, `Dispatching pipeline LLM node execution`, `Forwarding chat model completion request to gateway`, `Forwarding chat model completion request to provider`, `Dispatching isolated sandbox execution container`, etc.) with safe identifiers (`project_id`, `conversation_uuid`, `execution_id`, `support_ref`, `command_id`, `node`, `provider`, `model`, `stream`, `turn`).
- **End-to-end distributed trace and support-reference correlation**:
  - HTTP `OtelMiddleware` extracts incoming W3C `traceparent`/`tracestate`. Go Main persists W3C trace headers on `command_outbox` rows, injects fallback trace headers into NATS/JetStream command messages, and forwards `traceparent`/`tracestate` across `ModelService` gRPC metadata into `llmproxy` and LLM Gateway.
  - Worker `agent_delivery_processor` extracts `traceparent` so `trace_context_present: true` flows through Worker spans, and `openai_compatible_facade` + `elitea-model-rpc` + `elitea-model-client` propagate `x-elitea-support-ref` and active span `traceparent`/`tracestate` into `ModelService`.
  - `llmproxy` binds the verified `execution_id` as `support_ref` on the request context so Gateway narrative logs correlate directly with Worker logs and browser `FailureReference`.
- **Clean OTLP defaults**:
  - Standalone full Compose wires `OTEL_EXPORTER_OTLP_ENDPOINT: "http://otel-collector:4318"` for `elitea-llm-gateway`, `elitea-deepwiki`, and `elitea-inventory`.
  - When `OTEL_EXPORTER_OTLP_ENDPOINT` and `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` are empty or unset, `libs/go/observability` installs no-op trace and metric providers cleanly instead of opening `[::1]:4318` connections.
- **Static-resume capability parity and readable capability diagnostics**:
  - `assembly.rs` admits `pipeline_static_resume_v1` under `CommonProfileMode::Continuation` when `PipelineTextContinuation::from_payload(payload)` parses cleanly.
  - All `unsupported_profile()` capability rejections attach explicit `.with_cause("native_agent.unsupported_profile", Some(...))` explanations.
- **UI error support details**:
  - `FailureReference.tsx` shows `Execution ID` alongside `Error code`, `Support ref`, and `Message ID` when available and includes it in the copied diagnostics block.

### Deliberately not ported / excluded

- **No secrets, raw prompts, tokens, SQL, or PII in logs or UI**: Narrative logs emit only bounded identifiers and enum/boolean phase fields. Error-path fault logs keep single-line JSON fault formatting (`faults.Log`) and add only `operation` context without dumping provider payloads or credentials.
- **No forged client `support_ref` overrides**: `llmproxy` binds `support_ref` only from the verified `ExecutionVerifier` `ExecutionID` (`safeSupportRefMetadata`), never from raw untrusted HTTP headers.
- **Scope isolation**: Static/printer interrupt cards (`StaticPauseCard.tsx`), `chat-box/*`, `composition.*`, and `skills/*` remain untouched.

---

## 2. Changed Paths

### Go Observability & Compose
- `deploy/docker-compose.standalone-full.yml` — add `OTEL_EXPORTER_OTLP_ENDPOINT: "http://otel-collector:4318"` to `elitea-llm-gateway`, `elitea-deepwiki`, and `elitea-inventory`
- `libs/go/observability/observability.go` — install default W3C propagator when unset; install no-op trace/metric providers when OTLP endpoints are empty/unset
- `libs/go/observability/observability_test.go` — `TestUnsetOTLPEndpointUsesNoOpExportersWithoutDialingLocalhost`

### Go Main (`services/elitea-main`)
- `services/elitea-main/internal/api/middleware/otel.go` — extract incoming W3C `traceparent`/`tracestate` before starting server span
- `services/elitea-main/internal/api/v2/agentexecution/{route.go,cancel.go}` — narrative `InfoContext` logs on accepted start/regenerate/continue/cancel requests and `operation` attrs on faults
- `services/elitea-main/internal/api/v2/agentexecution/fault_http_test.go` — `TestStartRoute_LogsNarrativeActionContextWithoutLeakingPrompt`
- `services/elitea-main/internal/application/agentexecution/{fault_logging.go,start.go,adhoc.go,continue.go,regenerate.go,cancel.go}` — `logExecutionAction` narrative `InfoContext` logs and `operation` attrs on fault logs
- `services/elitea-main/internal/application/agentexecution/fault_logging_test.go` — `TestExecutionLifecycleNarrativeActionLogsAndNoSecretLeakage`
- `services/elitea-main/internal/infra/db/repos/{command_outbox.go,agent_execution_jobs.go}` — `outboxTraceContext` and `persistOutboxTraceContext` so `command_outbox` stores active W3C `traceparent`/`tracestate`
- `services/elitea-main/internal/infra/db/repos/command_outbox_trace_test.go` — `TestOutboxTraceContextExtractsW3CTraceparent`
- `services/elitea-main/internal/transport/commandbus/{producer.go,jetstream.go}` — inject W3C `traceparent`/`tracestate` from context onto `WorkerCommand` and NATS `msg.Header`
- `services/elitea-main/internal/transport/commandbus/agent_test.go` — `TestAgentProducerInjectsTraceparentFromContextWhenUnset`
- `services/elitea-main/internal/transport/modelgrpc/{server.go,server_test.go}` — forward bounded `HeaderSafe` `traceparent`/`tracestate` from gRPC metadata onto HTTP request (`TestModelServicePropagatesTraceparentFromIncomingMetadata`)
- `services/elitea-main/internal/llmproxy/{proxy.go,fault_tracing_test.go}` — bind verified `req.Identity.ExecutionID` as `support_ref` (`TestProxy_BindsVerifiedExecutionIDAsSupportRef`)

### Go LLM Gateway (`services/elitea-llm-gateway`)
- `services/elitea-llm-gateway/internal/grpcapi/observability.go` — clarify gRPC failure log message (`"Gateway gRPC call failed while serving model request"`)
- `services/elitea-llm-gateway/internal/llmproxy/handler.go` — `logModelDispatch` narrative `InfoContext` logs across chat, completion, embeddings, responses, image, and Anthropic routes plus context-aware stream-router errors
- `services/elitea-llm-gateway/internal/llmproxy/narrative_logging_test.go` — `TestGatewayHandler_LogsNarrativeDispatchWithSupportRefAndNoSecrets`

### Rust Model RPC, Model Client, Worker & Sandbox Supervisor
- `libs/rust/model-rpc/src/{lib.rs,testing.rs}` and `libs/rust/model-rpc/tests/round_trip.rs` — add/forward `support_ref`, `traceparent`, and `tracestate` between HTTP headers and gRPC metadata (`support_ref_and_trace_headers_propagate_to_grpc_metadata`, `support_ref_and_trace_headers_propagate_over_http2_rpc`)
- `libs/rust/model-client/src/transport.rs` — populate `support_ref` from `execution_id`
- `services/elitea-worker-rust/src/diagnostics.rs` — add `inject_current_trace_headers` and `trace_parent_attaches_and_injects_w3c_headers_with_narrative_logs`
- `services/elitea-worker-rust/src/execution/agent_delivery_processor.rs` — narrative `agent_delivery_started` message
- `services/elitea-worker-rust/src/transport/openai_compatible_facade.rs` — inject W3C trace headers on `GrpcModelGatewayTransport::post` and emit `log_model_request_started` narrative fields
- `services/elitea-worker-rust/src/agents/{ordinary.rs,pipeline.rs}` and `services/elitea-worker-rust/src/agents/graph/{llm.rs,direct_tool.rs,application.rs,decision.rs,code_runtime.rs,node_recovery_runtime.rs}` — narrative `tracing::info!` dispatch/assembly events
- `services/elitea-worker-rust/src/{sandbox_main.rs,sandbox/{docker_preparation.rs,docker_supervisor.rs,service.rs}}` — narrative sandbox preparation, dispatch, and RPC logs
- `services/elitea-worker-rust/src/agents/graph/static_pause.rs`, `services/elitea-worker-rust/src/agents/{assembly.rs,assembly_tests.rs}` — admit `PIPELINE_STATIC_RESUME_META_KEY` (`pipeline_static_resume_v1`) under `CommonProfileMode::Continuation` and attach explicit `.with_cause("native_agent.unsupported_profile", Some(...))` across rejections (`pipeline_static_resume_v1_is_admitted_under_continuation_and_rejections_carry_causes`)

### Web (`apps/elitea-web`)
- `apps/elitea-web/src/features/chat-messages/ui/error-trace/FailureReference.tsx` — display and copy optional `executionId` alongside `code`, `supportRef`, and `messageId`, using `theme.vars.palette.role.textMuted` (ADR-0062)
- `apps/elitea-web/src/features/chat-messages/ui/error-trace/ErrorTrace.test.tsx` — `displays and copies executionId alongside supportRef, code, and messageId in FailureReference`

### Documentation
- `services/elitea-worker-rust/docs/source-mapping/w1b-narrative-logs-observability-20261202.md` — this source mapping
- `services/elitea-worker-rust/docs/source-mapping/README.md` — index entry

---

## 3. Verification, Test Counts, Skips & Advisories

| Suite / Gate | Command | Passed | Skipped / Ignored | Failed | Notes |
|---|---|---:|---:|---:|---|
| Go Main + Observability `-race` | `go test -v -race -count=1 ./libs/go/observability/... ./services/elitea-main/internal/api/middleware/... ./services/elitea-main/internal/api/v2/agentexecution/... ./services/elitea-main/internal/application/agentexecution/... ./services/elitea-main/internal/infra/db/repos/... ./services/elitea-main/internal/llmproxy/... ./services/elitea-main/internal/transport/commandbus/... ./services/elitea-main/internal/transport/modelgrpc/...` | 1443 | 1214 | 0 | Skipped tests require live PostgreSQL (`ELITEA_TEST_DATABASE_URL` unset in workspace unit pass) |
| Go LLM Gateway `-race` | `GOWORK=off go test -v -race -count=1 ./internal/llmproxy/... ./internal/grpcapi/...` (`services/elitea-llm-gateway`) | 713 | 0 | 0 | Both packages green |
| Go `vet` | `go vet` on all 8 touched Main/Observability packages + `GOWORK=off go vet` on touched Gateway packages | clean | — | 0 | Exited 0 |
| Rust `libs/rust` (`model-rpc`, `model-client`) | `cargo test --offline --locked -p elitea-model-rpc --all-targets && cargo test --offline --locked -p elitea-model-client` | 86 | 0 | 0 | `elitea-model-rpc` (5 lib + 6 `round_trip`), `elitea-model-client` (47 lib + 3 `caller_contract` + 25 `llm_client`) |
| Rust `elitea-worker-rust` (`--lib`) | `cargo test --offline --locked --lib -- assembly_tests static_pause_tests diagnostics openai_compatible_facade sandbox` | 251 | 2 | 0 | `3180` other unit tests filtered out; `2` ignored tests require disposable PostgreSQL |
| Rust `elitea-sandbox-supervisor` | `cargo test --offline --locked --bin elitea-sandbox-supervisor --features sandbox-supervisor` | 2 | 0 | 0 | Both supervisor profile tests passed |
| Rust `clippy` & `rustfmt` | `cargo clippy --offline --locked ... -- -D warnings` (`elitea-model-rpc`, `elitea-model-client`, `elitea-worker-rust --lib --tests`, `elitea-sandbox-supervisor --features sandbox-supervisor --tests`) + `rustfmt --edition 2024 --check` | clean | — | 0 | Zero warnings or errors across all touched crates and test targets |
| Web ADR-0062 & Vitest | `theme-gate --base`, `typecheck`, `lint --deny-warnings`, `check-testid-namespace`, `i18n-backfill --check`, `check-stale-disclosure`, `ErrorTrace.test.tsx` | 5 + 7 | 0 | 0 | `legacy-palette` ratchet decreased `1787 -> 1785`; `oxlint` 0 warnings/0 errors across 7028 files; `brandPack` 5/5 + `ErrorTrace` 7/7 passed |
| Dependency scans | `cargo deny --offline --all-features check advisories` (`services/elitea-worker-rust`); `npm audit --omit=dev` (`apps/elitea-web`); `govulncheck` not installed on machine | clean | — | 0 | `cargo deny` printed `advisories ok`; `npm audit` reports 3 pre-existing high findings via `socket.io-client -> engine.io-client -> ws`; branch made zero dependency edits |

---

## 4. Replatform Delivery Gate Evidence (`Performance` / `Durability` / `Resilience` / `Security`)

| Property | Mechanism (`path:line`) | Proving Test | Measured Result |
|---|---|---|---|
| **Performance** | `libs/go/observability/observability.go:144-152` returns no-op providers immediately without creating HTTP exporters or background batchers when OTLP endpoints are unset. `command_outbox.go:124-151` issues the extra `UPDATE` only when trace context is non-empty. `openai_compatible_facade.rs:684,772-780` and `gateway/handler.go:1140` log fixed-size identifiers without buffering or encoding request/response bodies. | `TestUnsetOTLPEndpointUsesNoOpExportersWithoutDialingLocalhost`; `TestOutboxTraceContextExtractsW3CTraceparent`; Go `-race` suites (`2156` total passed checks, `0` failed) | Zero localhost dialing attempts when OTLP endpoint is unset; zero extra DB writes on untraced tests. |
| **Durability** | `agent_execution_jobs.go:906-908` persists active `traceparent`/`tracestate` on `command_outbox` inside the admission transaction before NATS dispatch. `commandbus/producer.go:297-305` and `jetstream.go:123-131` preserve trace context across outbox-to-NATS retries. `assembly.rs:1953-1958` admits `pipeline_static_resume_v1` only with valid `PipelineTextContinuation::from_payload(payload)`. | `TestOutboxTraceContextExtractsW3CTraceparent`; `TestAgentProducerInjectsTraceparentFromContextWhenUnset`; `pipeline_static_resume_v1_is_admitted_under_continuation_and_rejections_carry_causes` | Outbox trace context survives process boundaries; valid static-resume continuation payloads pass admission while malformed/non-continuation payloads fail closed. |
| **Resilience** | `assembly.rs:1887-1998` attaches `.with_cause("native_agent.unsupported_profile", Some(...))` at all capability rejection sites so operators receive exact causes instead of bare `UNSUPPORTED_CAPABILITY`. `libs/go/observability/observability.go:130-152` degrades cleanly to no-op exporters when OTLP is unset. | `pipeline_static_resume_v1_is_admitted_under_continuation_and_rejections_carry_causes`; `TestUnsetOTLPEndpointUsesNoOpExportersWithoutDialingLocalhost`; `FailureReference` test (`ErrorTrace.test.tsx:85-111`) | Verified exact `.cause().detail()` strings on rejected static/vision profiles; verified UI displays and copies `Execution ID` alongside `Support ref` and `Error code`. |
| **Security** | All narrative logs (`agentexecution/*.go`, `api/v2/agentexecution/*.go`, `llmproxy/handler.go`, `Worker` `src/agents/*`, `src/sandbox/*`) exclude API tokens, prompts, message bodies, SQL, and raw payloads. `llmproxy/proxy.go:101-105` binds `support_ref` exclusively from verified `req.Identity.ExecutionID`. `modelgrpc/server.go:312-317` bounds and validates `HeaderSafe` on `traceparent`/`tracestate`. `FailureReference.tsx:25,61` uses `theme.vars.palette.role.textMuted` and copies only safe public identifiers. | `TestExecutionLifecycleNarrativeActionLogsAndNoSecretLeakage`; `TestStartRoute_LogsNarrativeActionContextWithoutLeakingPrompt`; `TestProxy_BindsVerifiedExecutionIDAsSupportRef`; `TestModelServicePropagatesTraceparentFromIncomingMetadata`; `TestGatewayHandler_LogsNarrativeDispatchWithSupportRefAndNoSecrets`; `support_ref_and_trace_headers_propagate_over_http2_rpc`; `trace_parent_attaches_and_injects_w3c_headers_with_narrative_logs` | Zero secret/bearer/prompt/token leakage across captured JSON and `slog` logs; forged `sr-random-middleware` context cannot override verified `execution_id` `support_ref`. |

---

## 5. Recovery Guarantee Matrix (§2)

Only `(component x phase)` slices modified by this change are listed; underlying checkpointing, HITL pause/resume state machines, and billing settlement semantics are unchanged.

| Component | Phase | Class | Behaviour | Enforcing Code (`path:line`) | Proving Test |
|---|---|---|---|---|---|
| **Main / NATS** | Admission & dispatch trace correlation | **I — Idempotent** | W3C `traceparent`/`tracestate` are persisted on `command_outbox` in the admission tx and re-injected on NATS publish retries without duplicating commands. | `services/elitea-main/internal/infra/db/repos/command_outbox.go:115-162`, `agent_execution_jobs.go:906-908`, `services/elitea-main/internal/transport/commandbus/{producer.go:297-305,jetstream.go:123-131}` | `TestOutboxTraceContextExtractsW3CTraceparent`, `TestAgentProducerInjectsTraceparentFromContextWhenUnset` |
| **Worker** | Static-resume continuation admission | **R / F — Resume / Typed failure** | Valid `pipeline_static_resume_v1` continuation payloads resume through `CommonProfileMode::Continuation`; malformed payloads or unsupported capabilities fail closed with explicit `native_agent.unsupported_profile` cause detail. | `services/elitea-worker-rust/src/agents/assembly.rs:809-810,1887-1998`, `services/elitea-worker-rust/src/agents/graph/static_pause.rs:27` | `pipeline_static_resume_v1_is_admitted_under_continuation_and_rejections_carry_causes` |
| **Worker / Main / LLM Gateway** | Model request observability correlation | **I — Idempotent** | Active span `traceparent`/`tracestate` and verified `execution_id` (`x-elitea-support-ref`) flow across `ModelService` gRPC -> `llmproxy` -> LLM Gateway narrative dispatch logs without affecting model billing or retries. | `libs/rust/model-rpc/src/lib.rs:178-238`, `libs/rust/model-client/src/transport.rs:655`, `services/elitea-worker-rust/src/diagnostics.rs:395-420`, `services/elitea-main/internal/transport/modelgrpc/server.go:312-317`, `services/elitea-main/internal/llmproxy/proxy.go:101-105`, `services/elitea-llm-gateway/internal/llmproxy/handler.go:737-1004,1140` | `support_ref_and_trace_headers_propagate_over_http2_rpc`, `TestModelServicePropagatesTraceparentFromIncomingMetadata`, `TestProxy_BindsVerifiedExecutionIDAsSupportRef`, `TestGatewayHandler_LogsNarrativeDispatchWithSupportRefAndNoSecrets`, `trace_parent_attaches_and_injects_w3c_headers_with_narrative_logs` |
| **Go Observability** | Collector unset fallback | **F — Clean no-op** | Unset `OTEL_EXPORTER_OTLP_ENDPOINT` initializes no-op trace/metric providers instead of attempting localhost collector connections. | `libs/go/observability/observability.go:130-152` | `TestUnsetOTLPEndpointUsesNoOpExportersWithoutDialingLocalhost` |
| **Web / browser** | Support diagnostics display | **I — Idempotent** | `FailureReference` renders and copies `Execution ID` alongside `Support ref`, `Error code`, and `Message ID` when present. | `apps/elitea-web/src/features/chat-messages/ui/error-trace/FailureReference.tsx:34-69` | `ErrorTrace.test.tsx:85-111` |

---

## 6. Real-Browser / Deployment & Fixture Honesty

- **No disposable Compose/Kubernetes stack or real Chromium browser session was run in this deliverable**: Verification used Go `-race` unit/in-process integration tests, Rust unit and real HTTP/2 `ModelService` integration tests, Vitest + `@testing-library/react`, `theme-gate --base`, `oxlint`, and `tsc`. Live container trace emission to `otel-collector:4318` and live Chromium rendering of `FailureReference` on a deployed real-model stack remain follow-up runtime checks.
- **Fixtures**: All tests use hermetic in-process fixtures (`httptest`, `net/http` `OtelMiddleware`, in-memory `logtest` child processes, tonic/axum HTTP/2 test channels, mock `ExecutionVerifier`, and Vitest RTL fixtures). Live PostgreSQL-backed Main and Worker tests (`ELITEA_TEST_DATABASE_URL` unset) skipped cleanly.

---

## 7. Follow-Ups

1. Smoke-test a live disposable `docker-compose.standalone-full.yml` run to verify `elitea-llm-gateway`, `elitea-deepwiki`, and `elitea-inventory` spans arrive at `otel-collector:4318` alongside Main -> Worker -> Gateway `traceparent` linkage and `support_ref` correlation.
2. Run PostgreSQL-backed Main/Worker test suites (`ELITEA_TEST_DATABASE_URL`) and `govulncheck` in CI/Linux environment where `govulncheck` and Postgres 18 are available.
