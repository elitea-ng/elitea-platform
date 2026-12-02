# LLM Gateway `FU-303` & Go Sidecars Fault / OpenTelemetry Observability Wiring (2026-12-02)

Related follow-up: `FU-303` from [readable-errors-core-20261110.md](readable-errors-core-20261110.md) (`elitea-llm-gateway` follow-up to `FU-299`), paired with OpenTelemetry startup/shutdown wiring for Go sidecars `elitea-subapp-host` and `elitea-egress-proxy`.

---

## 1. Business Behaviour Reference & Scope Boundaries

### Carried forward from the current platform

- **End-to-end request correlation and caller-visible error envelopes**:
  - `elitea-llm-gateway` preserves OpenAI-shaped HTTP error bodies (`{"error":{"message","type","code"}}`) across its HTTP-over-gRPC `GatewayService` bridge (`elitea-main/internal/llmproxy/gateway_client.go` expects product HTTP refusals 400/401/402/403/429/501/503 to return `*gatewayv1.HttpResponse` with gRPC status `OK`).
  - `elitea-subapp-host` and `elitea-egress-proxy` share the platform's JSON structured logging (`logx.Wrap`) and OpenTelemetry OTLP trace configuration (`OTEL_EXPORTER_OTLP_*`, `OTEL_SDK_DISABLED`), matching `elitea-main` and `elitea-scheduler`.
- **Caller-propagated correlation**:
  - Incoming `x-elitea-support-ref` (or fallback `x-elitea-execution-id`) and W3C `traceparent` / `tracestate` / `baggage` gRPC metadata are propagated into gateway spans, structured `slog` records (`support_ref` via `faults.WithSupportRef` + `logx.Wrap`), gRPC `ErrorInfo` details, and gRPC trailing metadata.

### Deliberately not ported / excluded

- **No silent error swallowing or blank refusal telemetry**: in the current platform or pre-change gateway, credential egress rejections wrapped by `bifrost/core@v1.14.1` arrived as `500 api_error` with blank `error.code` and empty `provider`/`reason` on refusal logs; `check_connection`, `hopguard`, `policy_gate`, and `guardrail_gate` also emitted log lines missing `provider`, `reason`, or `error_code`. PR 1C enforces non-blank `provider`, `reason`, and `error_code` across all gateway policy, guardrail, egress, credential, and gRPC boundary refusals.
- **No raw panic strings, DB DSNs, prompts, or secrets in errors/logs**: `bridge.go:serveHTTP` previously formatted `fmt.Errorf("handler panic: %v", p)` into `codes.Internal`; it now emits `faults.Panic` + `grpcrecover.Status(...)` with an operator `support_ref` and never puts panic values, connection strings, prompts, API keys, or upstream URLs into gRPC errors or logs.
- **No edits to `libs/go/faults/registry/*.json`**: Per PR 1C concurrency isolation with PR 1A/1B, typed gateway refusal codes live in `services/elitea-llm-gateway/internal/gatewaycodes` rather than mutating the shared fault JSON registry.

---

## 2. Changed Paths

### `services/elitea-llm-gateway`
- `services/elitea-llm-gateway/go.mod` — require/replace `libs/go/faults` and `libs/go/observability`
- `services/elitea-llm-gateway/go.sum` — synced dependencies (`GOWORK=off go mod tidy`)
- `services/elitea-llm-gateway/Containerfile` — `COPY libs/go/faults` and `COPY libs/go/observability` into standalone root Docker build context
- `services/elitea-llm-gateway/cmd/elitea-llm-gateway/fault_logging.go` — `describeForLog` (`pgconn` SQLSTATE/connect sanitizer) and `shutdownObservability`
- `services/elitea-llm-gateway/cmd/elitea-llm-gateway/main.go` — `logx.Wrap`, `otel.SetTextMapPropagator`, `observability.New`, and shutdown flush
- `services/elitea-llm-gateway/cmd/elitea-llm-gateway/main_test.go` — `TestMainWiring` assertions for `observability.New(`, `logx.Wrap(`, `otel.SetTextMapPropagator(`
- `services/elitea-llm-gateway/cmd/elitea-llm-gateway/observability_test.go` — unit tests for `describeForLog` redaction and OTel trace flush on shutdown
- `services/elitea-llm-gateway/internal/gatewaycodes/codes.go` — typed gateway refusal constants, `Refusal`, `GRPCStatus` (`errdetails.ErrorInfo`), `LookupAccountReason`, `RefusalRecorder`, `Token`, `ResolvedProvider`
- `services/elitea-llm-gateway/internal/gatewaycodes/codes_test.go` — unit tests for `GRPCStatus`, `LookupAccountReason`, `Token` redaction, and `RefusalRecorder`
- `services/elitea-llm-gateway/internal/account/account.go` — add non-blank `provider` and `error_code` alongside `reason` on `rejected provider credential` logs
- `services/elitea-llm-gateway/internal/account/workload_identity.go` — add non-blank `provider` and `error_code` on workload-identity credential rejections
- `services/elitea-llm-gateway/internal/grpcapi/observability.go` — `ExtractSupportRef`, `ExtractTraceContext`, server interceptors, span attributes, gRPC trailing metadata (`x-elitea-support-ref`, `x-elitea-provider`, `x-elitea-error-reason`, `x-elitea-error-code`)
- `services/elitea-llm-gateway/internal/grpcapi/listener.go` — wire `grpcrecover`, `allow`, and `observability` unary/stream interceptor chains
- `services/elitea-llm-gateway/internal/grpcapi/auth.go` — structured `gatewaycodes.Refusal.GRPCStatus` on unauthenticated/forbidden mTLS calls
- `services/elitea-llm-gateway/internal/grpcapi/bridge.go` — strip forged `X-Elitea-Support-Ref` HTTP head header; inject validated `support_ref`; redact handler panics via `faults.Panic` + `grpcrecover.Status`; typed `ErrorInfo` on malformed/aborted/oversized frames
- `services/elitea-llm-gateway/internal/grpcapi/server.go` — typed `ErrorInfo` on draining/unavailable RPCs
- `services/elitea-llm-gateway/internal/grpcapi/realtime.go` — typed `ErrorInfo` on realtime malformed/aborted/draining RPCs
- `services/elitea-llm-gateway/internal/grpcapi/observability_test.go` — mTLS gRPC tests for `x-elitea-support-ref` & `traceparent` extraction, malformed `support_ref` replacement, fail-closed authz before metadata extraction, panic secret redaction, and refusal trailers/logs/spans
- `services/elitea-llm-gateway/internal/llmproxy/httpio.go` — map `LookupAccountReason` onto 400/403/503 OpenAI-shaped responses without leaking hosts/IDs; `writeOpenAIErrorContext`, `logProviderRefusalContext`, `resolveBifrostProvider`, `RefusalRecorder` integration
- `services/elitea-llm-gateway/internal/llmproxy/modelmap.go` — record `ResolvedProviderKey` and propagate `ctx` on provider resolution
- `services/elitea-llm-gateway/internal/llmproxy/policy_gate.go` — attach `provider`, `reason`, `error_code`, and `RecordRefusal` on model allowlist, MCP allowlist, and rate-limit refusals
- `services/elitea-llm-gateway/internal/llmproxy/budget_gate.go` — extract shared `writeBudgetVerdictRefusal` helper recording non-blank `provider`, `reason`, `error_code`, and log loop-breaker refusals with `ReasonLoopBreaker` / `CodeLoopBreaker` while keeping HTTP `rate_limit_exceeded`
- `services/elitea-llm-gateway/internal/llmproxy/guardrail_gate.go` — `logGuardrailRefusal` & `writeGuardrailRefusalContext` recording `provider`, `reason`, `error_code` on input/output/streaming blocks
- `services/elitea-llm-gateway/internal/llmproxy/checkconnection_model.go` — `egressAllowsAll` structured log & `RecordRefusal` with non-blank `provider`, `reason`, `error_code`
- `services/elitea-llm-gateway/internal/llmproxy/hopguard.go` — `provider`, `reason`, `error_code`, and `RecordRefusal` on circular-routing refusals
- `services/elitea-llm-gateway/internal/llmproxy/handler.go` — propagate `ctx` to `writeOpenAIErrorContext` / `logProviderRefusalContext` across unary & streaming inference routes (including `streamAnthropic` pre-stream error branch)
- `services/elitea-llm-gateway/internal/llmproxy/audio.go` — propagate `ctx` to `writeOpenAIErrorContext` and invoke `writeBudgetVerdictRefusal` + `RecordRefusal` on audio admission and `audio_unpriced` (`501`) refusals
- `services/elitea-llm-gateway/internal/llmproxy/image_billing.go` — invoke shared `writeBudgetVerdictRefusal` on image budget refusals
- `services/elitea-llm-gateway/internal/llmproxy/multipart.go` — propagate `ctx` to `writeOpenAIErrorContext`
- `services/elitea-llm-gateway/internal/llmproxy/refusal_observability_test.go` — unit tests for account egress refusals, policy/guardrail/check-connection/hop-guard/audio/image/loop-breaker refusals, and prompt/secret redaction

### `services/elitea-subapp-host`
- `services/elitea-subapp-host/go.mod` — promote `libs/go/faults` and `libs/go/observability` to direct requirements with local `replace`
- `services/elitea-subapp-host/go.sum` — synced dependencies (`GOWORK=off go mod tidy`)
- `services/elitea-subapp-host/Containerfile` — `COPY libs/go/observability` alongside `libs/go/faults` and explicit `GOWORK=off` on `go mod download` / `go build`
- `services/elitea-subapp-host/cmd/elitea-subapp-host/main.go` — wire `observability.New` + bounded 5s deferred `Shutdown`
- `services/elitea-subapp-host/cmd/elitea-subapp-host/observability_test.go` — test OTel provider initialization and span flush on shutdown

### `services/elitea-egress-proxy`
- `services/elitea-egress-proxy/go.mod` — promote `libs/go/faults` and `libs/go/observability` to direct requirements with local `replace`
- `services/elitea-egress-proxy/go.sum` — synced dependencies (`GOWORK=off go mod tidy`)
- `services/elitea-egress-proxy/Containerfile` — `COPY libs/go/observability` alongside `libs/go/faults`
- `services/elitea-egress-proxy/cmd/elitea-egress-proxy/main.go` — wire `observability.New` + bounded 5s deferred `Shutdown`
- `services/elitea-egress-proxy/cmd/elitea-egress-proxy/observability_test.go` — test OTel provider initialization and span flush on shutdown

### Documentation
- `services/elitea-worker-rust/docs/source-mapping/gateway-sidecar-observability-20261202.md` — this source mapping
- `services/elitea-worker-rust/docs/source-mapping/README.md` — ledger index entry

---

## 3. Verification, Test Counts, Skips & Advisories

All Go verification ran with `GOWORK=off` matching every `Containerfile` build configuration.

| Command | Scope | Passed | Skipped | Failed | Notes |
|---|---|---:|---:|---:|---|
| `GOWORK=off go test -v -race ./...` (`services/elitea-llm-gateway`) | 21 Go packages | 1486 top-level + 660 subtests | 12 top-level + 5 subtests | 0 | Skipped: 7 `TestPostgres*` tests (`ELITEA_TEST_DATABASE_URL` unset), 3 `TestSecuredGateway*` tests (`ELITEA_TEST_NATS_*` unset), `TestPostgresImageRowAndImagePriceCatalog`, `TestPostgresGuardrailVerdictsInsertAndPrune` |
| `GOWORK=off go vet ./...` (`services/elitea-llm-gateway`) | 21 Go packages | clean | — | 0 | Exited 0 |
| `GOWORK=off go build -o ... ./cmd/elitea-llm-gateway` | gateway binary | clean | — | 0 | Exited 0 |
| `GOWORK=off go test -v -race ./...` (`services/elitea-subapp-host`) | 9 Go packages | 268 top-level + 111 subtests | 32 top-level + 0 subtests | 0 | Skipped: Postgres (`TestPostgresStore*`, `TestDSNReachesTheSession`), native DeepWiki/Inventory engine socket, and fleet/NATS integration tests requiring live Postgres/NATS/engine sidecar |
| `GOWORK=off go vet ./...` (`services/elitea-subapp-host`) | 9 Go packages | clean | — | 0 | Exited 0 |
| `GOWORK=off go build ./cmd/...` (`services/elitea-subapp-host`) | sidecar binary | clean | — | 0 | Exited 0 |
| `GOWORK=off go test -v -race ./...` (`services/elitea-egress-proxy`) | 4 Go packages | 36 top-level + 65 subtests | 0 | 0 | Exited 0 |
| `GOWORK=off go vet ./...` (`services/elitea-egress-proxy`) | 4 Go packages | clean | — | 0 | Exited 0 |
| `GOWORK=off go build ./cmd/...` (`services/elitea-egress-proxy`) | proxy binary | clean | — | 0 | Exited 0 |
| `go test -v ./libs/go/faults/...` | 4 Go packages | 22 top-level + 3 subtests | 0 | 0 | Registry code-generation/legacy-shrink gates remain clean |
| `./scripts/env-drift-check.sh` (`services/elitea-llm-gateway`) | Helm chart vs Go env parity | 0 fail | — | 0 | 58 pre-existing warnings (`0 fail`), exited 0 |

### Targeted PR 1C Proving Suites (`-race`)
- `internal/gatewaycodes`: `TestRefusalGRPCStatusCarriesNonBlankErrorInfo` (including 128-byte `support_ref` retention and 129-byte rejection), `TestLookupAccountReasonAndTokenRedaction`, `TestRefusalRecorderFirstWriteWins` (3/3 pass).
- `internal/grpcapi`: `TestSupportRefAndTraceContextExtractedFromGRPCMetadata`, `TestMalformedSupportRefIsRejectedAndReplaced`, `TestUnauthorizedCallerRejectedBeforeMetadataAndCarriesErrorInfo`, `TestHandlerPanicRedactsSecretAndReportsInternalErrorInfo`, `TestPolicyRefusalOverGRPCAttachesProviderReasonErrorCodeAndSupportRef`, `TestStreamingAnthropicPreStreamRefusalAttachesProviderReasonErrorCodeAndSupportRef` (6/6 pass).
- `internal/llmproxy`: `TestProviderRefusalLogKeepsFixedFieldsOnly`, `TestEgressRefusalPopulatesProviderReasonErrorCodeAndRedactsSecrets`, `TestPolicyAndGuardrailRefusalsNeverLeaveProviderReasonOrErrorCodeBlank` (9 subtests: model allowlist unresolved provider, MCP allowlist, authored rate limit, guardrail block + secret redaction, check-connection egress refusal, hop-guard circular routing, audio budget + `audio_unpriced` 501, image budget, loop-breaker refusal) (pass).
- `cmd/elitea-llm-gateway`: `TestMainWiring`, `TestDescribeForLogAndLogxWrapRedactPostgresConnectionDetails` (joined `PgError`+DSN and real `*pgconn.ConnectError`), `TestGatewayObservabilityInitAndShutdownFlush` (3/3 pass).
- `cmd/elitea-subapp-host`: `TestSubappHostObservabilityInitAndShutdown` (pass).
- `cmd/elitea-egress-proxy`: `TestEgressProxyObservabilityInitAndShutdown` (pass).

### Vulnerability Scanning (`govulncheck`)
- `services/elitea-egress-proxy` (`GOWORK=off govulncheck ./...`): **0 vulnerabilities found**.
- `services/elitea-subapp-host` (`GOWORK=off govulncheck -show verbose ./...`): **0 vulnerabilities affecting code or imported packages**; 1 pre-existing uncalled module-level advisory `GO-2026-5932` (`golang.org/x/crypto@v0.58.0` openpgp, not imported/called).
- `services/elitea-llm-gateway`:
  - Source mode (`GOWORK=off govulncheck ./...`) failed to load `go1.27.3` packages because local `/Users/romanmitusov/go/bin/govulncheck` is compiled with Go 1.26 (`package requires newer Go version go1.27`).
  - Binary mode (`GOWORK=off govulncheck -mode=binary <compiled-gateway-binary>`) scanned the compiled Go 1.27.3 binary and reported **0 new vulnerabilities from PR 1C's dependency additions** (`libs/go/faults`, `libs/go/observability`), alongside **2 pre-existing advisories** outside PR 1C's scope:
    - `GO-2026-6911` (`github.com/mark3labs/mcp-go@v1.5.0`, indirect dep via `bifrost/core@v1.14.1`)
    - `GO-2026-6859` (`net/http@go1.27.3` stdlib patch level)
    - plus 1 pre-existing uncalled module-level advisory (`GO-2026-5932` on `golang.org/x/crypto`).

---

## 4. Replatform Delivery Gate Evidence (`Performance` / `Durability` / `Resilience` / `Security`)

| Property | Mechanism (`path:line`) | Proving Test | Measured Result |
|---|---|---|---|
| **Performance** | `gatewaycodes.RefusalRecorder` stores at most one fixed-size `Refusal` struct per request context under mutex-guarded first-write-wins (`services/elitea-llm-gateway/internal/gatewaycodes/codes.go:363-410`); `observabilityUnaryInterceptor` / `observabilityStreamInterceptor` attach attributes in O(1) without extra RPC/DB hops (`services/elitea-llm-gateway/internal/grpcapi/observability.go:116-204`); `gatewaycodes.Token` rejects values > `maxTokenBytes = 64` (`codes.go:123,238-255`); `gatewaycodes.ValidSupportRef` bounds incoming refs and `ErrorInfo` metadata to `MaxSupportRefBytes = 128` (`codes.go:124-143,208-210`, `observability.go:48-59`). | `TestRefusalRecorderFirstWriteWins`, `TestLookupAccountReasonAndTokenRedaction`, `TestRefusalGRPCStatusCarriesNonBlankErrorInfo`, `TestMalformedSupportRefIsRejectedAndReplaced`, full `-race` suite. | Zero extra DB/NATS round trips per refusal; zero data races under `-race`; bounded string/trailer growth (<= 128 B `support_ref`, <= 64 B tokens). |
| **Durability** | Gateway and sidecars flush buffered OTel trace spans with bounded 5s context timeouts on graceful shutdown after HTTP/gRPC and request-logger drain (`services/elitea-llm-gateway/cmd/elitea-llm-gateway/fault_logging.go:115-128`, `main.go:662-668`; `services/elitea-subapp-host/cmd/elitea-subapp-host/main.go:96-105`; `services/elitea-egress-proxy/cmd/elitea-egress-proxy/main.go:45-54`). Gateway request logs remain outside billing `shutdownSequence` so billing durability never blocks on telemetry. | `TestGatewayObservabilityInitAndShutdownFlush`, `TestSubappHostObservabilityInitAndShutdown`, `TestEgressProxyObservabilityInitAndShutdown`. | Verified OTLP/HTTP export receives completed spans upon `Shutdown` without dropping buffered spans or blocking shutdown past 5s. |
| **Resilience** | `bifrost/core` account/egress errors mapped deterministically via `LookupAccountReason` to 400/403/503 instead of `500 api_error` (`services/elitea-llm-gateway/internal/gatewaycodes/codes.go:257-342`, `internal/llmproxy/httpio.go:130-133,367-423`, `handler.go:1435-1441`); panic recovery in gRPC interceptors (`listener.go:104-113`) and HTTP bridge (`bridge.go:202-226`) isolates handler panics into typed `codes.Internal` `ErrorInfo`; `policy_gate.go:249-355`, `guardrail_gate.go:239-270`, `budget_gate.go:216-251,392-410`, `audio.go:212-238`, `image_billing.go:210-226`, `checkconnection_model.go:197-202`, `hopguard.go:118-132` guarantee non-blank `provider`/`reason`/`error_code` across chat, streaming Anthropic, audio, image, and loop-breaker paths. | `TestEgressRefusalPopulatesProviderReasonErrorCodeAndRedactsSecrets`, `TestPolicyAndGuardrailRefusalsNeverLeaveProviderReasonOrErrorCodeBlank` (9 cases), `TestHandlerPanicRedactsSecretAndReportsInternalErrorInfo`, `TestPolicyRefusalOverGRPCAttachesProviderReasonErrorCodeAndSupportRef`, `TestStreamingAnthropicPreStreamRefusalAttachesProviderReasonErrorCodeAndSupportRef`. | All policy, guardrail, egress, streaming Anthropic, audio/image, loop-breaker, check-connection, hop-guard, and panic paths emit non-blank `provider`, `reason`, `error_code`, and `support_ref` in logs, gRPC trailers/status, and OTel spans. |
| **Security** | Interceptor ordering executes `grpcrecover` -> mTLS `allow` -> `observability` so unauthorized callers are rejected with fail-closed `ErrorInfo` before metadata `support_ref`/`traceparent` parsing (`services/elitea-llm-gateway/internal/grpcapi/listener.go:104-113`, `auth.go:63-100`). `ExtractSupportRef` strictly allowlists `[A-Za-z0-9_.:-]` <= 128 B and replaces invalid/multi-valued metadata with server-generated IDs (`observability.go:48-59`, `codes.go:129-143`). Spoofed HTTP `X-Elitea-Support-Ref` head headers are stripped (`bridge.go:49-62,185-187`). `Token` redacts non-token values (`codes.go:238-255`), `describeForLog` + `newPostgresRedactingHandler` strip Postgres DSNs/credentials/hosts from both `"err"` and `"cause"` (`fault_logging.go:16-113`, `main.go:68`), and `serveHTTP` uses `faults.Panic` instead of formatting `%v` panic payloads (`bridge.go:202-226`). | `TestUnauthorizedCallerRejectedBeforeMetadataAndCarriesErrorInfo`, `TestMalformedSupportRefIsRejectedAndReplaced`, `TestHandlerPanicRedactsSecretAndReportsInternalErrorInfo`, `TestDescribeForLogAndLogxWrapRedactPostgresConnectionDetails`, `TestEgressRefusalPopulatesProviderReasonErrorCodeAndRedactsSecrets`, `TestPolicyRefusalOverGRPCAttachesProviderReasonErrorCodeAndSupportRef`, `TestStreamingAnthropicPreStreamRefusalAttachesProviderReasonErrorCodeAndSupportRef`. | Confirmed zero prompt, API key, DSN, dial-host, DB credential, or raw panic-secret leakage across logs (`"err"` & `"cause"`), HTTP bodies, gRPC errors, trailers, and OTel spans; unauthorized mTLS requests rejected fail-closed. |

---

## 5. Recovery Guarantee Matrix (§2)

Only `(component x phase)` pairs touched by PR 1C are listed below; model checkpointing, HITL pause, Code execution, and NATS ledger settlement internals were not altered.

| Component | Phase | Class | Meaning & Behaviour | Enforcing Code (`path:line`) | Proving Test |
|---|---|---|---|---|---|
| **LLM gateway** | Admission (mTLS authz & request validation) | **F — Typed failure** | Unauthenticated/unauthorized or malformed gRPC requests fail closed before upstream dispatch with typed `errdetails.ErrorInfo` (`provider="gateway"`, non-blank `reason` and `error_code`) and operator `support_ref`, leaving no partial spend. | `internal/grpcapi/listener.go:104-113`, `internal/grpcapi/auth.go:63-100`, `internal/gatewaycodes/codes.go:198-220` | `TestUnauthorizedCallerRejectedBeforeMetadataAndCarriesErrorInfo`, `TestMalformedSupportRefIsRejectedAndReplaced` |
| **LLM gateway** | Policy, guardrail, egress, audio/image, loop-breaker & hop-guard refusal | **F — Typed failure** | Policy/guardrail/egress/audio/image/loop-breaker/hop refusals fail closed pre-dispatch (including `streamAnthropic` pre-stream errors) or mid-stream on output guardrail block with OpenAI-shaped HTTP error + non-blank `provider`, `reason`, `error_code`, `support_ref` in logs, gRPC trailers, and OTel spans, zero secret/prompt leakage. | `internal/llmproxy/policy_gate.go:249-355`, `internal/llmproxy/guardrail_gate.go:239-270`, `internal/llmproxy/budget_gate.go:216-251,392-410`, `internal/llmproxy/audio.go:212-238`, `internal/llmproxy/image_billing.go:210-226`, `internal/llmproxy/handler.go:1435-1441`, `internal/llmproxy/httpio.go:130-133,367-423`, `internal/llmproxy/hopguard.go:118-132`, `internal/grpcapi/observability.go:150-210` | `TestEgressRefusalPopulatesProviderReasonErrorCodeAndRedactsSecrets`, `TestPolicyAndGuardrailRefusalsNeverLeaveProviderReasonOrErrorCodeBlank`, `TestPolicyRefusalOverGRPCAttachesProviderReasonErrorCodeAndSupportRef`, `TestStreamingAnthropicPreStreamRefusalAttachesProviderReasonErrorCodeAndSupportRef` |
| **LLM gateway** | Handler panic / crash isolation during model call bridge | **F — Typed failure** | Unexpected handler panics inside `serveHTTP` or gRPC interceptors recover cleanly per-RPC via `grpcrecover` + `faults.Panic`, emit redacted structured log + `codes.Internal` `ErrorInfo` (`reason="INTERNAL_PANIC"`, `error_code="internal.panic"`), and preserve sibling RPCs/process health. | `internal/grpcapi/bridge.go:202-226`, `internal/grpcapi/listener.go:104-113` | `TestHandlerPanicRedactsSecretAndReportsInternalErrorInfo` |
| **LLM gateway / Subapp host / Egress proxy** | Graceful shutdown / telemetry flush | **I — Idempotent / bounded cleanup** | `observability.Provider.Shutdown` flushes spans under a 5s timeout after traffic drains (and after `requestLogger.Stop` on gateway), avoiding unbounded hang on collector outage. | `elitea-llm-gateway/cmd/elitea-llm-gateway/main.go:662-668`, `elitea-subapp-host/cmd/elitea-subapp-host/main.go:96-105`, `elitea-egress-proxy/cmd/elitea-egress-proxy/main.go:45-54` | `TestGatewayObservabilityInitAndShutdownFlush`, `TestSubappHostObservabilityInitAndShutdown`, `TestEgressProxyObservabilityInitAndShutdown` |

Untouched phases (`fan-out child`, `HITL pause`, `Code execution`, `settlement` ledger writes, `Web/browser`) retain their existing platform guarantees documented in prior wave ledgers.

---

## 6. Real-Browser / Deployment & Fixture Honesty

- **No deployed real-model Docker/Kubernetes stack or real-browser run in PR 1C**: This PR modifies Go observability/error wiring in `elitea-llm-gateway`, `elitea-subapp-host`, and `elitea-egress-proxy` with zero UI (`apps/elitea-web`) or migration changes. Verification was performed via Go `-race` unit/in-process gRPC mTLS integration tests, `go vet`, `go build`, `libs/go/faults` gates, `env-drift-check.sh`, and `govulncheck`; no disposable real-model Compose stack image build or browser session was executed.
- **Fixtures**: All new tests construct hermetic in-process fixtures (`httptest.Server` OTLP/HTTP trace collector, ephemeral mTLS test PKI, in-memory `policy.Snapshot` + `stubCounter`, mock `llmproxy.Router` / guardrail stubs, and `pgconn` error values). No database rows were seeded or modified, and Postgres/secured-NATS/native-sidecar integration tests stayed skipped cleanly (`ELITEA_TEST_DATABASE_URL` and `ELITEA_TEST_NATS_*` unset).

---

## 7. Follow-Ups

1. **Toolchain alignment for source-mode `govulncheck` on `elitea-llm-gateway`**: Install/build `govulncheck` using Go >= 1.27 (matching `services/elitea-llm-gateway/go.mod`) in developer and CI environments so `govulncheck ./...` runs in source mode without requiring `-mode=binary`.
2. **Pre-existing dependency upgrades (separate from PR 1C)**: `github.com/mark3labs/mcp-go` (`GO-2026-6911` via `bifrost/core@v1.14.1`) and Go toolchain `1.27.4` (`GO-2026-6859`) were pre-existing in `origin/main` and left untouched per PR scope discipline.
3. **End-to-end distributed trace smoke check**: After Wave 1 branches merge to `main`, verify one live `elitea-main` -> `elitea-llm-gateway` -> `elitea-egress-proxy` / `elitea-subapp-host` request in a disposable real-model stack to confirm parent-child OTel span linkage in the collector UI.
