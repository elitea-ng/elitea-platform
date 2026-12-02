# Go Main Fault Logging, Support-Ref/OTel Propagation & Core HTTP Error Normalization (PR 1B)

> Covers PR 1B: registering structured Go Main fault codes in `libs/go/faults/registry/main.json`, wiring `faults.Log` across runtime gRPC output ingestion, HTTP action execution, agent execution lifecycles, and LLM proxy streams, propagating server-minted `x-elitea-support-ref` and W3C OTel trace context to the LLM Gateway (`llmproxy`) and from Worker output streams (`output/server.go`), and normalizing core `api/v2` HTTP error responses onto `httperr.Write`.

---

## Business behavior reference & what was deliberately not ported

**Taken from the current platform (`elitea-sdk` / `pylon`)**

- Operators and callers can correlate an HTTP error or runtime execution failure with server logs and downstream LLM Gateway calls using one support reference and trace identifier.
- Invalid requests, missing resources, authorization refusals, egress blocks, and service unavailability return structured HTTP status codes and readable user sentences.

**Deliberately NOT ported**

- **Raw prompt/secret/credential logging or response echo**: legacy Pylon/SDK exception strings and Flask/JSON error bodies sometimes echoed request parameters, upstream credentials, headers, target URLs, stderr, or recovered panic payloads verbatim. Every `faults.Log` / `httperr.Write` site binds only safe typed IDs (`execution_id`, `conversation_id`, `project_id`, `node_id`, `toolkit_id`, `operation`, `status`, `method`, `trace_id`, `support_ref`) and `faults.Panic` rather than raw user prompts, LLM inputs, credentials, headers, bodies, or raw SQL.
- **Forged client `X-Elitea-Support-Ref` trust**: `stripIdentityHeaders` deletes any client-supplied `X-Elitea-Support-Ref` (`httperr.SupportRefHeader`), `callContext` overwrites `x-elitea-support-ref` with `faults.SupportRef(ctx)` only, and `output/server.go` binds `execution_id` as `support_ref` only **after** `AuthorizeOutput` succeeds.
- **Raw `http.Error` leakage**: core non-streaming `api/v2` handlers now emit structured `httperr.Write` envelopes (`message`, `code`, `action`, `support_ref`) with server-side cause logging through `logx` / `faults.Log` instead of ad-hoc plain-text errors.

---

## Fault registry additions (`libs/go/faults/registry/main.json`)

Added 52 registered Main fault codes (`worker.json` and `runtime.json` untouched) and ran `go generate ./libs/go/faults` (`codes_gen.go` and `docs/errors/README.md`):

- `output.*` (3): `output.authorization_failed`, `output.frame_rejected`, `output.runtime_failure_recorded`
- `httpaction.*` (5): `httpaction.egress_denied`, `httpaction.request_invalid`, `httpaction.policy_denied`, `httpaction.response_limit_exceeded`, `httpaction.dispatch_failed`
- `execution.*` (11): `execution.launch_failed`, `execution.resume_failed`, `execution.pause_failed`, `execution.cancel_failed`, `execution.cancel_not_allowed`, `execution.idempotency_conflict`, `execution.capacity_busy`, `execution.node_recovery_unavailable`, `execution.task_not_found`, `execution.task_expansion_unsupported`, `execution.task_status_unavailable`
- `llmproxy.*` (4): `llmproxy.gateway_unavailable`, `llmproxy.stream_broken`, `llmproxy.audio_limit_exceeded`, `llmproxy.realtime_accept_failed`
- `api.*` (5): `api.invalid_request`, `api.authentication_required`, `api.forbidden`, `api.not_found`, `api.gateway_timeout`
- `events.*` (2): `events.stream_unsupported`, `events.source_unavailable`
- `browsersession.*` (9): `browsersession.origin_not_allowed`, `browsersession.not_found`, `browsersession.lookup_unavailable`, `browsersession.authorization_unavailable`, `browsersession.ended`, `browsersession.websocket_required`, `browsersession.too_many_views`, `browsersession.supervisor_busy`, `browsersession.unavailable`
- `mcp.*` (5): `mcp.sse_required`, `mcp.resume_cursor_unavailable`, `mcp.resume_lookup_unavailable`, `mcp.toolkit_observation_unavailable`, `mcp.authentication_unavailable`
- `inventory.*` (1): `inventory.not_enabled`
- `auth.*` (6): `auth.session_create_failed`, `auth.too_many_attempts`, `auth.sso_unavailable`, `auth.saml_missing_cookie`, `auth.saml_missing_response`, `auth.user_provisioning_failed`
- `toolkit.*` (1): `toolkit.operation_failed`

---

## Changed paths

### Fault registry & generated artifacts
- `libs/go/faults/registry/main.json`
- `libs/go/faults/codes_gen.go`
- `docs/errors/README.md`

### LLM Proxy & OTel / Support-Ref propagation
- `services/elitea-main/internal/llmproxy/identity.go`
- `services/elitea-main/internal/llmproxy/gateway_client.go`
- `services/elitea-main/internal/llmproxy/proxy.go`
- `services/elitea-main/internal/llmproxy/proxy_realtime.go`
- `services/elitea-main/internal/llmproxy/fault_tracing_test.go` (new)

### gRPC output server, HTTP actions & Agent execution lifecycle logging
- `services/elitea-main/internal/transport/runtimegrpc/output/server.go`
- `services/elitea-main/internal/transport/runtimegrpc/output/fault_logging_test.go` (new)
- `services/elitea-main/internal/application/output/runtime_failure.go`
- `services/elitea-main/internal/application/httpaction/service.go`
- `services/elitea-main/internal/application/httpaction/fault_logging_test.go` (new)
- `services/elitea-main/internal/application/agentexecution/fault_logging.go` (new)
- `services/elitea-main/internal/application/agentexecution/adhoc.go`
- `services/elitea-main/internal/application/agentexecution/admission.go`
- `services/elitea-main/internal/application/agentexecution/cancel.go`
- `services/elitea-main/internal/application/agentexecution/continue.go`
- `services/elitea-main/internal/application/agentexecution/credential_authorization.go`
- `services/elitea-main/internal/application/agentexecution/governed_refusal.go`
- `services/elitea-main/internal/application/agentexecution/regenerate.go`
- `services/elitea-main/internal/application/agentexecution/start.go`
- `services/elitea-main/internal/application/agentexecution/fault_logging_test.go` (new)

### Core `api/v2` HTTP normalization & ADR-0012 shared facade helpers
- `services/elitea-main/internal/providerhost/facade/facade.go`
- `services/elitea-main/internal/api/v2/inventory/config.go`
- `services/elitea-main/internal/api/v2/inventory/inventory.go`
- `services/elitea-main/internal/api/v2/admin/roles.go`
- `services/elitea-main/internal/api/v2/agentexecution/application_task.go`
- `services/elitea-main/internal/api/v2/agentexecution/cancel.go`
- `services/elitea-main/internal/api/v2/agentexecution/interrupts.go`
- `services/elitea-main/internal/api/v2/agentexecution/node_recovery.go`
- `services/elitea-main/internal/api/v2/agentexecution/route.go`
- `services/elitea-main/internal/api/v2/agentexecution/steering.go`
- `services/elitea-main/internal/api/v2/agentexecution/fault_http_test.go` (new)
- `services/elitea-main/internal/api/v2/auth/oidc.go`
- `services/elitea-main/internal/api/v2/auth/saml.go`
- `services/elitea-main/internal/api/v2/auth/signin.go`
- `services/elitea-main/internal/api/v2/auth/signin_attempts.go`
- `services/elitea-main/internal/api/v2/browsersessions/view.go`
- `services/elitea-main/internal/api/v2/events/handler.go`
- `services/elitea-main/internal/api/v2/mcp/governed_inbound.go`
- `services/elitea-main/internal/api/v2/mcp/resume_stream.go`
- `services/elitea-main/internal/api/v2/toolkits/handler.go`

> Intentionally untouched: `libs/go/faults/registry/{worker,runtime}.json` and PR 2A perf files (`internal/infra/db/repos/{agent_trace,node_events,replay_events,applications}.go`, `internal/api/v2/mcp/catalog.go`, `internal/api/v2/{events/events,executions/events,notifications/events}.go`). External IdP callback error responses (`saml.go` assertion/binding conflict and `oidc.go` token/binding conflict) keep existing exact plain-text contracts tested by `saml_cookie_test.go` and `oidc_binding_test.go`.

---

## Performance / Durability / Resilience / Security

| Property | Mechanism (`path:line`) | Proving test | Measured result |
|---|---|---|---|
| **Performance** | `facade.EnvLookup` & `facade.WriteDisabled` shared out of `internal/api/v2/inventory` (`internal/providerhost/facade/facade.go:251-263`, `internal/api/v2/inventory/config.go:54`, `inventory.go:138`); `gatewayPropagator` reuses global propagator / static composite fallback with zero per-call allocation (`internal/llmproxy/gateway_client.go:314-332`); `safeSupportRefMetadata` validates support-ref in O(n) single pass (`n <= 128`, no regex/heap churn). | `TestAFacadeStaysInsideTheADR0012Budget`, `TestARecordedExceptionIsStillTheRatchet`, `TestGatewayClient_PropagatesSupportRefAndOTelMetadata` | `inventory`: `3` files, `245` net lines (budget `8/250`, down from `252` before extraction). Targeted suite 0 race failures. |
| **Durability** | Failed HTTP writes / stream aborts / runtime failures never mutate execution durable state before commit; `logRuntimeFailureRecorded` records structured failure attributes **after** `AppendRuntimeFailure` / `AuthorizeOutput` succeeds (`internal/transport/runtimegrpc/output/server.go:248,343,1615-1638`); panic observer in `runtime_failure.go:312` captures `faults.Panic` tied to `execution_id`. | `TestOutputServer_RuntimeFailureFaultLoggingAndTraceExtraction`, `TestExecutionLifecycleFaultLoggingAndNoPromptLeakage` | `PASS` (0.01s each); runtime failure persisted once, logged with `execution_id` and `trace_id`. |
| **Resilience** | Every `faults.Log` / `httperr.Write` path handles nil request (`writeStartRequestError`, `writeProvisioningFailureWithRequest`), nil logger (`s.log()`), nil/disabled facade (`facade.WriteDisabled`), and bounded metadata; `gatewayPropagator` falls back to `TraceContext` + `Baggage` even when `otel.GetTextMapPropagator()` has zero configured fields (`internal/llmproxy/gateway_client.go:316-322`). | `TestRegistryIsWellFormed`, `TestEveryRegisteredCodeIsUsed`, `TestGatewayClient_GovernanceStatusAndUnsafeSupportRefSanitization`, `TestService_ResponseLimitExceededFaultLogging`, `TestStartRoute_NormalizesHTTPErrorsWithSupportRefAndHidesSecrets` | All 9 new unit test functions + `libs/go/faults` registry gates pass (`PASS`). |
| **Security** | Forged client `X-Elitea-Support-Ref` deleted in `stripIdentityHeaders` (`internal/llmproxy/identity.go:297`); outbound `callContext` deletes/re-writes `x-elitea-support-ref` from verified `faults.SupportRef(ctx)` + strips control chars (`internal/llmproxy/gateway_client.go:366-383`); `output/server.go:209-248` does **not** bind `execution_id` as `support_ref` until `AuthorizeOutput` succeeds (prevents unauthenticated peer log-ref spoofing); zero prompt/HITL/token/SQL/URL/stderr fields passed to `faults.Log` or `httperr.Write` (`httpaction/service.go:461-485`, `agentexecution/fault_logging.go:16-71`, `runtimegrpc/output/server.go:1615-1638`). | `TestGatewayClient_GovernanceStatusAndUnsafeSupportRefSanitization`, `TestProxy_FaultLogsCarrySupportRefAndNoSecrets`, `TestOutputServer_RejectedFrameAndAuthorizationFaultLogging/unauthorized_peer_does_not_forge_support_ref`, `TestService_EgressDeniedFaultLoggingAndNoSecretLeakage`, `TestExecutionLifecycleFaultLoggingAndNoPromptLeakage`, `TestStartRoute_NormalizesHTTPErrorsWithSupportRefAndHidesSecrets` | Verified zero leakage of sentinel tokens, authorization secrets, prompts, HITL payloads, target URLs, or internal stack traces across captured logs and HTTP response bodies. |

### Security checklist (`rules/replatform-delivery-gate.md` §3a & `rules/security.md`)

- **Trust boundaries & identity**: Applies (`llmproxy/identity.go:297`, `gateway_client.go:373-382`, `output/server.go:248`). Verified by stripping `X-Elitea-Support-Ref` and proving unauthorized gRPC frames log without binding unverified `execution_id` as `support_ref`.
- **Authorization (object level)**: Existing route/RPC authorization untouched; `api/v2/agentexecution/route.go`, `cancel.go`, `interrupts.go`, `node_recovery.go`, `steering.go` map authorization/not-found refusals fail-closed via `httperr.Write`.
- **Input, parsing & amplification**: Does not relax any payload/YAML/stream limits; logs limit breaches (`httpaction.response_limit_exceeded`, `llmproxy.audio_limit_exceeded`) with fixed integer bounds only.
- **Injection & URL construction**: No SQL string interpolation or URL builder relaxation introduced; header/metadata `safeSupportRefMetadata` rejects CR/LF/control bytes (`gateway_client.go`).
- **Egress & SSRF**: Egress denials in `httpaction/service.go:358` retain exact refusal semantics while emitting redacted `httpaction.egress_denied` diagnostics (omitting target URL).
- **Secrets**: Secret-scanned `git diff --cached` cleanly (0 matches). Proving tests explicitly verify sentinel secrets (`Bearer ...`, `sk-...`, prompt text, HITL values) are absent from logs and HTTP responses.
- **Cross-layer differentials & version skew**: `libs/go/faults/registry/main.json` regenerated cleanly with `go generate ./libs/go/faults`; `worker.json`/`runtime.json` untouched; `x-elitea-support-ref` and W3C `traceparent` use standard metadata keys compatible with older/newer gateway servers.
- **Agentic delegation / TOCTOU / Sandbox / AuthN / RCE**: Not widened; `oidc.go` / `saml.go` preserve exact IdP verification & PKCE/cookie rejection paths while normalizing server unavailability/internal errors through `httperr.Write`.

---

## §2 Recovery-guarantee matrix rows

| Component | Phase | Class | Enforcing code (`path:line`) | Proving evidence |
|---|---|---|---|---|
| **Main** | model call (before/after first token) | **F** / **R** | Streaming errors logged with `support_ref` & `traceparent` (`internal/llmproxy/proxy.go:194-229`, `gateway_client.go:366-383`, `agentexecution/fault_logging.go:66-71`); existing checkpoint/retry semantics unchanged. | `TestGatewayClient_PropagatesSupportRefAndOTelMetadata`, `TestProxy_FaultLogsCarrySupportRefAndNoSecrets` |
| **LLM gateway** | model call | **I** | Outbound gRPC calls propagate `x-elitea-support-ref` and W3C `traceparent` (`internal/llmproxy/gateway_client.go:136,366-383,719`). | `TestGatewayClient_PropagatesSupportRefAndOTelMetadata`, `TestGatewayClient_GovernanceStatusAndUnsafeSupportRefSanitization` |
| **Main** | tool call (`httpaction`) | **I** / **F** | Egress denials, policy refusals, and response limit breaches fail closed and emit redacted `faults.Log` keyed by `execution_id` (`internal/application/httpaction/service.go:240-456`). | `TestService_EgressDeniedFaultLoggingAndNoSecretLeakage`, `TestService_ResponseLimitExceededFaultLogging` |
| **Main** | HITL pause and decision | **R** | `interrupts.go`, `credential_authorization.go:147`, `governed_refusal.go` normalize API errors to `httperr.Write` with `support_ref` and log pause/resume faults without HITL decision payloads (`agentexecution/fault_logging.go`). | `TestExecutionLifecycleFaultLoggingAndNoPromptLeakage/resume_failure_logs_execution.resume_failed_without_HITL_value`, `.../pause_failure_logs_execution.pause_failed_with_execution_support_ref` |
| **Main** | output delivery and acknowledgement | **R** / **I** | `output/server.go:195-343,1590-1638` extracts incoming `traceparent`, binds `support_ref` post-authorization, and logs rejected frames / runtime failures once; `runtime_failure.go:312` panics use `faults.Panic`. | `TestOutputServer_RuntimeFailureFaultLoggingAndTraceExtraction`, `TestOutputServer_RejectedFrameAndAuthorizationFaultLogging` |
| **Main** | admission & settlement | **F** | Normalized typed HTTP responses via `httperr.Write` (`v2/agentexecution`, `v2/toolkits`, `v2/events`, `v2/mcp`, `v2/browsersessions`, `v2/inventory`, `v2/auth`, `v2/admin`). | `TestStartRoute_NormalizesHTTPErrorsWithSupportRefAndHidesSecrets`, targeted `api/v2/...` suites |

---

## Verification, dependency advisories & skips

### Targeted post-final-edit verification (`go test -race -v -count=1 ...`)
Executed across `libs/go/faults/...` and all 15 modified/new `services/elitea-main` packages after the final edit (`providerhost/facade` + `api/v2/inventory`):
- **Result**: `EXIT=0`, **1,633 passed**, **465 skipped**, **0 failed** across 19 test packages (`cmd/faultsgen`, `llmproxy/gatewaytest`, `llmproxy/llmproxytest` have no test files).
- **Skips**: All 465 skipped cases are `*_postgres_integration_test.go` cases skipped because `ELITEA_TEST_DATABASE_URL` is unset in this local unit verification environment.
- **`go vet ./libs/go/faults/... ./services/elitea-main/...`**: `EXIT=0` (`GO_VET_OK`).

### Earlier full workspace scan (prior to `providerhost/facade` extraction)
- `go test -race -v ./libs/go/faults/... ./services/elitea-main/...`: **9,850 passed**, **3,413 skipped** (`ELITEA_TEST_DATABASE_URL` unset), **2 failed**:
  1. `internal/api/v2` (`TestAFacadeStaysInsideTheADR0012Budget`): failed at `252` net lines on `inventory`; **fixed** via `providerhost/facade.{EnvLookup,WriteDisabled}` (`inventory` now `245` net lines, passing in the post-final-edit run above).
  2. `internal/api/v2/eliteacore` (`TestBlueprintsImportRoundTrip`): pre-existing failure on `origin/main` when `ELITEA_TEST_DATABASE_URL` is unset (`blueprints_roundtrip_postgres_integration_test.go:79` asserts `agents >= 1` after its DB-gated subtests skip). Confirmed untouched by this branch.

### Dependency advisories (`govulncheck ./...`)
- `libs/go/faults`: `No vulnerabilities found.`
- `services/elitea-main`: `Your code is affected by 0 vulnerabilities.` (`0` vulnerabilities in imported packages; `1` pre-existing uncalled advisory `GO-2026-5932` in required module `golang.org/x/crypto@v0.58.0`; `go.mod`/`go.sum` untouched by PR 1B).

### Real-browser & fixture honesty
- **Real-browser proof**: Not run in PR 1B scope (deferred to live disposable-stack integration alongside LLM Gateway).
- **Fixtures**: All unit/component proofs used Go `httptest` servers, mock gRPC streams/servers (`llmproxytest`), in-memory `slog.Handler` log buffers, and existing repository test fakes without a live PostgreSQL database or LLM Gateway container.

---

## Follow-ups

1. Live disposable-stack smoke check verifying end-to-end `x-elitea-support-ref` + OTel `traceparent` correlation between `elitea-main` and `elitea-llm-gateway` logs.
2. Separate PR normalization (if desired) for long-lived SSE endpoints (`api/v2/events/events.go`, `api/v2/executions/events.go`, `api/v2/notifications/events.go`) excluded from PR 1B to avoid colliding with PR 2A.
