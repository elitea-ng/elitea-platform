# Narrative Action Logs, Cross-Service Observability, and Static-Resume Polish (2026-12-02)

Implements Track A (`W1b`) across Go Main, Go LLM Gateway, `libs/go/observability`, Rust Worker (`elitea-worker-rust` and `elitea-sandbox-supervisor`), `libs/rust/model-rpc`, `libs/rust/model-client`, standalone Compose / native stack parity wiring, and Web `FailureReference`.

---

## 1. Business Behaviour Reference & Scope Boundaries

### Carried forward from the current platform

- **Operator action narrative alongside structured correlation fields**:
  - Go Main API handlers, Go Main execution lifecycle services, Rust Worker node/model/assembly dispatchers, Sandbox Supervisor RPC/container runners, and Go LLM Gateway inference handlers emit human-readable `msg` sentences describing the exact operation in progress (`Admitting application agent execution turn`, `Dispatching pipeline LLM node execution`, `Forwarding chat model completion request to gateway`, `Forwarding Anthropic messages completion request to gateway`, `Forwarding chat model completion request to provider`, `Dispatching isolated sandbox execution container`, etc.) with safe identifiers (`project_id`, `conversation_uuid`, `execution_id`, `support_ref`, `command_id`, `node`, `provider`, `model`, `stream`, `turn`).
- **End-to-end distributed trace and support-reference correlation**:
  - HTTP `OtelMiddleware` mints a fresh root span (`trace.WithNewRoot()`) on public HTTP ingress so external callers cannot dictate `trace_id`, sampling flags, or `tracestate`, while `WithTrustedTraceContext` preserves incoming W3C `traceparent`/`tracestate` on authenticated internal mTLS hops (`modelgrpc` -> `llmproxy` -> Gateway) (`SEC-W1B-02`).
  - Go Main normalizes and bounds `traceparent` (`<= 128` B) and `tracestate` (`<= 256` B, header-safe ASCII) in `outboxTraceContext` (`SEC-W1B-01`), persists them on `command_outbox` rows inside the admission transaction, aligns dispatch/Rust limits (`MaxTraceStateBytes = 256`), and injects fallback trace headers into NATS/JetStream command messages.
  - Worker `agent_delivery_processor` extracts `traceparent` so `trace_context_present: true` flows through Worker spans, and `openai_compatible_facade` / `anthropic_facade` + `elitea-model-rpc` + `elitea-model-client` propagate validated `x-elitea-support-ref` (`[A-Za-z0-9_.:-]`, `<= 128` B) and active span `traceparent`/`tracestate` into `ModelService`.
  - `llmproxy` binds the verified `execution_id` as `support_ref` on the request context so Gateway narrative logs correlate directly with Worker logs and browser `FailureReference`.
- **Clean OTLP defaults**:
  - Standalone full Compose and `deploy/native/standalone-full.mjs` wire `OTEL_EXPORTER_OTLP_ENDPOINT: "http://otel-collector:4318"` for `elitea-llm-gateway`, `elitea-deepwiki`, and `elitea-inventory`.
  - When `OTEL_EXPORTER_OTLP_ENDPOINT` and `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` are empty or unset, `libs/go/observability` installs no-op trace and metric providers cleanly instead of opening `[::1]:4318` connections.
- **Static-resume capability parity and readable capability diagnostics**:
  - `assembly.rs` admits `pipeline_static_resume_v1` under `CommonProfileMode::Continuation` when `PipelineTextContinuation::from_payload(payload)` parses cleanly.
  - All `unsupported_profile()` capability rejections attach explicit `.with_cause("native_agent.unsupported_profile", Some(...))` explanations.
- **UI error support details**:
  - `FailureReference.tsx` shows `Execution ID` alongside `Error code`, `Support ref`, and `Message ID` when matching safe identifier bounds (`[A-Za-z0-9_.:-]`, `<= 128` chars) and includes them in the copied diagnostics block.

### Deliberately not ported / excluded

- **No secrets, raw prompts, tokens, SQL, or PII in logs or UI**: Narrative logs emit only bounded identifiers and enum/boolean phase fields. Gateway nil-channel error logs wrap `provider` and `model` with `refusalToken(...)`. Main rejection fault logs use `"Rejected ..."` `operation` labels and exclude unvalidated request body identifiers.
- **No forged client trace or `support_ref` overrides**: Public HTTP ingress always starts a fresh root trace via `OtelMiddleware` (`SEC-W1B-02`); `llmproxy` binds `support_ref` only from verified `ExecutionVerifier` `ExecutionID`.
- **Scope isolation**: Static/printer interrupt cards (`StaticPauseCard.tsx`), `chat-box/*`, `composition.*`, and `skills/*` remain untouched.

---

## 2. Changed Paths

### Go Observability, Compose & Native Parity
- `deploy/docker-compose.standalone-full.yml` — add `OTEL_EXPORTER_OTLP_ENDPOINT: "http://otel-collector:4318"` to `elitea-llm-gateway`, `elitea-deepwiki`, and `elitea-inventory`
- `deploy/native/standalone-full.mjs` — mirror `OTEL_EXPORTER_OTLP_ENDPOINT` for `elitea-llm-gateway` and `subappHost` (`elitea-deepwiki`, `elitea-inventory`)
- `libs/go/observability/observability.go` — install default W3C propagator when unset; install no-op trace/metric providers when OTLP endpoints are empty/unset
- `libs/go/observability/observability_test.go` — `TestUnsetOTLPEndpointUsesNoOpExportersWithoutDialingLocalhost`

### Go Main (`services/elitea-main`)
- `services/elitea-main/internal/api/middleware/{otel.go,otel_test.go}` — add `WithTrustedTraceContext` and `OtelMiddlewareWithTrust` (`OtelMiddleware` defaults to fresh root spans on public HTTP ingress); prove authenticated context preservation and public header isolation (`SEC-W1B-02`)
- `services/elitea-main/internal/api/router.go` — mount `apimw.OtelMiddleware` on the public HTTP ingress router (`SEC-W1B-02`)
- `services/elitea-main/internal/api/v2/agentexecution/{route.go,cancel.go}` — narrative `InfoContext` logs on accepted start/regenerate/continue/cancel requests, accurate `"Rejected ..."` error-path `operation` labels, and omit unvalidated `body.ConversationUUID` from fault logs
- `services/elitea-main/internal/api/v2/agentexecution/fault_http_test.go` — `TestStartRoute_LogsNarrativeActionContextWithoutLeakingPrompt`, `TestStartRoute_UntrustedTraceparentDoesNotParentOutboxTrace`
- `services/elitea-main/internal/application/agentexecution/{fault_logging.go,start.go,adhoc.go,continue.go,regenerate.go,cancel.go}` — `logExecutionAction` narrative `InfoContext` logs and `operation` attrs on fault logs
- `services/elitea-main/internal/application/agentexecution/dispatch.go` & `services/elitea-main/internal/domain/execution/model.go` — align `MaxTraceparentBytes = 128` and `MaxTraceStateBytes = 256` (`SEC-W1B-01`)
- `services/elitea-main/internal/application/agentexecution/fault_logging_test.go` — `TestExecutionLifecycleNarrativeActionLogsAndNoSecretLeakage`
- `services/elitea-main/internal/infra/db/repos/{command_outbox.go,agent_execution_jobs.go}` — normalize/bound `outboxTraceContext` (`<= 128`/`<= 256`, printable ASCII) and `persistOutboxTraceContext` inside admission tx
- `services/elitea-main/internal/infra/db/repos/command_outbox_trace_test.go` — `TestOutboxTraceContextExtractsW3CTraceparent` (including `256`, `257`, and `1024` B `tracestate` bounds) and `TestValidOutboxHeaderValueRejectsControlsAndOversize`
- `services/elitea-main/internal/transport/commandbus/{producer.go,jetstream.go}` — inject bounded W3C `traceparent`/`tracestate` from context onto `WorkerCommand` and NATS `msg.Header`
- `services/elitea-main/internal/transport/commandbus/agent_test.go` — `TestAgentProducerInjectsTraceparentFromContextWhenUnset`
- `services/elitea-main/internal/transport/modelgrpc/{server.go,server_test.go}` — forward bounded `HeaderSafe` `traceparent`/`tracestate` from authenticated gRPC metadata onto HTTP request (`TestModelServicePropagatesTraceparentFromIncomingMetadata`)
- `services/elitea-main/internal/llmproxy/{proxy.go,fault_tracing_test.go}` — bind verified `req.Identity.ExecutionID` as `support_ref` (`TestProxy_BindsVerifiedExecutionIDAsSupportRef`)

### Go LLM Gateway (`services/elitea-llm-gateway`)
- `services/elitea-llm-gateway/internal/grpcapi/observability.go` — clarify gRPC failure log message (`"Gateway gRPC call failed while serving model request"`)
- `services/elitea-llm-gateway/internal/llmproxy/handler.go` — `logModelDispatch` narrative `InfoContext` logs across chat, completion, embeddings, responses, image, and Anthropic routes; `refusalToken` and accurate stream names on nil-channel errors
- `services/elitea-llm-gateway/internal/llmproxy/narrative_logging_test.go` — `TestGatewayHandler_LogsNarrativeDispatchWithSupportRefAndNoSecrets`

### Rust Model RPC, Model Client, Worker & Sandbox Supervisor
- `libs/rust/model-rpc/src/{lib.rs,testing.rs}` and `libs/rust/model-rpc/tests/round_trip.rs` — add `is_valid_support_ref` (`[A-Za-z0-9_.:-]`, `1..=128` B), forward validated `x-elitea-support-ref`, `traceparent`, and `tracestate` (`support_ref_and_trace_headers_propagate_to_grpc_metadata`, `support_ref_and_trace_headers_propagate_over_http2_rpc`)
- `libs/rust/model-client/src/transport.rs` — populate validated `support_ref` from `execution_id`
- `services/elitea-worker-rust/src/protocol/command.rs` — align `MAX_TRACE_PARENT_BYTES = 128` and `MAX_TRACE_STATE_BYTES = 256` (`MAX_SAFE_STRING_BYTES`) (`SEC-W1B-01`)
- `services/elitea-worker-rust/src/diagnostics.rs` — add `inject_current_trace_headers` and `trace_parent_attaches_and_injects_w3c_headers_with_narrative_logs`
- `services/elitea-worker-rust/src/execution/agent_delivery_processor.rs` — narrative `agent_delivery_started` message
- `services/elitea-worker-rust/src/transport/{openai_compatible_facade.rs,anthropic_facade.rs}` — inject W3C trace headers on `GrpcModelGatewayTransport::post` and emit `log_model_request_started` / `log_anthropic_request_started` narrative fields
- `services/elitea-worker-rust/src/agents/{ordinary.rs,pipeline.rs}` and `services/elitea-worker-rust/src/agents/graph/{llm.rs,direct_tool.rs,application.rs,decision.rs,code_runtime.rs,node_recovery_runtime.rs}` — narrative `tracing::info!` dispatch/assembly events (`agent_assembly_started` vs `agent_runner_redeem_started` in `ordinary.rs`)
- `services/elitea-worker-rust/src/{sandbox_main.rs,sandbox/{docker_preparation.rs,docker_supervisor.rs,service.rs}}` — narrative sandbox preparation, dispatch, and RPC logs
- `services/elitea-worker-rust/src/agents/graph/static_pause.rs`, `services/elitea-worker-rust/src/agents/{assembly.rs,assembly_tests.rs}` — admit `PIPELINE_STATIC_RESUME_META_KEY` (`pipeline_static_resume_v1`) under `CommonProfileMode::Continuation` and attach explicit `.with_cause("native_agent.unsupported_profile", Some(...))` across rejections (`pipeline_static_resume_v1_is_admitted_under_continuation_and_rejections_carry_causes`)
- `services/elitea-worker-rust/src/agents/graph/{code_slots_tests.rs,node_recovery_code_wiring_tests.rs}` — guard `operator_lines()` fault-code filters with `.get("code").and_then(serde_json::Value::as_str)` so narrative `INFO` lines without a `"code"` key never trigger a map-index panic under `log_layer(Some("debug"), ...)`

### Web (`apps/elitea-web`)
- `apps/elitea-web/src/features/chat-messages/ui/error-trace/FailureReference.tsx` — display and copy bounded safe-charset `executionId` alongside `code`, `supportRef`, and `messageId`, using `theme.vars.palette.role.textMuted` (ADR-0062)
- `apps/elitea-web/src/features/chat-messages/ui/error-trace/ErrorTrace.test.tsx` — `displays and copies executionId alongside supportRef, code, and messageId in FailureReference` and `filters malformed, multi-line, or oversized identifiers from FailureReference`

### Documentation
- `services/elitea-worker-rust/docs/source-mapping/w1b-narrative-logs-observability-20261202.md` — this source mapping
- `services/elitea-worker-rust/docs/source-mapping/README.md` — index entry

---

## 3. Verification, Test Counts, Skips & Advisories

| Suite / Gate | Command | Passed | Skipped / Ignored | Failed | Notes |
|---|---|---:|---:|---:|---|
| Go Main + Observability `-race` | `go test -v -race -count=1 ./libs/go/observability/... ./services/elitea-main/internal/api/middleware/... ./services/elitea-main/internal/api/v2/agentexecution/... ./services/elitea-main/internal/application/agentexecution/... ./services/elitea-main/internal/domain/execution/... ./services/elitea-main/internal/infra/db/repos/... ./services/elitea-main/internal/llmproxy/... ./services/elitea-main/internal/transport/commandbus/... ./services/elitea-main/internal/transport/modelgrpc/...` + `./services/elitea-main/internal/api ./services/elitea-main/cmd/elitea-main/...` | 1546 + 842 | 1216 + 83 | 0 | Skipped tests require live PostgreSQL (`ELITEA_TEST_DATABASE_URL` unset in workspace unit pass) |
| Go LLM Gateway `-race` | `GOWORK=off go test -v -race -count=1 ./internal/llmproxy/... ./internal/grpcapi/...` (`services/elitea-llm-gateway`) | 713 | 0 | 0 | Both packages green |
| Go `vet` | `go vet` on touched Main/Observability packages + `GOWORK=off go vet` on touched Gateway packages | clean | — | 0 | Exited 0 |
| Rust `libs/rust` (`model-rpc`, `model-client`) | `cargo test --offline --locked -p elitea-model-rpc --all-targets && cargo test --offline --locked -p elitea-model-client` | 86 | 0 | 0 | `elitea-model-rpc` (5 lib + 6 `round_trip`), `elitea-model-client` (47 lib + 3 `caller_contract` + 25 `llm_client`) |
| Rust `elitea-worker-rust` (`--lib`) | `cargo test --offline --locked --lib -- protocol::command assembly_tests static_pause_tests diagnostics openai_compatible_facade anthropic_facade sandbox` + `cargo test --offline --locked --lib -- agents::graph::code_remote::slots_tests` | 284 + 14 | 2 + 0 | 0 | `3147` / `3419` filtered out respectively; `2` ignored tests require disposable PostgreSQL |
| Rust `elitea-sandbox-supervisor` | `cargo test --offline --locked --bin elitea-sandbox-supervisor --features sandbox-supervisor` | 2 | 0 | 0 | Both supervisor profile tests passed |
| Rust `clippy` & `rustfmt` | `cargo clippy --offline --locked --lib --tests -- -D warnings` + `cargo fmt --all -- --check` | clean | — | 0 | Zero warnings or errors across all touched crates and test targets |
| Native stack parity CI test | `node --test scripts/ci/check-native-stack-parity.test.mjs` (resolving `yaml` from `apps/elitea-web/node_modules`) | 16 | 0 | 0 | `standalone-full.mjs` matches `docker-compose.standalone-full.yml` (`34` services) |
| Web ADR-0062 & Vitest | `theme-gate --base`, `typecheck`, `lint --deny-warnings`, `check-testid-namespace`, `i18n-backfill --check`, `check-stale-disclosure`, `ErrorTrace.test.tsx` | 5 + 8 | 0 | 0 | `legacy-palette` ratchet decreased `1787 -> 1785`; `oxlint` 0 warnings/0 errors across 7028 files; `brandPack` 5/5 + `ErrorTrace` 8/8 passed |
| Dependency scans | `~/go/bin/govulncheck` (`libs/go/observability`, `services/elitea-main` touched pkgs, `services/elitea-llm-gateway -mode=binary`); `cargo deny --offline --all-features check advisories`; `npm audit --omit=dev` | — | — | — | `observability`: 0 vulns; `elitea-main`: 0 called vulns (1 uncalled module advisory); `elitea-llm-gateway`: 0 new vulns + 2 pre-existing (`GO-2026-6911`, `GO-2026-6859`); `cargo deny`: `advisories ok`; `npm audit`: 3 pre-existing `ws`/`socket.io-client` findings |

---

## 4. Replatform Delivery Gate Evidence (`Performance` / `Durability` / `Resilience` / `Security`)

| Property | Mechanism (`path:line`) | Proving Test | Measured Result |
|---|---|---|---|
| **Performance** | `libs/go/observability/observability.go:144-152` returns no-op providers immediately without creating HTTP exporters or background batchers when OTLP endpoints are unset. `command_outbox.go:147-170` issues the extra `UPDATE` only when trace context is non-empty. `openai_compatible_facade.rs:684,772-780`, `anthropic_facade.rs:341,427`, and `gateway/handler.go:1140` log fixed-size identifiers without buffering or encoding request/response bodies. | `TestUnsetOTLPEndpointUsesNoOpExportersWithoutDialingLocalhost`; `TestOutboxTraceContextExtractsW3CTraceparent`; Go `-race` suites (`2259` total passed checks, `0` failed) | Zero localhost dialing attempts when OTLP endpoint is unset; zero extra DB writes on untraced tests. |
| **Durability** | `agent_execution_jobs.go:906-908` persists bounded `traceparent` (`<= 128` B) and `tracestate` (`<= 256` B) on `command_outbox` inside the admission transaction; `outboxTraceContext` (`command_outbox.go:116-144`) drops invalid/oversized `tracestate` cleanly instead of blocking post-commit dispatch (`SEC-W1B-01`). `command/command.rs:99-100,1037-1046` and `dispatch.go:70-75` match `256` B `tracestate`. `assembly.rs:1957` admits `pipeline_static_resume_v1` only with valid `PipelineTextContinuation::from_payload(payload)`. | `TestOutboxTraceContextExtractsW3CTraceparent` (`256`, `257`, `1024` B); `TestValidOutboxHeaderValueRejectsControlsAndOversize`; `TestAgentProducerInjectsTraceparentFromContextWhenUnset`; `pipeline_static_resume_v1_is_admitted_under_continuation_and_rejections_carry_causes` | Oversized (`257`/`1024` B) `tracestate` dropped while valid `traceparent` survives; valid static-resume payloads pass admission while malformed/non-continuation payloads fail closed. |
| **Resilience** | `assembly.rs:1887-1998` attaches `.with_cause("native_agent.unsupported_profile", Some(...))` at all capability rejection sites so operators receive exact causes instead of bare `UNSUPPORTED_CAPABILITY`. `libs/go/observability/observability.go:130-152` degrades cleanly to no-op exporters when OTLP is unset. | `pipeline_static_resume_v1_is_admitted_under_continuation_and_rejections_carry_causes`; `TestUnsetOTLPEndpointUsesNoOpExportersWithoutDialingLocalhost`; `FailureReference` tests (`ErrorTrace.test.tsx:85-130`) | Verified exact `.cause().detail()` strings on rejected static/vision profiles; verified UI displays and copies bounded `Execution ID`, `Support ref`, `Error code`, and `Message ID`. |
| **Security** | `OtelMiddleware` (`otel.go:114-160`, `router.go:1922`) mints fresh root spans (`trace.WithNewRoot()`) for public HTTP ingress while `modelgrpc/server.go:325` attaches unforgeable `apimw.WithTrustedTraceContext` after mTLS verification so Worker `traceparent`/`tracestate` survive the internal `r -> llmproxy` hop (`SEC-W1B-02`). `llmproxy/proxy.go:101-105` binds `support_ref` exclusively from verified `req.Identity.ExecutionID`. `model-rpc/src/lib.rs:144-154` and `FailureReference.tsx:36-52` validate `[A-Za-z0-9_.:-]` <= 128 chars. Gateway nil-channel errors use `refusalToken` (`handler.go:1230,1345,1463`). | `TestOtelMiddleware_UntrustedCallerCannotDictateTraceParentOrTraceState`; `TestOtelMiddleware_AcceptsTrustedContextMarkerAndRejectsPublicHeaders`; `TestOtelMiddlewareWithTrust_AcceptsTrustedProxyAndRejectsUntrustedPeer`; `TestModelService_PreservesTraceContextThroughOtelMiddlewareWhilePublicIngressStartsNewRoot`; `TestStartRoute_UntrustedTraceparentDoesNotParentOutboxTrace`; `TestProxy_BindsVerifiedExecutionIDAsSupportRef`; `TestModelServicePropagatesTraceparentFromIncomingMetadata`; `TestGatewayHandler_LogsNarrativeDispatchWithSupportRefAndNoSecrets`; `support_ref_and_trace_headers_propagate_over_http2_rpc`; `trace_parent_attaches_and_injects_w3c_headers_with_narrative_logs`; `ErrorTrace.test.tsx:113-129` | Zero secret/bearer/prompt/token leakage across logs and UI; untrusted callers cannot dictate root `TraceID` or `tracestate`; authenticated mTLS `modelgrpc` calls retain Worker `TraceID` across `OtelMiddleware`; malformed `support_ref` / UI IDs rejected fail-closed. |

---

## 5. Recovery Guarantee Matrix (§2)

Only `(component x phase)` slices modified by this change are listed; underlying checkpointing, HITL pause/resume state machines, and billing settlement semantics are unchanged.

| Component | Phase | Class | Behaviour | Enforcing Code (`path:line`) | Proving Test |
|---|---|---|---|---|---|
| **Main / NATS** | Admission & dispatch trace correlation | **I — Idempotent** | Fresh root spans (`OtelMiddleware` `trace.WithNewRoot()`) produce bounded (`<= 128`/`<= 256` B) W3C `traceparent`/`tracestate` persisted on `command_outbox` in the admission tx and re-injected on NATS publish retries without wedging runs or duplicating commands. | `services/elitea-main/internal/api/middleware/otel.go:114-160`, `services/elitea-main/internal/infra/db/repos/command_outbox.go:116-170`, `agent_execution_jobs.go:906-908`, `services/elitea-main/internal/transport/commandbus/{producer.go:297-305,jetstream.go:123-131}` | `TestOtelMiddleware_UntrustedCallerCannotDictateTraceParentOrTraceState`, `TestOutboxTraceContextExtractsW3CTraceparent`, `TestAgentProducerInjectsTraceparentFromContextWhenUnset` |
| **Worker** | Static-resume continuation admission | **R / F — Resume / Typed failure** | Valid `pipeline_static_resume_v1` continuation payloads resume through `CommonProfileMode::Continuation`; malformed payloads or unsupported capabilities fail closed with explicit `native_agent.unsupported_profile` cause detail. | `services/elitea-worker-rust/src/agents/assembly.rs:809-810,1887-1998`, `services/elitea-worker-rust/src/agents/graph/static_pause.rs:27` | `pipeline_static_resume_v1_is_admitted_under_continuation_and_rejections_carry_causes` |
| **Worker / Main / LLM Gateway** | Model request observability correlation | **I — Idempotent** | Active span `traceparent`/`tracestate` and validated `execution_id` (`x-elitea-support-ref`) flow across mTLS `ModelService` (`WithTrustedTraceContext`) -> `OtelMiddleware` -> `llmproxy` -> LLM Gateway narrative dispatch logs without affecting model billing or retries. | `libs/rust/model-rpc/src/lib.rs:144-239`, `libs/rust/model-client/src/transport.rs:649-661`, `services/elitea-worker-rust/src/diagnostics.rs:395-420`, `services/elitea-main/internal/transport/modelgrpc/server.go:313-326`, `services/elitea-main/internal/llmproxy/proxy.go:101-105`, `services/elitea-llm-gateway/internal/llmproxy/handler.go:737-1004,1140` | `support_ref_and_trace_headers_propagate_over_http2_rpc`, `TestModelServicePropagatesTraceparentFromIncomingMetadata`, `TestModelService_PreservesTraceContextThroughOtelMiddlewareWhilePublicIngressStartsNewRoot`, `TestProxy_BindsVerifiedExecutionIDAsSupportRef`, `TestGatewayHandler_LogsNarrativeDispatchWithSupportRefAndNoSecrets`, `trace_parent_attaches_and_injects_w3c_headers_with_narrative_logs` |
| **Go Observability** | Collector unset fallback | **F — Clean no-op** | Unset `OTEL_EXPORTER_OTLP_ENDPOINT` initializes no-op trace/metric providers instead of attempting localhost collector connections. | `libs/go/observability/observability.go:130-152` | `TestUnsetOTLPEndpointUsesNoOpExportersWithoutDialingLocalhost` |
| **Web / browser** | Support diagnostics display | **I — Idempotent** | `FailureReference` filters, renders, and copies safe-charset bounded `Execution ID` alongside `Support ref`, `Error code`, and `Message ID` when present. | `apps/elitea-web/src/features/chat-messages/ui/error-trace/FailureReference.tsx:36-78` | `ErrorTrace.test.tsx:85-130` |

---

## 6. Real-Browser / Deployment & Fixture Honesty

- **Combined Disposable Real-Model Stack Acceptance (`w2rehearse`, torn down immediately after evidence capture):**
  - Stack: `production-profile.pre-defaults-20261019/stack.sh up --name w2rehearse --port-base 18520` (`http://w2rehearse.localhost:18520/app/`, real OIDC login `admin@centry.user`, `verify-profile` `50 passed, 0 failed`, migrations at head `shared=299`, `tenant=256`, `agentstate=17`).
  - Images & `binary-check` (§3b):
    - `ghcr.io/elitea-ng/elitea-main:w2-rehearse` (`id=7252582e1ac43bd1327d4b9ed6bcdb08a46ad204f4cc43903e6bc498f32751b9`, `/elitea-main`, `execution_root_budgets` `count=14` OK)
    - `ghcr.io/elitea-ng/elitea-worker-rust:w2-rehearse` (`id=f9fac9fc398932610b68915908bcecec113031543cdc55ac85cc206c5fee411e`, `/usr/local/bin/elitea-worker-rust`, `elitea_orchestrator` `count=2` OK)
    - `ghcr.io/elitea-ng/elitea-llm-gateway:w2-rehearse` (`id=0ab77bd75f7bd3194e40318728883d4e8b487e1460778fb787c9859fc928bc54`, `/elitea-llm-gateway`, `x-elitea-support-ref` `count=1`, `"Forwarding chat model completion request to provider"` `count=1` OK)
    - `ghcr.io/elitea-ng/elitea-sandbox-supervisor:w2-rehearse` (`id=d51334d157dfac7454728b211a533237d5fd35c319d7a8e9012c26896f0910e0`, `/usr/local/bin/elitea-sandbox-supervisor`, `"Dispatching isolated sandbox execution container"` `count=1` OK)
    - `ghcr.io/elitea-ng/elitea-web:w2-rehearse` (`id=ee2f1860514cf8210be983004bf5d9aa1c07adefd11ce666792c6ae154a2e740`, `/usr/share/nginx/html`, `"Orchestrator mode is active"` `count=2` OK)
  - Live Narrative Log & Correlation Verification (redacted, zero secret/prompt/token leakage):
    - `elitea-main-1`: logged `"Admitting adhoc model execution turn"`, `"Accepted agent execution start request"`, and `"A Worker reported a terminal runtime failure for an execution, and Main recorded it."` with `project_id`, `conversation_uuid`, `execution_id`, `command_id`, and `support_ref`.
    - `elitea-worker-1`: logged `"Claiming and executing verified agent command delivery"` (`trace_context_present:true`, `remote_parent:true`), `"Assembling pipeline execution graph and session"`, `"Dispatching pipeline LLM node execution"`, and `"Forwarding chat model completion request to gateway"` keyed by `support_ref` / `execution_id`.
    - `elitea-llm-gateway-1`: logged `"Forwarding chat model completion request to provider"` (`event:"llm_gateway_dispatch"`, `provider`, `model`, `stream`, `project_id`, `support_ref`) and `"Gateway gRPC call failed while serving model request"` (`duration_ms`, `support_ref`).
    - `elitea-sandbox-1`: logged `"Starting authenticated sandbox listener"` (`event:"sandbox_supervisor_starting"`).
  - Real-model UI runs (`global.openai.gpt-5.6-luna`, conversations `887`, `889`, `890`, `891`) + `page.reload()` persistence confirmed by `browser` subagent (`BROWSER_HOST_FACTS` verified origins `http://w2rehearse.localhost:18520`, `http://oidc.localhost:18528`), then stack immediately torn down (`stack.sh down --name w2rehearse --volumes`, zero remaining containers/volumes/worktree).
- **Unit & In-Process Verification**: Go `-race` unit/in-process integration tests (`ELITEA_TEST_DATABASE_URL` unset in workspace unit pass), Rust unit and real HTTP/2 `ModelService` integration tests, Vitest + `@testing-library/react`, `theme-gate --base`, `oxlint`, `tsc`, and `check-native-stack-parity.test.mjs` also passed on branch. Live OTLP span export to `otel-collector:4318` was not separately exercised because `OTEL_EXPORTER_OTLP_ENDPOINT` was unset (clean no-op path exercised).
- **Fixtures**: Live stack restored `product-real-models-main-ce2756fad.dump` plus live UI chats (`887`, `889`, `890`, `891`); unit tests use hermetic in-process fixtures (`httptest`, `net/http` `OtelMiddleware`, in-memory `logtest` child processes, tonic/axum HTTP/2 test channels, mock `ExecutionVerifier`, and Vitest RTL fixtures).

---

## 7. Follow-Ups

1. Smoke-test a live stack with `OTEL_EXPORTER_OTLP_ENDPOINT` enabled to verify `elitea-llm-gateway`, `elitea-deepwiki`, and `elitea-inventory` spans arrive at `otel-collector:4318` alongside Main -> Worker -> Gateway `traceparent` linkage.
2. Run PostgreSQL-backed Main/Worker test suites (`ELITEA_TEST_DATABASE_URL`) in CI / Linux environment where Postgres 18 is running (`ci-go` / `ci-rust`).
