# The `/llm` caller contract

How a Rust service calls the platform's model edge (`elitea-main` `/llm`,
`internal/llmproxy`, in front of the LLM gateway). There are two callers:

- the agent worker: `services/elitea-worker-rust`, `transport/openai_compatible_facade.rs`;
- the engines' model client: this crate, used by DeepWiki and Inventory.

Both must call it alike, so that the edge, the budget gate and the spend
analytics cannot tell them apart. The transport-agnostic half of the
contract is one crate both build on, `libs/rust/llm-wire`: the routes, the
header names and value rules, refusal codes and retry hints, the bounded SSE
splitter, usage, reasoning and tool-call assembly, each with a lenient
(engine) and a strict (worker) profile. Request bodies, transports, retries
and the per-event state machines stay in each caller.

The machine-readable half is `conformance/llm-caller/contract.json`. Both
callers assert it:

- the worker in `every_contract_refusal_has_the_contract_code_and_retry_hint`
  and `assert_exact_captured_request`;
- this crate in `tests/caller_contract.rs`.

A change to the contract changes that file, and both suites run on it.

## Transport: `elitea.llm.v1.ModelService`

Neither caller sends HTTP to `/llm` any more (#1359 U2). Both call
`elitea.llm.v1.ModelService` (`libs/proto/elitea/llm/v1/model.proto`) over
gRPC with mutual TLS on elitea-main's internal platform listener
(`https://elitea-main:9446`), through the shared client
`libs/rust/model-rpc`. elitea-main runs each call through the public `/llm`
pipeline in process (`internal/transport/modelgrpc`): authentication,
project selection, the execution verifier and the budget gate are the same
code a browser's `/llm` request passes. So everything below still holds:

- the route is the RPC (`ChatCompletions`, `Messages`, `Embeddings`, …),
  named from the path the caller would have posted to;
- the headers below travel as call fields (the bearer as `authorization`
  metadata, the project and execution as fields of the call);
- a 2xx answer arrives as a head (status, `content-type`) and the body
  bytes, SSE framing included, so the wire parsing is unchanged;
- a refusal is a gRPC status carrying the `elitea-model-refusal-bin`
  trailer: the HTTP status, `content-type`, `retry-after` and body the edge
  answered. Both callers turn it back into that HTTP answer and map it with
  the table under Refusals. A status with no trailer is a failed hop (for
  example `PermissionDenied`: the listener does not admit the caller's
  client certificate, `ELITEA_MODEL_SERVICE_CLIENTS`).

The listener admits only identities in `ELITEA_MODEL_SERVICE_CLIENTS`: the
worker's SPIFFE id and the sub-application callback identity
(`dns:elitea-subapp-callback`) the engines present.

The Python SDK's side of the gateway is covered separately: the
`elitea-sdk compatibility` section of `services/elitea-llm-gateway/CLAUDE.md`,
and the tier-1/2/3 SDK conformance gates.

## Request

| | Value |
| --- | --- |
| Route | `POST {base}/llm/v1/chat/completions` (the engine also uses `/llm/v1/embeddings`) |
| `Authorization` | `Bearer <token>`, marked sensitive. The worker uses the execution actor's token; an engine uses the callback token minted for its invocation. |
| `X-Project-Id` | The billing project (ADR-0018's primary selector). A bound token with any other selector gets 400 `project_scope_conflict`. |
| `X-Elitea-Execution-Id` | The run the call belongs to (see below) |
| Not sent | `OpenAI-Organization` (the edge's fallback selector) and `OpenAI-Project` (never a selector) |
| Body | OpenAI chat completions: `max_completion_tokens`; when streaming, `stream_options.include_usage: true`; `reasoning_effort` only when configured |

### The execution id

The edge keeps an execution id only when it can vouch for it. It never
refuses a call for it: an absent, malformed, unknown or unverifiable id is
dropped, and the call is billed with no run.

1. **Shape** (`executionIDFromHeader`): 1–128 bytes of `A-Za-z0-9-_.`. There
   is no `:`, because the evaluation namespace uses it.
2. **Runtime execution** (the worker): 32 lowercase hex characters, the
   claimed execution. It is kept when `elitea_runtime.execution_jobs` holds
   it for the resolved project and actor, and it is unsettled or settled
   within 5 minutes (`ExecutionAttributionVerifier.VerifyExecution`).
3. **Provider invocation** (an engine): `callback-<token uuid>`. The facade
   writes it into `llm_settings.execution_id` (`material.CallbackSettings`).
   It is kept only when the uuid names the token that authenticated the call
   (`auth.User.TokenID`), owned by the caller, bound to the project, and not
   expired more than 5 minutes ago (`VerifyCallbackExecution`). Only the
   holder of that bearer can claim the id, and only while the bearer lives.

A kept id is re-signed into the gateway identity (signature v2). It lands in:

- `gateway.llm_request_logs.execution_id`;
- `gateway.llm_usage_events`.

## Refusals

The gateway's body is `{"error": {"message", "type", "code", "scope"?}}`.
Every caller maps a final status to the same code:

| Status | Code | Retryable |
| --- | --- | --- |
| 402, `type: budget_exceeded`, `scope: member` (or no scope with `code: member_budget_exceeded`) | `model_gateway.member_budget_exhausted` | no |
| 402, `type: budget_exceeded`, `scope: project` | `model_gateway.project_budget_exhausted` | no |
| 402, `type: budget_exceeded`, `scope: provider` (the model provider's own quota or billing) | `model_gateway.provider_quota_refused` | no |
| 402, anything else (no scope, or a scope this version does not know) | `model_gateway.budget_exhausted` | no |
| 401 | `model_gateway.unauthorized` | no |
| 403 | `model_gateway.forbidden` | no |
| 408, 504 | `model_gateway.upstream_timeout` | yes |
| 429 | `model_gateway.rate_limited` | yes |
| 409 | `model_gateway.conflict` | yes |
| 5xx | `model_gateway.unavailable` | yes |
| other 4xx | `model_gateway.rejected` | no |

The engine's user-facing message names the scope ("The member model budget
is exhausted …", "The provider model quota is exhausted …"), and its category
is `invalid_input`. A refusal with the scope `provider` is no budget of the
platform: the desktop app, the worker and the engines word it as the
provider's own, and none of them links it to the usage view. Neither caller ever
repeats the gateway's text unsanitised.

## Reasoning models

- **`reasoning_effort`:** `none | low | medium | high`, sent only when
  configured (`llm_settings.reasoning_effort`). With any effort other than
  `none` no `temperature` is sent; the worker refuses that pair at
  configuration.
- **Reasoning text:** read from `reasoning_content` or `reasoning`, in the
  message or in stream deltas. Both present and different is refused. It is
  never part of the answer, and never streamed as answer text.
- **Usage:** `completion_tokens_details.reasoning_tokens` (the worker's
  thinking token count) and `prompt_tokens_details.cached_tokens`.
- **Bare `</think>`:** a server without a reasoning parser (Qwen3 on vLLM)
  leaves a bare `</think>` in `content`. The engine takes the text before the
  last one as reasoning.

## Tracing

One span per model request, exported over OTLP (HTTP/protobuf). Export is on
when `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` or `OTEL_EXPORTER_OTLP_ENDPOINT` is
set, unless `OTEL_SDK_DISABLED=true`.

| | Worker | Engine |
| --- | --- | --- |
| Span | `agent.model.request` | `engine.model.request` |
| Shared attributes | `model_adapter`, `model_name`, `billing_project_id`, `streaming`, `outcome`, `error_code`, `retryable` | the same |
| Own attributes | `turn`, `tool_count` | `engine`, `operation`, `execution_id`, `attempts`, `http_status` |
| `service.name` | `elitea-worker-rust` | `elitea-deepwiki-engine`, … |

## Limits and timeouts

| | Worker | Engine |
| --- | --- | --- |
| Transport | `ModelService` on elitea-main's internal platform listener (`platform_origin`, mTLS with the worker's runtime client certificate) | `ModelService` on the platform listener (`ELITEA_*_MODEL_SERVICE_URL`, else the origin of `llm_settings.api_base`, which must then be https), trusting `ELITEA_*_CALLBACK_CA_FILE` and presenting `ELITEA_*_CALLBACK_CERT_FILE` / `_KEY_FILE` |
| Retries | none in the facade (the ADK decides from `retryable`) | up to `llm_settings.max_retries` (default 2), backoff 0.5 s · 2ⁿ ≤ 8 s, honours `retry-after` ≤ 60 s |
| Response headers / non-stream request | 120 s | 10 min |
| Stream idle | 120 s | 5 min |
| Stream total | none | 2 h |
| Refusal body read | 4 KiB | 16 KiB |
| SSE caps | the adk decoder's | line and event 1 MiB, stream 64 MiB, 200 000 events |

## Known differences (follow-ups, not contract)

- **Redirects:** the engine refuses them (no redirect policy), so a 3xx
  status is a final, non-retryable refusal. The worker files 3xx as
  `unavailable`, which is retryable. The code agrees; the retry does not.
- **Worker gaps found in the 2026-10-07 review:**
  - no HTTP retries of its own;
  - no total-stream timeout;
  - a client certificate that is never rotated (the platform listener now
    verifies it: it must chain to the runtime CA);
  - no embeddings client.
- **Engine platform hop:** an engine reaches elitea-main only on the
  platform listener named by `ELITEA_DEEPWIKI_MODEL_SERVICE_URL` /
  `ELITEA_INVENTORY_MODEL_SERVICE_URL` (required by the native runners):
  the model calls, and since #1359 U5 the artifact objects and toolkit
  invocations (`Transport::platform_channel`, `elitea-platform-rpc`).
  `llm_settings.api_base` only names the model route.
