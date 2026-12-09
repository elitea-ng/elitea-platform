# Wave 6A — Thinking Fidelity, Expanded Effort Levels (`adk-rust 2.3.0`), Live/F5 Parity & Persisted `State (N)` Writers

**Date:** 2026-12-09  
**Base (`origin/main`):** `2aa1eec59b`  
**Scope:** Cross-layer implementation spanning contracts (`conformance/llm-caller/contract.json`, `api/openapi/v2.yaml` + regenerated `api.gen.go` + regenerated Web Orval Zod/MSW files), Rust (`libs/rust/llm-wire`, `libs/rust/agent-runtime`, `libs/rust/model-client`, `services/elitea-worker-rust`), Go (`services/elitea-main`, `services/elitea-llm-gateway`), and Web (`apps/elitea-web`). Zero SQL schema migrations (`pipeline_state_v1.writers` extends existing JSON metadata within `MAX_PIPELINE_STATE_BYTES = 2048`).

---

## 1. Behavior Ported / Changed

| Area | Pre-Change Behavior | Wave 6A Behavior |
| --- | --- | --- |
| **Expanded Reasoning Effort Levels (`auto \| off \| minimal \| low \| medium \| high \| xhigh \| max`)** | Wire/OpenAPI/Go/Rust/Web accepted only `auto \| off \| low \| medium \| high` (plus `none -> off`), blocking `adk-rust 2.3.0` (`Anthropic Effort` `XHigh`/`Max`) and OpenAI Responses `minimal`/`xhigh`. | Canonical efforts expanded across `llm-wire` (`Thinking`/`Level`), `contract.json`, `agent-runtime`, `model-client` (incl. error message list), `elitea-worker-rust`, `elitea-main` (`v2.yaml` + regenerated `api.gen.go`, `reasoning_control.go`), `elitea-llm-gateway` (`reasoning_summary.go`), and `apps/elitea-web` (`agentLlmSettings.ts`, regenerated `agentDefinition.zod.ts` / `llmSettings.zod.ts` / `draftLlmSettings.zod.ts` / `predictLLMSettings.zod.ts`, `ReasoningSlider.tsx`, `ModelChip.tsx`, i18n). Provider wire mappings: **OpenAI** `off -> "none"`, `minimal..xhigh -> same`, `max -> "xhigh"`; **Anthropic adaptive** `minimal|low -> Low`, `medium -> Medium`, `high -> High`, `xhigh -> XHigh`, `max -> Max`; **Anthropic budget** strictly monotonically increasing (`1024..32768`), safely clamped below model max when `uses_model_maximum` applies and explicit `max_tokens` is unset; **OpenAI-compat budget** `minimal..high -> same`, `xhigh|max -> "high"`. |
| **OpenAI Responses API (`gpt-5*` / `gpt-6*`) Thinking Summaries, Temperature & Before/After Tool Calls** | When `reasoning_effort` was unset (`None`), Rust skipped `/llm/v1/responses` and left `temperature` attached beside implicit active reasoning; Gateway injected `ChatReasoning{Summary: "auto"}` even on `schemas.VLLM` `/chat/completions`; `llm-wire/src/responses.rs` ignored fallback completion frames and multi-part `output_item.done` could duplicate `summary_text.done`. | Reasoning-capable OpenAI models default to `/responses` + `reasoning.summary = "auto"` whenever reasoning is active (unset/`auto`/explicit effort — never `off`/`none` or `fixed_off`/`toggle`), omitting `temperature` beside active unset reasoning (`openai_compatible_facade.rs`); Gateway restricts `Params.Reasoning == nil` default injection strictly to `OpenAI`/`Azure` (`ResponsesRequest`), leaving `VLLM` `/chat/completions` untouched (`reasoning_summary.go`). `responses.rs` parses `response.reasoning_text.delta` and `ResponsesChunk::ReasoningDone` fallback events (`response.reasoning_summary_text.done`, `response.reasoning_text.done`, `response.output_item.done`), and `ResponsesStreamState::apply_reasoning_done` tracks `emitted_reasoning_parts` to deduplicate multi-part/mixed `done` fallbacks without dropping distinct second items or leaking into `Part::Text`. Proved across Step 1 + `ToolFollowUp` (`minimal..max` and `auto`). |
| **Live vs. F5 Empty `Thought for <1s` Suppression (`has_thinking: false` Parity)** | Settled non-pipeline `llm` actions left `hasThinking` `undefined` when `thinking` was empty, and `isEmptyTransition` / `transcriptRuns.ts` kept blank child steps (`"No reasoning text recorded."`) while naive `hasThinking === false` suppression risked hiding child pre-tool commentary (`content`). | `settlePrimaryLlmAction` / `applyThinkingStep` (`chatStreamTurnFrames.ts`, `chatStreamThinkingFrames.ts`) deterministically stamp `hasThinking: false` when a non-pipeline `llm` step settles with empty `thinking` and `action.hasThinking !== true`. `isNonThinkingStep` (`ApplicationAnswerThinkingTimeline.tsx`) checks `if (hasThink) return false;` ahead of `hasFollowingWork` and `hasThinking === false`, while `buildRunSteps` (`transcriptRuns.ts`) filters `hasThinking === false` only when `!hasText && !hasThink && !isError`, suppressing blank live `Thought for <1s` rows while preserving child pre-tool commentary (`"Checking MCP..."`), real reasoning, and failed/error rows. |
| **Persisted `State (N)` `writer:` Badges Across F5 Reload (+ Child Sub-Pipelines & 6-Tier Bounds)** | Graph state snapshots recorded `keys` and `internal_keys` only; F5 hydration omitted `writers` and saved child `childPipelineStates`; child hierarchy overlay (`overlay_event_hierarchy`) could push 6-tier `pipeline_state_v1` metadata past `2048B`; and Old Main `DisallowUnknownFields()` rejected new fields. | `compiler.rs` records last-writer `node_id` per updated non-omitted key in `__elitea_pipeline_state_writers_v1` via `StateWriterNode<N>` and `merge_or_clear_object`. `PipelineStateV1` (`pipeline_node_trace.rs`) and Go `currentAgentPipelineStateV1` (`agent_trace.go`) support validated `writers` (`<= 256`, `identity <= 128`, non-omitted keys). `PipelineStateV1::shrink_step()` trims `writers -> internal_keys -> keys` inside `build_event()` AND inside `events.rs::overlay_event_hierarchy` (`bound_overlaid_pipeline_state_metadata`) so BOTH `metadata` and `tool_meta.metadata` remain `<= 2048B` even after 6-tier child hierarchy overlay. Mixed-version `runtime.pipeline_state_writers.v1` capability (`capabilities.go`, `control/capabilities.go`, `protocol/capabilities.rs`, `session.rs`, `agent_preparation.rs`, `events.rs`, `events_pipeline_trace.rs`) gates `writers` emission cleanly against Old Main. `ApplicationNode::execute_pipeline` emits scoped child `PipelineStateEvent`, and Web (`pipelineStateView.ts`, `chatStreamPipelineFrames.ts` incl. root `writers`-only merge, `transcriptPipelineRuns.ts`, `transcriptRuns.ts`) hydrates root & child `writers` + `pipelineStateMeta` across live and F5 reload. |

---

## 2. Changed & Added Paths

- **Contracts, OpenAPI & Generated Clients**:
  - `conformance/llm-caller/contract.json` (`reasoning.efforts`, `thinking.settings`, `refused_settings`, `openai_compatible`, `conflicts`)
  - `services/elitea-main/api/openapi/v2.yaml` (`AgentDefinition.llm_settings.reasoning_effort` enum + reasoning effort docstrings)
  - `services/elitea-main/internal/api/generated/api.gen.go` *(regenerated via `oapi-codegen@v2.7.2`)*
  - `apps/elitea-web/src/shared/api/generated/model/{agentDefinition.zod.ts, draftLlmSettings.zod.ts, llmSettings.zod.ts, predictLLMSettings.zod.ts}` *(regenerated via `node scripts/check-generated-client.mjs --write`)*
- **Rust (`libs/rust/` & `services/elitea-worker-rust/`)**:
  - `libs/rust/llm-wire/src/{thinking.rs, responses.rs}`, `libs/rust/llm-wire/tests/contract.rs`
  - `libs/rust/agent-runtime/src/host.rs` (`ReasoningEffort::{Minimal, XHigh, Max}`)
  - `libs/rust/model-client/src/settings.rs` (error string & `the_execution_id_and_the_effort_are_read_and_checked`)
  - `services/elitea-worker-rust/src/protocol/capabilities.rs` (`CAP_PIPELINE_STATE_WRITERS_V1`)
  - `services/elitea-worker-rust/src/execution/agent_preparation.rs`, `src/agents/session.rs` (`pipeline_state_writers_v1` negotiation)
  - `services/elitea-worker-rust/src/agents/{assembly.rs, ordinary.rs, pipeline.rs, application_tools.rs}` (`ReasoningEffort` wiring)
  - `services/elitea-worker-rust/src/transport/{anthropic_facade.rs, anthropic_facade_tests.rs, openai_compatible_facade.rs, openai_compatible_facade_tests.rs}`
  - `services/elitea-worker-rust/src/agents/{events.rs, events_pipeline_trace.rs, events_tests.rs, pipeline_tests.rs}` (`bound_overlaid_pipeline_state_metadata`, capability gate, 6-tier & capability tests)
  - `services/elitea-worker-rust/src/agents/graph/{compiler.rs, pipeline_node_trace.rs, node_events.rs, application.rs}` (`StateWriterNode`, `PipelineStateV1::shrink_step`, `send_application_event_scoped`)
- **Go (`services/elitea-llm-gateway/` & `services/elitea-main/`)**:
  - `services/elitea-llm-gateway/internal/llmproxy/{reasoning_summary.go, reasoning_summary_test.go}`
  - `services/elitea-main/internal/domain/runtime/capabilities.go`, `internal/transport/runtimegrpc/control/{capabilities.go, capabilities_test.go}` (`CapabilityPipelineStateWritersV1`)
  - `services/elitea-main/internal/application/configurations/{reasoning_control.go, reasoning_control_test.go}`
  - `services/elitea-main/internal/api/v2/applications/reasoning_test.go`, `internal/api/v2/conversations/participant_settings_test.go`, `internal/api/v2/drafts/{drafts_test.go, stream_test.go}`, `internal/api/v2/predict/reasoning_test.go`
  - `services/elitea-main/internal/providerhost/material/{callback.go, callback_effort_test.go, reasoning_test.go}`
  - `services/elitea-main/internal/infra/db/repos/{agent_trace.go, agent_trace_test.go}`
- **Web (`apps/elitea-web/`)**:
  - `src/shared/api/{agentLlmSettings.ts, agentLlmSettings.test.ts}`, `src/shared/desktop/turnModel.ts`, `src/features/workspace/ui/{ModelChip.tsx, ModelChip.test.tsx}`, `src/widgets/llm-model-selector/ui/settings/ReasoningSlider.tsx`
  - `src/shared/i18n/en.json`, `src/entries/desktop/i18n/en.desktop.json`
  - `src/features/chat-messages/lib/{chatStreamThinkingFrames.ts, chatStreamTurnFrames.ts, pipelineStateView.ts, chatStreamPipelineFrames.ts, convertMessagesToChatHistory.types.ts, transcriptPipelineRuns.ts, transcriptRuns.ts, v4PipelineStateReload.test.ts}`
  - `src/features/chat-messages/ui/chat-box/{ApplicationAnswerThinkingTimeline.tsx, CalmTranscripts.test.tsx}`
- **Docs**:
  - `services/elitea-worker-rust/docs/source-mapping/w6a-thinking-effort-state-writers-20261209.md` *(added)*
  - `services/elitea-worker-rust/docs/source-mapping/README.md` (ledger bullet)

---

## 3. Observed Checks & Exact Counts (Run After Final Code Edit)

| Component / Gate | Command | Result |
| --- | --- | --- |
| **`llm-wire` fmt / clippy / tests** | `cargo fmt -p elitea-llm-wire -- --check && cargo clippy --locked --offline -p elitea-llm-wire --all-targets -- -D warnings && cargo test --locked --offline -p elitea-llm-wire` | Passed (`57 passed; 0 failed` unit + `9 passed; 0 failed` `contract.rs`, exit `0`) |
| **`agent-runtime` tests** | `cargo test --locked --offline -p elitea-agent-runtime` | Passed (`1976 passed; 0 failed; 1 ignored` unit + `2` `egress_unscoped` + `1` `memory_conformance` + `4` `untrusted_envelope_conformance`, exit `0`) |
| **`model-client` fmt / clippy / tests** | `cargo fmt -p elitea-model-client -- --check && cargo clippy --locked --offline -p elitea-model-client --all-targets -- -D warnings && cargo test --locked --offline -p elitea-model-client` | Passed (`47` unit + `3` `caller_contract` + `25` `llm_client` + `3` `trace_propagation` passed; `0 failed`, exit `0`) |
| **`elitea-worker-rust` fmt / clippy / targeted tests** | `cargo fmt --all -- --check && cargo clippy --locked --offline --lib --tests -- -D warnings` + targeted `cargo test --locked --offline --lib -- ...` (`openai_compatible_facade_tests`, `anthropic_facade_tests`, `protocol::capabilities`, `agents::assembly`, `agents::events_tests`, `agents::graph::`, `agents::pipeline_tests -- --test-threads=1`) | Passed (`65` + `35` + `9` + `57` + `71` + `886` + `291` = `1414 passed; 0 failed; 7 ignored`, exit `0`) |
| **Go Main race tests** | `go test -count=1 -race ./internal/application/configurations/... ./internal/api/v2/applications/... ./internal/api/v2/conversations/... ./internal/api/v2/drafts/... ./internal/api/v2/predict/... ./internal/providerhost/material/... ./internal/domain/runtime/... ./internal/transport/runtimegrpc/control/... ./internal/infra/db/repos/...` | Passed (`10` packages `ok`: `configurations` `3.740s`, `applications` `1.503s`, `conversations` `2.831s`, `drafts` `7.130s`, `predict` `2.316s`, `material` `1.813s`, `runtime` `1.912s`, `securitycontext` `1.247s`, `control` `1.848s`, `repos` `27.697s`, exit `0`) |
| **Go LLM Gateway race tests** | `GOWORK=off go test -count=1 -race ./...` | Passed (all `24` packages `ok`, exit `0`) |
| **Web (`apps/elitea-web`, `npm ci --no-audit --no-fund`, Node 24)** | `npm run typecheck`, `npm run lint -- --deny-warnings`, `node scripts/check-generated-client.mjs`, `check-budgets.mjs`, `check-layer-cycle.mjs`, `check-dead-code.mjs`, `i18n-backfill.mjs --check`, `check-testid-namespace.mjs`, `style-ratchet-base.mjs` + `npm run theme-gate -- --base <dir>`, `npx vitest run ...`, `npm run build:app`, `node scripts/ci/check-legacy-runtime-name.mjs` | Passed (`tsc` `0` errors; `oxlint` `0/0` across `7207` files; Orval `1468` files clean; budgets `8169` files; cycles `6556` modules/`29033` deps/`0` errors; dead-code `8292`/`1854` clean; i18n `5850` files/`8634` keys OK; testid `3619` OK; `theme-gate` `10/10` exact ratchet parity; Vitest `52/52` files `616 passed \| 2 expected fail`; `vite build` `30.40s`; legacy-runtime-name `25770` files clean; exit `0`) |

---

## 4. Performance, Durability, Resilience & Security Evidence (§1)

| Pillar | Enforced Mechanism & Evidence |
| --- | --- |
| **Performance** | `StateWriterNode` merges only `BTreeMap<String, String>` deltas of changed non-omitted keys per superstep; Web `pipelineStateView.ts` preserves lazy `pipelineStateMeta` (`traceStepId`/`traceMessageGroupId`) on persisted `childPipelineStates` without eager trace fetches; `settlePrimaryLlmAction` clears blank steps in-place. |
| **Durability** | `PipelineStateV1.writers` persists within existing `currentAgentPipelineTrace` (`<= 2048` bytes wrapped) alongside `keys` and `internal_keys`; child saved pipelines emit scoped `PipelineStateEvent` via `send_application_event_scoped`; Web `persistedPipelineFields` + `buildTranscriptRuns` hydrate both root and child `writers` deterministically across F5 reloads. |
| **Resilience** | `PipelineStateV1::shrink_step()` trims `writers -> internal_keys -> keys` inside BOTH `build_event()` and `overlay_event_hierarchy()` (`bound_overlaid_pipeline_state_metadata`) so 6-tier child hierarchy overlay never exceeds `2048B` on either `metadata` or `tool_meta.metadata`; `runtime.pipeline_state_writers.v1` prevents `Old Main + New Worker` `DisallowUnknownFields()` rejections; `ResponsesStreamState::apply_reasoning_done` tracks `emitted_reasoning_parts` against contiguous part concatenations to stop multi-part duplication. |
| **Security (§3a / `rules/security.md`)** | Go `decodeCurrentAgentPipelineStateV1` enforces `DisallowUnknownFields()`, `<= 2048B`, `len(writers) in 1..=256`, `codeTraceIdentity(k/v, 128)`, and `!isOmittedPipelineStateKey(k)`; Rust/Go/Web refuse invalid effort strings (`"extreme"`, `"ultra"`, `"OFF"`) at every boundary; active unset reasoning omits `temperature` on OpenAI Responses; `VLLM` `/chat/completions` does not receive unsolicited `ChatReasoning{Summary: "auto"}`; no raw tokens, secrets, or local host paths in tracked files. |

---

## 5. Recovery Guarantee Matrix (§2)

| Component × Phase | Class | Enforcing Code | Proving Test |
| --- | --- | --- | --- |
| **Responses API Thinking Separation, Temperature Exclusion & Multi-Part Deduplication** | **I — Idempotent / strict part isolation** | `llm-wire/src/responses.rs`, `openai_compatible_facade.rs` (`apply_reasoning_done`, `should_use_responses_api`, `insert_responses_generation_options`), `reasoning_summary.go` | `parses_reasoning_text_delta_and_done_fallbacks`, `gpt5_unset_effort_routes_to_responses_with_summary_auto_and_dedups_fallbacks`, `gpt5_unset_effort_omits_temperature_while_explicit_none_keeps_it`, `gpt5_responses_deduplicates_multipart_summary_done_and_output_item_done`, `gpt5_responses_thinking_before_and_after_tool_calls_across_levels_and_auto`, Gateway `reasoning_summary_test.go` |
| **Graph `State (N)` Last-Writer Attribution, 6-Tier Overlay Headroom (`<= 2048B`) & Mixed-Version Capability** | **R — Resume (reload-durable)** | `compiler.rs` (`StateWriterNode`), `pipeline_node_trace.rs` (`PipelineStateV1.writers`, `shrink_step`), `events.rs` (`bound_overlaid_pipeline_state_metadata`), `events_pipeline_trace.rs`, `capabilities.go`, `protocol/capabilities.rs`, `agent_trace.go` | `pipeline_state_writers_are_validated_and_trimmed_before_keys`, `pipeline_execution_records_last_writer_node_id_in_pipeline_state_v1`, `pipeline_state_writers_v1_disabled_omits_writers_while_keeping_keys`, `six_tier_child_pipeline_state_with_many_keys_and_writers_stays_under_2048b_after_overlay`, `TestClaimCommand` (`capabilities_test.go`), `TestWave5BPipelineAndFanoutTraceContracts` |
| **Web Live vs. F5 Empty `Thought for <1s` Suppression, Child Commentary Preservation & Root/Child `writers` Hydration** | **R — Resume** | `chatStreamTurnFrames.ts`, `chatStreamThinkingFrames.ts`, `ApplicationAnswerThinkingTimeline.tsx`, `pipelineStateView.ts`, `chatStreamPipelineFrames.ts`, `transcriptPipelineRuns.ts`, `transcriptRuns.ts` | `v4PipelineStateReload.test.ts`, `CalmTranscripts.test.tsx`, `agentLlmSettings.test.ts`, `ModelChip.test.tsx` |

---

## 6. Honest Notes & Follow-ups

1. **`govulncheck`**: Not installed in this environment; skipped.
2. **Python configuration contract scripts (`check_configuration_validation_contract.py` / `generate_configuration_validation_fixtures.py --check`)**: Blocked locally because system Python lacks `google.protobuf` and the external shared virtualenv has protobuf runtime `6.33.6` vs. gencode `7.35.1` (`VersionError`); `llm-wire` `tests/contract.rs` (`9/9`) and Go `internal/application/configurations/...` verify the same effort/conflict contracts directly.
3. **Unfiltered `elitea-worker-rust --lib`**: `transport::input_content::content_grpc_tests` (5 tests) have pre-existing `rustls` `CryptoProvider` initialization panics when run unfiltered without process TLS setup, and `artifact_tests::a_pptx_direct_node_reads_a_deck_through_the_office_host` is concurrency-sensitive under parallel `--lib` runs (`--test-threads=1` passes); all targeted suites above (`1414` tests) pass cleanly.
4. **Live Stack & Browser E2E Rehearsal**: Deferred to Wave 6 combined coordinator verification (`npm ci --no-audit --no-fund` was used to populate `apps/elitea-web/node_modules`).
