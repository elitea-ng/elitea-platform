# Orchestrator & Ephemeral Sub-Agent Runtime Parity (`Wave 4B`, 2026-12-07)

Closes four backend/runtime gaps for unpinned Orchestrator and ephemeral sub-agent parity in `elitea-platform` with zero UI layout edits.

## 1. Business Behavior & Intentional Exclusions

### Preserved / Ported Behavior

1. **Direct default-on core tools for Orchestrator & ephemeral sub-agents (no `+ -> Modules` toggle required):**
   - Unpinned Orchestrator turns (`request.orchestrator_config().is_some()`) bind `ask_user` (strictly interactive turns only), `run_code` (when the sandbox authority is configured), and the full skills runtime (`list_skills`, `load_skill`, `read_skill_file`, `run_skill_script`) without requiring explicit module toggles in `+ -> Modules`.
   - Since #4109 the conversation's module list decides `ask_user` and `run_code`: a core tool that the list does not name arrives in `OrchestratorConfigV1.core_tools_off` and is not bound, so no sub-agent inherits it. The default above stays for a conversation that has no module list, and for a command from a Main that does not send the field.
   - Go Main resolves project-visible non-retired skills onto orchestrator starts (`CurrentApplicationStartService.resolveOrchestratorProjectSkills`, bounded at `currentOrchestratorMaxSkills = 64` items and `currentOrchestratorMaxSkillBytes = 512 KiB` total instructions in `project_skills.go`) even when no `Modules` skill pick was toggled.
   - Opt-in capabilities (`planner`, `image_generation`, `swarm`, unified `elitea_core`/`elitea_builder`, external MCP servers/toolkits) remain strictly gated behind explicit module toggles and configured bindings.
   - Ephemeral sub-agents spawned by Orchestrator (`SubAgentGrant::with_default_core_tools(interactive)`) inherit bounded monotonic core-tool access (`run_code`, full skills package under `UntrustedSkillScriptGate`, and `ask_user` when `interactive == true`), failing closed on `ask_user` when unattended/non-interactive (`deny_ask_user = true`), while explicitly withholding `planner` (`WITHHELD_TOOLSETS`) even if enabled on the parent Orchestrator (leaving Orchestrator planning opt-in pending a dedicated planning UX/prompt polish PR). `spawn_agent` schema (`tools.rs`) and Orchestrator prompt (`orchestrator.rs`) document omitting `max_steps` unless a tighter bound is explicitly needed (runtime default `30` steps). Child `ask_user` / HITL pauses bubble via `ask_user_member_card` (`SUBAGENT_RETAINED_PAUSE_KEY`) with cross-turn direct resume in `WorkerSubAgents::resume_paused`. `ChildIdentity.brief` captures a bounded (`<= 600` chars), control-stripped preview of the delegated `task` in `tools.rs`, emitted redacted on `subagent_v1` `started` (`SubAgentLane::started`) and folded onto `subAgentLane.Brief` in Go `subagent_lane_projection.go` for Transcript Viewer `Task brief` persistence.
2. **Saved-agent dynamic `launch_capability` grant normalization & refusal naming:**
   - Go `internaltoolgrpc` normalizes SQL `NULL` / `"null"` JSON payloads (`nonNullJSONBytes`) for `DescribeCapabilityResponseV1.SpecJson` and `AdmitDelegatedLaunchResponseV1.{FrozenApplicationJson, GrantJson}`.
   - Rust `parse_and_verify_admitted_grants` treats empty or ASCII-trimmed `b"null"` payloads as no explicit edges while continuing to fail closed on malformed JSON, non-array payloads, digest mismatches, or state violations.
   - Refused or failed `launch_capability` turns (`!admission.admitted`, `check_launch_delegation` errors, and `materialize_and_run_capability` errors in `orchestrator.rs`) preserve `admission.name` when non-empty (`launch_capability '<name>' failed: ...` or `"name": admission.name`), and `agent_trace.go` `launchCapabilityPathNameFromOutput` falls back to `parsed["name"]` / `parsed["entity_name"]` so refused launches display the resolved entity name instead of `agent #N`.
3. **Cross-provider intermediate thinking summaries:**
   - Added `/llm/v1/responses` gRPC streaming (`ModelService.Responses` in `model.proto`, `elitea-model-rpc`, `modelgrpc`, `elitea-llm-wire::responses`, and `openai_compatible_facade`) for OpenAI GPT-5.x / o-series tool-calling turns, sending `reasoning: { effort, summary: "auto" }` while skipping `Part::Thinking` from prior history turns so context remains lean.
   - Added `internal/llmproxy/reasoning_summary.go` defaults in Gateway so:
     - OpenAI Responses-capable reasoning models (`gpt-5*`, `o1*`, `o3*`, `o4*`) automatically normalize `Summary = "auto"` (and upgrade tool-capable chat reasoning turns to Responses where supported),
     - Gemini `fixed_on` thinking models (`gemini-2.5-pro`, `gemini-3-pro`, etc.) enable `IncludeThoughts = true` even when Worker omits explicit reasoning fields,
     - Adaptive Claude models (including `claude-opus-4-6`) default to summarized thinking display (`Display = "summarized"` in Gateway and `anthropic_adaptive` `"opus-4-6"` in `elitea-llm-wire::thinking`).
4. **Descriptive, redacted backend tool errors for `View Details`:**
   - Rust `AgentEventProjector` (`events.rs`) preserves descriptive, redacted error text and sanitized JSON payloads in `tool_output` / `error` (and step records) rather than collapsing failures to bare `"error"` or `null`, with linear-time surgical redaction of PEM blocks, DSN URIs, token prefixes, Bearer/Basic credentials, key=value secrets, internal/RFC1918/single-label URLs (while keeping public documentation URLs), SQL statements, and stack-trace lines.
   - Go `agent_trace.go` mirrors this sanitization on write and read paths (`sanitizeToolErrorText`, `sanitizeToolErrorJSONValue`, `sanitizeToolErrorOutputPointer`, `extractToolErrorSummary`), while explicitly keeping `tool_output == nil` for signed `Code` lifecycle traces (`currentAgentCodeTraceKey`).

### Deliberately Not Ported

- Legacy Python worker unbounded exception strings, stack traces, raw DSNs, or ambient internal service URLs in persisted `tool_output` are never ported; all error details pass server-side redaction.
- Auto-approving child HITL pauses or allowing unattended `ask_user` execution is never ported; unattended/non-interactive ephemeral children withhold `ask_user` and fail closed on pause requests.
- Re-sending prior turns' `Part::Thinking` blocks into subsequent OpenAI Responses API requests is omitted to prevent multi-turn reasoning-token bloat.

## 2. Changed Paths

### Protobuf & Shared Rust Crates (`libs/proto`, `libs/rust`)

- [model.proto](../../../libs/proto/elitea/llm/v1/model.proto) (+ generated [model.pb.go](../../../libs/proto/gen/go/elitea/llm/v1/model.pb.go), [model_grpc.pb.go](../../../libs/proto/gen/go/elitea/llm/v1/model_grpc.pb.go))
- [lib.rs](../../../libs/rust/llm-wire/src/lib.rs), [route.rs](../../../libs/rust/llm-wire/src/route.rs), [responses.rs](../../../libs/rust/llm-wire/src/responses.rs), [thinking.rs](../../../libs/rust/llm-wire/src/thinking.rs)
- [lib.rs](../../../libs/rust/model-rpc/src/lib.rs), [testing.rs](../../../libs/rust/model-rpc/src/testing.rs)
- [instruction_authority.rs](../../../libs/rust/agent-runtime/src/instruction_authority.rs), [instruction_authority_tests.rs](../../../libs/rust/agent-runtime/src/instruction_authority_tests.rs)
- [tool_envelope.rs](../../../libs/rust/agent-runtime/src/tool_envelope.rs), [tool_envelope_tests.rs](../../../libs/rust/agent-runtime/src/tool_envelope_tests.rs)
- [mod.rs](../../../libs/rust/agent-runtime/src/subagents/mod.rs), [child.rs](../../../libs/rust/agent-runtime/src/subagents/child.rs), [tools.rs](../../../libs/rust/agent-runtime/src/subagents/tools.rs), [tests.rs](../../../libs/rust/agent-runtime/src/subagents/tests.rs), [depth_model_tests.rs](../../../libs/rust/agent-runtime/src/subagents/depth_model_tests.rs)

### Go Main (`services/elitea-main`) & Gateway (`services/elitea-llm-gateway`)

- [adhoc.go](../../../services/elitea-main/internal/application/agentexecution/adhoc.go), [project_skills.go](../../../services/elitea-main/internal/application/agentexecution/project_skills.go), [orchestrator_test.go](../../../services/elitea-main/internal/application/agentexecution/orchestrator_test.go)
- [project_skills.go](../../../services/elitea-main/internal/infra/db/repos/project_skills.go), [agent_trace.go](../../../services/elitea-main/internal/infra/db/repos/agent_trace.go), [agent_trace_test.go](../../../services/elitea-main/internal/infra/db/repos/agent_trace_test.go), [subagent_lane_projection.go](../../../services/elitea-main/internal/infra/db/repos/subagent_lane_projection.go), [subagent_lane_projection_test.go](../../../services/elitea-main/internal/infra/db/repos/subagent_lane_projection_test.go)
- [server.go](../../../services/elitea-main/internal/transport/internaltoolgrpc/server.go), [server_test.go](../../../services/elitea-main/internal/transport/internaltoolgrpc/server_test.go)
- [server.go](../../../services/elitea-main/internal/transport/modelgrpc/server.go), [server_test.go](../../../services/elitea-main/internal/transport/modelgrpc/server_test.go)
- [handler.go](../../../services/elitea-llm-gateway/internal/llmproxy/handler.go), [reasoning_summary.go](../../../services/elitea-llm-gateway/internal/llmproxy/reasoning_summary.go), [reasoning_summary_test.go](../../../services/elitea-llm-gateway/internal/llmproxy/reasoning_summary_test.go)

### Rust Worker (`services/elitea-worker-rust`)

- [internal_tools.rs](../../src/agents/internal_tools.rs), [ordinary.rs](../../src/agents/ordinary.rs), [ordinary_tests.rs](../../src/agents/ordinary_tests.rs)
- [skills_runtime.rs](../../src/agents/skills_runtime.rs), [skills_runtime_tests.rs](../../src/agents/skills_runtime_tests.rs)
- [orchestrator.rs](../../src/agents/orchestrator.rs), [orchestrator_tests.rs](../../src/agents/orchestrator_tests.rs)
- [subagents.rs](../../src/agents/subagents.rs), [subagent_lane.rs](../../src/agents/subagent_lane.rs), [subagent_lane_tests.rs](../../src/agents/subagent_lane_tests.rs), [direct_hitl.rs](../../src/agents/direct_hitl.rs), [session.rs](../../src/agents/session.rs), [client_frames_tests.rs](../../src/agents/client_frames_tests.rs), [propose_agent_tool_tests.rs](../../src/agents/propose_agent_tool_tests.rs)
- [events.rs](../../src/agents/events.rs), [events_tests.rs](../../src/agents/events_tests.rs), [ephemeral_agents.rs](../../src/protocol/ephemeral_agents.rs), [output_grpc.rs](../../src/transport/output_grpc.rs)
- [openai_compatible_facade.rs](../../src/transport/openai_compatible_facade.rs), [openai_compatible_facade_tests.rs](../../src/transport/openai_compatible_facade_tests.rs), [anthropic_facade_tests.rs](../../src/transport/anthropic_facade_tests.rs)

## 3. Verification Counts & Skips

All commands executed after final code edits:

| Check | Scope | Result | Notes / Skips |
|---|---|---|---|
| `libs/rust` unit tests | `cargo test --offline --locked -p elitea-llm-wire -p elitea-model-rpc -p elitea-agent-runtime --lib` | **2030 passed, 0 failed, 1 ignored** (`1969+56+5`) | 1 pre-existing ignored in `elitea-agent-runtime` |
| `libs/rust` fmt + clippy | `cargo fmt --all -- --check` + `cargo clippy --offline --locked -p elitea-llm-wire -p elitea-model-rpc -p elitea-agent-runtime --lib --tests -- -D warnings` | **PASS** (`0` warnings) | — |
| `services/elitea-worker-rust` `agents::` unit suite | `cargo test --offline --locked --lib agents:: -- --test-threads=1` | **2099 passed, 0 failed, 8 ignored** (`28.53s`) | Includes `ephemeral_subagent_resume_preserves_child_toolset_scope_and_withholds_parent_writes` & `failed_tool_error_redacts_bare_jwt_and_json_keyed_secrets`; `--test-threads=1` avoids pre-existing tracing subscriber race in `data_analysis_is_logged_as_skipped_only_where_it_is_omitted` |
| `services/elitea-worker-rust` transport & protocol unit suites | `transport::openai_compatible_facade_tests` (`60`), `transport::anthropic_facade_tests` (`34`), `transport::output_grpc` (`44`), `protocol::ephemeral_agents` (`5`) | **143 passed, 0 failed** (`0.46s`/`0.37s`/`0.30s`/`0.00s`) | Full `transport::` filter hits 5 pre-existing `content_grpc_tests` rustls `CryptoProvider` initialization failures (`333 passed, 5 failed`); all touched transport suites pass |
| `services/elitea-worker-rust` fmt + clippy | `cargo fmt --all -- --check` + `cargo clippy --offline --locked --lib --tests -- -D warnings` | **PASS** (`0` crate warnings) | Pre-existing 2 vendored `sqlx-postgres` warnings |
| `cargo deny` advisories | `cargo deny --offline --all-features check advisories` in both `services/elitea-worker-rust` & `libs/rust` | **PASS (`advisories ok`)** | Pre-existing yanked `pin-project-lite` warning in lockfile |
| Go Main `gofmt`, `go vet`, & `go test -race -count=1` | `./internal/infra/db/repos/...`, `./internal/application/agentexecution/...`, `./internal/transport/internaltoolgrpc/...`, `./internal/transport/modelgrpc/...` | **PASS** (`32.259s`/`16.469s`/`1.697s`/`3.038s`) | Live PostgreSQL integration suites skipped (no local PostgreSQL on `:5432`) |
| Go Main `govulncheck` | `./internal/infra/db/repos/...`, `./internal/application/agentexecution/...`, `./internal/transport/internaltoolgrpc/...`, `./internal/transport/modelgrpc/...` | **PASS** (`0` affected vulnerabilities) | 1 uncalled module vuln |
| Gateway `GOWORK=off` `go vet` & `go test -race -count=1` | `./internal/llmproxy/...` | **PASS** (`52.046s`) | Gateway `govulncheck` fails toolchain load (`govulncheck@v1.1.4` built with `go1.26` vs Go `1.27` target) |
| Legacy runtime name check & secret scan | `node scripts/ci/check-legacy-runtime-name.mjs` & diff scan on `HEAD` | **PASS** (`25555 tracked files clean`, `0` secrets) | — |
| Disposable real-model stack / browser check | Full UI + Worker + Postgres rehearsal | **Deferred** | Pure-backend/runtime slice |

## 4. Performance / Durability / Resilience / Security

| Pillar | Mechanism (`path:line`) | Proving Test | Measured Result |
|---|---|---|---|
| **Performance** | Linear-time (`O(N)`) SQL/error/JWT redaction (`events.rs`: `match_jwt_end`, `redact_bearer_and_kv`, `redact_sql_statements`); stripped prior `Part::Thinking` in `openai_compatible_facade.rs`; bounded orchestrator skill snapshot cap (`currentOrchestratorMaxSkills = 64`, `512 KiB`) in `project_skills.go` + pre-`LIMIT` SQL filtering of both `disable-model-invocation` and `disable_model_invocation` keys (`listProjectSkillsSQL`) | `events_tests::large_tool_errors_keep_complete_output_and_error_status`, `TestListProjectSkillsSQLFiltersBothDisableModelInvocationKeysBeforeLimit`, `gpt5_tool_turn_uses_responses_endpoint_and_emits_reasoning_summary_without_history_bloat` | Large tool-error suite completes cleanly; SQL `LIMIT $1` filters both frontmatter invocation-disable forms before bounding; historical thinking bytes absent from outgoing `/llm/v1/responses` JSON |
| **Durability** | Child `ask_user` confirmation snapshot persisted in root confirmation `provider_metadata` (`SUBAGENT_RETAINED_PAUSE_KEY` at `session.rs:1157`, including `depth`, `isolated`, `requested_tools`, `ancestor_tools`, `remaining_steps`, `remaining_input_tokens`) and re-hydrated on resume via `Runner::with_unanswered_tool_calls_kept(true)` in `subagents.rs`; non-null JSON grant persistence normalization in `internaltoolgrpc/server.go` | `ordinary_tests::internal_tools_graph::ephemeral_subagent_ask_user_pauses_and_resumes_in_interactive_mode`, `ordinary_tests::internal_tools_graph::ephemeral_subagent_resume_preserves_child_toolset_scope_and_withholds_parent_writes`, `orchestrator_tests::b3_grant_json_verification_fails_closed_on_malformed_or_digest_mismatch` | Child `ask_user` pauses parent cleanly, preserves `ChildToolset` / `BudgetedLlm` / step budget across serialized session reload into `WorkerSubAgents::resume_paused`, and delivers child result to parent `wait_agent` |
| **Resilience** | Fail-closed grant JSON validation (`parse_and_verify_admitted_grants` at `orchestrator.rs`); bounded SSE `parse_responses_event` (`responses.rs`); `BudgetedLlm` + `Counters` & `remaining_steps.max(1)` continuity across single/multi-pause child resume (`subagents.rs`); bounded `tool_output` summary (`512` B cap) preserving Code trace invariants (`agent_trace.go`) | `llm-wire::responses::tests::parses_reasoning_summary_text_and_function_calls`, `agent_code_trace_test.go::TestCodeTracePhaseMetadataMatchesSignedFrameForAllLanguages`, `internaltoolgrpc::TestAdmitDelegatedLaunchNormalizesNullJSONPayloads` | Malformed/non-array/digest-mismatched grant payloads fail closed; oversized SSE items/calls fail closed; Code lifecycle trace rows retain `toolOutput == nil` |
| **Security** | Monotonic non-widening `SubAgentGrant::with_default_core_tools(interactive)` (`tool_envelope.rs`) denying `ask_user` when unattended (`!interactive`); `WITHHELD_TOOLSETS` (including `elitea_subagents` and `planner`) + `UnblockedToolsetName` + `ChildToolset` re-applied on HITL resume (`subagents.rs`); multi-layer secret/JWT/JSON-key/DSN/internal-URL/SQL/stack redaction in `events.rs` & `agent_trace.go` | `ordinary_tests::internal_tools_graph::ephemeral_subagent_ask_user_is_withheld_in_unattended_mode`, `ordinary_tests::internal_tools_graph::ephemeral_subagent_withholds_planner_even_when_parent_enables_it`, `ordinary_tests::internal_tools_graph::ephemeral_subagent_resume_preserves_child_toolset_scope_and_withholds_parent_writes`, `events_tests::failed_tool_error_redacts_bare_jwt_and_json_keyed_secrets`, `agent_trace_test.go::TestCurrentAgentToolErrorRedactsBareJWTAndJSONKeyedSecrets` | Unattended children never receive `ask_user`; ephemeral subagents withhold `planner` even when enabled on the parent; resumed children never see parent writes, tools outside `profile.tools`, or `spawn_agent`/`exit_plan_mode`; bare JWTs and JSON-keyed secrets (`api_key`, `token`, `Authorization`, `access_token`, `refresh_token`) never leak into `tool_output` or `error` |

### §3a Security Checklist Applicability

- **Route/RPC authz (`AdmitDelegatedLaunch`, `ModelService.Responses`):** Existing mTLS / caller identity / grant digest checks preserved (`TestAdmitDelegatedLaunchNormalizesNullJSONPayloads`, `TestModelServiceResponsesStreamsSSE`).
- **Forged identity & egress:** No new unauthenticated ingress or outbound URL client added; internal/private URLs in tool error descriptions are scrubbed by `is_internal_authority` (`events.rs:7770`) and `isInternalToolErrorURL` (`agent_trace.go`).
- **Parser & stream amplification:** `parse_responses_event` enforces `max_calls` and `max_usage_count`; `parse_and_verify_admitted_grants` uses bounded deserialization.
- **Injection / XSS / secrets:** `tool_output` / `error` redaction removes SQL statements, PEM keys, DSNs, Bearer headers, token prefixes, and tracebacks before persistence or event emission.

## 5. Recovery Guarantees (§2 Matrix)

| Component × Phase | Guarantee | Enforcing Code | Proving Evidence |
|---|---|---|---|
| **Worker × Ephemeral sub-agent `ask_user` pause & resume** | **R — Resume** | `session.rs:1144` (`build_subagent_pause_events`), `subagents.rs:545` (`resume_paused`), `subagents.rs:688` (`.with_unanswered_tool_calls_kept(true)`) | `ordinary_tests::internal_tools_graph::ephemeral_subagent_ask_user_pauses_and_resumes_in_interactive_mode` |
| **Worker × Unattended ephemeral sub-agent `ask_user` attempt** | **F — Typed failure** | `tool_envelope.rs:314` (`with_default_core_tools(false)`), `subagents.rs:481` (`on_pause` -> `"ask_user_unattended"`) | `ordinary_tests::internal_tools_graph::ephemeral_subagent_ask_user_is_withheld_in_unattended_mode` |
| **Worker / Main × Saved-agent dynamic `launch_capability` grant parse** | **I / F** | `internaltoolgrpc/server.go:901` (`nonNullJSONBytes`), `orchestrator.rs:1074` (`parse_and_verify_admitted_grants`) | `TestAdmitDelegatedLaunchNormalizesNullJSONPayloads`, `b3_grant_json_verification_fails_closed_on_malformed_or_digest_mismatch` |
| **Worker / Main / Gateway × `/llm/v1/responses` & thinking summaries** | **I — Idempotent retry / clean history** | `openai_compatible_facade.rs:865`, `2271`, `llm-wire/src/responses.rs:118`, `gateway/reasoning_summary.go:72,105` | `gpt5_tool_turn_uses_responses_endpoint_and_emits_reasoning_summary_without_history_bloat`, `TestModelServiceResponsesStreamsSSE`, `internal/llmproxy` `-race` suite |
| **Worker / Main × Tool failure `tool_output` & trace projection** | **R — Preserved redacted evidence** | `events.rs:8138`, `agent_trace.go:767,2260` | `failed_tool_events_preserve_redacted_descriptive_output`, `TestCurrentAgentToolErrorPreservesRedactedDescription` |

## 6. Fixtures Statement

All automated proofs in this change used deterministic in-process fixtures: mock HTTP/SSE responses (`TestModelGatewayOutcome`, `httptest.Server`), in-memory gRPC `modelgrpc` / `internaltoolgrpc` / `RuntimeContextFixture` harnesses, `InMemorySessionService`, and unit-level `agent_trace` row fixtures. Live PostgreSQL (`:5432`) and full disposable Docker/browser acceptance were not executed in this turn.

## 7. Follow-Ups

1. Run live disposable-stack + Chrome Playwright acceptance verifying unpinned Orchestrator default tools (`ask_user`, `planner`, `run_code`, skills), ephemeral child `ask_user` card resume across browser reload, GPT-5.x / Gemini / Opus 4.6 intermediate `Thought for <time>` bursts, and `View Details` error pane rendering.
2. Run Go `internal/api/v2/mcp/... -run Postgres` and Rust `ELITEA_TEST_DATABASE_URL` Postgres suites in an environment with PostgreSQL running, and run `govulncheck` on `services/elitea-llm-gateway` with a Go `1.27`-capable `govulncheck` binary.
3. Add a seeded migration row for `(^|[/.])gpt-6` in `elitea_runtime.model_reasoning_defaults` (verified live in `w4verify` Postgres during rehearsal) as a scoped migration follow-up; note that `global.anthropic.claude-sonnet-5-5` upstream returned `0` thinking blocks across raw wire probes (`/messages` and `/chat/completions`) during 2026-12-08 gateway probing, whereas `global.anthropic.claude-haiku-5-5`, `global.openai.gpt-6-luna`, and `gpt-5.4` emitted reasoning traces cleanly.

---

## 8. Addendum — Wave 4 Live Rehearsal Fixes & Verification (2026-12-08)

### Changes Applied (`c7a33d1a8`)
- `services/elitea-worker-rust/src/transport/{openai_compatible_facade.rs, openai_compatible_facade_tests.rs}`: Added `strip_provider_namespace` (for dot-separated prefixes such as `global.openai.gpt-6-luna`), `gpt-6` (excluding `gpt-6-chat`) Responses API detection, removed `!request.tools.is_empty()` gate in `should_use_responses_api` when reasoning is active, and wired `invocation.preamble` via `leading_system_text` into `encode_responses_request_body`. Updated `o_series_role_and_configuration_boundaries_are_explicit` to `reasoning_effort = None` and added `gpt6_dot_prefixed_and_toolless_turns_route_to_responses_with_summary_and_preamble`.
- `services/elitea-worker-rust/src/agents/{events.rs, events_tests.rs}`: Restricted `without_runner_restatement` block counting to `Part::Text | Part::Thinking` so terminal events carrying restated text alongside `FunctionCall` parts are suppressed (`runner_restated_text_beside_function_call_is_not_doubled`).
- `services/elitea-llm-gateway/internal/llmproxy/{reasoning_summary.go, reasoning_summary_test.go}`: Added `schemas.VLLM`, `stripProviderNamespace`, and `gpt-6` (excluding `gpt-6-chat`) summary injection while keeping request-type rewrite scoped to `OpenAI`/`Azure`; added `TestThinkingSummaryDefaults_VLLMGPT5AndDotPrefixedGPT6`.
- `services/elitea-main/internal/application/agentexecution/{summary_model.go, summary_model_test.go}`: Added `fallbackLowTierSummaryModel` with `MaxOutputTokens` clamping on fallback and fail-closed `UnsupportedStartRefused(RefusalModelUnavailable)` when the catalogue has no summary candidate.

### Verification (After Final Edit)
- Unit tests: `cargo +1.99.1 test --offline --locked --lib transport::openai_compatible_facade` (**61/61 passed**), `cargo +1.99.1 test --offline --locked --lib agents::events_tests` (**62/62 passed**), `cargo +1.99.1 fmt` clean; `GOWORK=off go test -race ./internal/llmproxy/...` (**PASS**); `go test -race ./internal/application/agentexecution/...` (**PASS**).
- Combined stack images (`elitea-worker-rust:w4-verify` `sha256:7062e440...` binary-check `gpt-6-chat`: `1`, `elitea-llm-gateway:w4-verify` `sha256:bbf28d98...` binary-check `gpt-6-chat`: `1`, `elitea-main:w4-verify` `sha256:3b65792d...` binary-check `fallback_project_id`: `1`) + live `w4verify` verification:
  - Gateway logs confirmed `"Forwarding responses request to provider"` for both `gpt-5.4` and `global.openai.gpt-6-luna`.
  - Postgres `p_1.chat_message_trace_step` recorded persisted thinking traces on `global.openai.gpt-6-luna` (`/app/chat/15`, `472` chars), `global.anthropic.claude-haiku-5-5` (`/app/chat/16`, `189` chars), and multi-step `gpt-5.4` turns (`/app/chat/24`, `533/429/966/461` chars; child agent `w3a-saved-analyst` in `/app/chat/27`, `491` chars), with zero doubled text on reload.

