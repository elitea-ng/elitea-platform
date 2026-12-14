# Wave 6A — Thinking Fidelity, Expanded Effort Levels (`adk-rust 2.3.0`), Live/F5 Parity & Persisted `State (N)` Writers

**Date:** 2026-12-09 (rebased & browser evidence recorded 2026-12-13)  
**Base (`origin/main`):** `1ec96cb4933bc7e5a283ace085ccd4104c9fd641`  
**Scope:** Cross-layer implementation spanning contracts (`conformance/llm-caller/contract.json`, `api/openapi/v2.yaml` + regenerated `api.gen.go` + regenerated Web Orval Zod/MSW files + regenerated Mobile `elitea.gen.ts`), Rust (`libs/rust/llm-wire`, `libs/rust/agent-runtime`, `libs/rust/model-client`, `services/elitea-worker-rust`), Go (`services/elitea-main`, `services/elitea-llm-gateway`), and Web (`apps/elitea-web`). Zero SQL schema migrations (`pipeline_state_v1.writers` extends existing JSON metadata within `MAX_PIPELINE_STATE_BYTES = 2048`).

---

## 1. Behavior Ported / Changed

| Area | Pre-Change Behavior | Wave 6A Behavior |
| --- | --- | --- |
| **Expanded Reasoning Effort Levels (`auto \| off \| low \| medium \| high \| xhigh \| max`)** | Wire/OpenAPI/Go/Rust/Web accepted only `auto \| off \| low \| medium \| high` (plus `none -> off`), blocking `adk-rust 2.3.0` (`Anthropic Effort` `XHigh`/`Max`) and OpenAI Responses `xhigh`. | Canonical efforts expanded across `llm-wire` (`Thinking`/`Level`), `contract.json`, `agent-runtime`, `model-client` (incl. error message list), `elitea-worker-rust`, `elitea-main` (`v2.yaml` + regenerated `api.gen.go`, `reasoning_control.go`), `elitea-llm-gateway` (`reasoning_summary.go`), and `apps/elitea-web` (`agentLlmSettings.ts`, regenerated `agentDefinition.zod.ts` / `llmSettings.zod.ts` / `draftLlmSettings.zod.ts` / `predictLLMSettings.zod.ts`, `ReasoningSlider.tsx`, `ModelChip.tsx`, i18n). Provider wire mappings: **OpenAI** `off -> "none"`, `low..xhigh -> same`, `max -> "xhigh"`; **Anthropic adaptive** `low -> Low`, `medium -> Medium`, `high -> High`, `xhigh -> XHigh`, `max -> Max`; **Anthropic budget** strictly monotonically increasing (`1024..32768`), safely clamped below model max when `uses_model_maximum` applies and explicit `max_tokens` is unset; **OpenAI-compat budget** `low..high -> same`, `xhigh|max -> "high"`. |
| **OpenAI Responses API (`gpt-5*` / `gpt-6*`) Thinking Summaries, Temperature & Before/After Tool Calls** | When `reasoning_effort` was unset (`None`), Rust skipped `/llm/v1/responses` and left `temperature` attached beside implicit active reasoning; Gateway injected `ChatReasoning{Summary: "auto"}` even on `schemas.VLLM` `/chat/completions`; `llm-wire/src/responses.rs` ignored fallback completion frames and multi-part `output_item.done` could duplicate `summary_text.done`. | Reasoning-capable OpenAI models default to `/responses` + `reasoning.summary = "auto"` whenever reasoning is active (unset/`auto`/explicit effort — never `off`/`none` or `fixed_off`/`toggle`), omitting `temperature` beside active unset reasoning (`openai_compatible_facade.rs`); Gateway restricts `Params.Reasoning == nil` default injection strictly to `OpenAI`/`Azure` (`ResponsesRequest`), leaving `VLLM` `/chat/completions` untouched (`reasoning_summary.go`). `responses.rs` parses `response.reasoning_text.delta` and `ResponsesChunk::ReasoningDone` fallback events (`response.reasoning_summary_text.done`, `response.reasoning_text.done`, `response.output_item.done`), and `ResponsesStreamState::apply_reasoning_done` tracks `emitted_reasoning_parts` to deduplicate multi-part/mixed `done` fallbacks without dropping distinct second items or leaking into `Part::Text`. Proved across Step 1 + `ToolFollowUp` (`low..max` and `auto`). |
| **Live vs. F5 Empty `Thought for <1s` Suppression (`has_thinking: false` Parity)** | Settled non-pipeline `llm` actions left `hasThinking` `undefined` when `thinking` was empty, and `isEmptyTransition` / `transcriptRuns.ts` kept blank child steps (`"No reasoning text recorded."`) while naive `hasThinking === false` suppression risked hiding child pre-tool commentary (`content`). | `settlePrimaryLlmAction` / `applyThinkingStep` (`chatStreamTurnFrames.ts`, `chatStreamThinkingFrames.ts`) deterministically stamp `hasThinking: false` when a non-pipeline `llm` step settles with empty `thinking` and `action.hasThinking !== true`. `isNonThinkingStep` (`ApplicationAnswerThinkingTimeline.tsx`) checks `if (hasThink) return false;` ahead of `hasFollowingWork` and `hasThinking === false`, while `buildRunSteps` (`transcriptRuns.ts`) filters `hasThinking === false` only when `!hasText && !hasThink && !isError`, suppressing blank live `Thought for <1s` rows while preserving child pre-tool commentary (`"Checking MCP..."`), real reasoning, and failed/error rows. |
| **Persisted `State (N)` `writer:` Badges Across F5 Reload (+ Child Sub-Pipelines & 6-Tier Bounds)** | Graph state snapshots recorded `keys` and `internal_keys` only; F5 hydration omitted `writers` and saved child `childPipelineStates`; child hierarchy overlay (`overlay_event_hierarchy`) could push 6-tier `pipeline_state_v1` metadata past `2048B`; and Old Main `DisallowUnknownFields()` rejected new fields. | `compiler.rs` records last-writer `node_id` per updated non-omitted key in `__elitea_pipeline_state_writers_v1` via `StateWriterNode<N>` and `merge_or_clear_object`. `PipelineStateV1` (`pipeline_node_trace.rs`) and Go `currentAgentPipelineStateV1` (`agent_trace.go`) support validated `writers` (`<= 256`, `identity <= 128`, non-omitted keys). `PipelineStateV1::shrink_step()` trims `writers -> internal_keys -> keys` inside `build_event()` AND inside `events.rs::overlay_event_hierarchy` (`bound_overlaid_pipeline_state_metadata`) so BOTH `metadata` and `tool_meta.metadata` remain `<= 2048B` even after 6-tier child hierarchy overlay. Mixed-version `runtime.pipeline_state_writers.v1` capability (`capabilities.go`, `control/capabilities.go`, `protocol/capabilities.rs`, `session.rs`, `agent_preparation.rs`, `events.rs`, `events_pipeline_trace.rs`) gates `writers` emission cleanly against Old Main. `ApplicationNode::execute_pipeline` emits scoped child `PipelineStateEvent`, and Web (`pipelineStateView.ts`, `chatStreamPipelineFrames.ts` incl. root `writers`-only merge, `transcriptPipelineRuns.ts`, `transcriptRuns.ts`) hydrates root & child `writers` + `pipelineStateMeta` across live and F5 reload. |

---

## 2. Changed & Added Paths

- **Contracts, OpenAPI & Generated Clients**:
  - `conformance/llm-caller/contract.json` (`reasoning.efforts`, `thinking.settings`, `refused_settings`, `openai_compatible`, `conflicts`)
  - `services/elitea-main/api/openapi/v2.yaml` (`AgentDefinition.llm_settings.reasoning_effort` enum + reasoning effort docstrings)
  - `services/elitea-main/internal/api/generated/api.gen.go` *(regenerated via `oapi-codegen@v2.7.2`)*
  - `apps/elitea-web/src/shared/api/generated/model/{agentDefinition.zod.ts, draftLlmSettings.zod.ts, llmSettings.zod.ts, predictLLMSettings.zod.ts}` *(regenerated via `orval --config orval.config.ts`)*
  - `apps/elitea-mobile/src/api/generated/elitea.gen.ts` *(regenerated via `npm run contract:gen`)*
- **Rust (`libs/rust/` & `services/elitea-worker-rust/`)**:
  - `libs/rust/llm-wire/src/{thinking.rs, responses.rs}`, `libs/rust/llm-wire/tests/contract.rs`
  - `libs/rust/agent-runtime/src/host.rs` (`ReasoningEffort::{XHigh, Max}`)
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

## 3. Observed Checks & Exact Counts (Run Post-Rebase onto `origin/main` `1ec96cb49`)

| Component / Gate | Command | Result |
| --- | --- | --- |
| **`llm-wire` tests** | `cargo test --offline -p elitea-llm-wire` | Passed (`57 passed; 0 failed` unit + `9 passed; 0 failed` `contract.rs`, exit `0`) |
| **`model-client` tests** | `cargo test --offline -p elitea-model-client settings` | Passed (`10 passed; 0 failed; 37 filtered out` settings tests, exit `0`) |
| **`elitea-worker-rust` fmt / clippy / targeted tests / deny** | `cargo fmt --all -- --check && cargo clippy --offline --lib --tests -- -D warnings`, targeted `cargo test --offline --lib` (`openai_compatible_facade`, `anthropic_facade`, `protocol::capabilities`, `agents::events`, `agents::pipeline`, `agents::session`, `agents::application_tools`, `agents::assembly`, `agents::graph::application`, `agents::graph::compiler`), `cargo deny --all-features check advisories` | Passed (`68` + `37` + `12` + `84` + `344(+4i)` + `81(+1i)` + `58` + `58` + `24` + `82` = `848 passed; 0 failed; 5 ignored`; `cargo deny`: `advisories ok`, exit `0`) |
| **Go Main race tests, vet & `govulncheck`** | `go test -race -count=1 ./internal/domain/runtime/... ./internal/infra/db/repos/... ./internal/application/agentexecution/... ./internal/application/configurations/... ./internal/api/oapiserver/... ./internal/api/v2/... ./internal/providerhost/material/... ./internal/transport/runtimegrpc/control/...` (`eliteacore` with `-skip 'TestBlueprintsImportRoundTrip'`), `go vet ./...`, `go run golang.org/x/vuln/cmd/govulncheck@latest ./...` | Passed (all tested `internal/*` packages `ok`; `govulncheck`: `No vulnerabilities found`, exit `0`) |
| **Go LLM Gateway race tests, vet & `govulncheck`** | `GOWORK=off go test -race -count=1 ./internal/llmproxy/...`, `GOWORK=off go vet ./...`, `GOWORK=off go run golang.org/x/vuln/cmd/govulncheck@latest ./...` | Passed (`llmproxy` `ok 59.396s`; `go vet` clean; `govulncheck`: `No vulnerabilities found`, exit `0`) |
| **Web (`apps/elitea-web`, `npm ci --prefer-offline`, Node 24)** | `npm run typecheck`, `npm run lint -- --deny-warnings`, `node scripts/check-generated-client.mjs`, `i18n-backfill.mjs --check`, `npm run theme-gate -- --base origin/main`, `check-budgets.mjs`, `check-layer-cycle.mjs`, `check-testid-namespace.mjs`, `node ../../scripts/ci/check-legacy-runtime-name.mjs`, targeted `npx vitest run`, `npm audit --omit=dev`, `npm audit` | Passed (`tsc` `0` errors; `oxlint` `0/0` across `7375` files; Orval `1507` files OK; `budgets` `8360` files OK; `cycles` `6692` modules / `29659` deps OK; `testid` `3748` OK; `Vitest` `4/4` files `59/59` passed; `npm audit --omit=dev` `0`, full `npm audit` `18 moderate` pre-existing devDeps; exit `0`) |
| **Mobile (`apps/elitea-mobile`)** | `npm run contract:check && npm run typecheck && npm run lint && npm run test:scripts` | Passed (`70` paths synced; `tsc`/`expo lint` `0`; `119/119` script tests passed, exit `0`) |

---

## 3a. Real-Browser Verification (`w6verify` Production Profile Stack)

Executed on disposable production-profile stack `w6verify` (`http://w6verify.localhost:18560/app/`, **no mocks**, `verify-profile: 50 passed, 0 failed`) running combined Wave 6A+6B+6C images built from the pre-rebase merge branch prior to final rebase onto `origin/main` (`1ec96cb49`):

- **Images & §3b Binary Checks:**
  - `ghcr.io/elitea-ng/elitea-main:w6-verify` (`sha256:1054be9435e6ff34d3dd7c72059db6d53cc24967f58998634b29e90b6efac311`)
  - `ghcr.io/elitea-ng/elitea-worker-rust:w6-verify` (`sha256:a49cf896429cc2479cb65afa1c8cd2061cc262f6d98025e58f5fa79cb8d13bf93`, marker `runtime.pipeline_state_writers.v1=1`)
  - `ghcr.io/elitea-ng/elitea-llm-gateway:w6-verify` (`sha256:ea561dcdadbb7c1325cd7824b94b7c60251582a3a7fccf77cb3db4a68218a763`, marker `xhigh=1`)
  - `ghcr.io/elitea-ng/elitea-web:w6-verify` (`sha256:f6f4125114d9040eeba0c85057a1e03c5c876803e2e1a67ebad8e34207757f24`, marker `xhigh=3`)
  - `ghcr.io/elitea-ng/elitea-sandbox-supervisor:w6-verify` (`sha256:caa55131cd7356cadde3c0cbb54ffbb8def20ce9c2882b25adc77068aa0dbde1`), `ghcr.io/elitea-ng/elitea-code-runner:w6-verify-deno` (`sha256:c6b5c127c2a4ff6e19e27042d7b680540986b2e8d4a5e96b5b47eddd2496d965`)
- **7-Level Reasoning Effort Selector:** Verified `Auto | Off | Low | Medium | High | Extra high | Max` slider stops & capability-aware filtering (`fixed_on` / `toggle` / `effort`) across `gpt-5.4`, `GPT-6-luna`, and `Sonnet 5.5` (`step_18_shot_1.png`, `step_20_shot_1.png`, `step_20_shot_2.png`, `step_31_shot_1.png`).
- **OpenAI Responses API Before/After Tool-Call Thinking (`/app/chat/45`, `group_uuid` `1830da9a-b815-5cb9-a055-0ee17ff35be3`):** `gpt-5.4` (`Extra high`) + `w6_mock_mcp · echo` produced `Thought for 2s` before `echo` (`row 219`, `2101ms`, `882B`), `echo` (`row 220`, `41ms`), `Thought for <1s` after `echo` (`row 221`, `698ms`, `469B` thinking + `202B` text), and clean 2-sentence final answer both LIVE (`step_234_shot_1_02a_w6a_responses_live.png`) and post-F5 (`step_236_shot_1_02b_w6a_responses_f5.png`), with zero leaked reasoning in the answer bubble.
- **Showcase Pipeline + Persisted `State (N)` `writer:` Badges + Zero Blank Thinking (`/app/chat/57`, `w6a-showcase-pipeline`, UUID `4fb0191f-9b3b-43d4-aec2-9f30f9a702ad`, Turn 1 `e0262538-dab8-5d02-a350-44e15197f7e7`, Turn 2 `6be7c51d-f311-5e8a-9595-d77737180c36`, `execution_id` `657a3546c90a12fd7d79a25a76c757b1`):**
  - Covered Python `Code` (`bronze_extract`), `Transforms` (`StateModifier` `stamp_batch`, `SplitOut` `split_order_lines`, `Aggregate` `aggregate_by_region`), `Router` (`quality_router -> silver_map`), `Map -> Reduce` (`silver_map` -> 3x `w6a-subpipe`), `Parallel` (`gold_js_calc` Deno JS `Code` + `gold_analyst` `w6a-responses-mcp-agent` calling `echo`), `prepare_review`, `Printer` pause (`steward_review`) + `Continue`, `LLM` (`executive_summary`), and `post_resume_mark` across all 4 lifecycle checkpoints (`LIVE paused`, `1st F5 paused`, `Resumed/Completed`, `2nd F5 completed`).
  - Zero blank `Thought for <1s` rows across `w6a-responses-mcp-agent` and `executive_summary`.
  - Postgres `p_1.chat_message_trace_step` (`t.attrs->'metadata'->'pipeline_state_v1'->'writers'`): `row 335` (`w6a-subpipe / state`, `57B`, `sub_out -> eval_sub_code`, `sub_tag -> mark_sub_state`), `row 361` (Turn 1 `elitea-agent / state`, `272B`, `batch_label -> stamp_batch`), `row 364` (Turn 2 `elitea-agent / state`, `308B`, `answer -> executive_summary`, `batch_label -> post_resume_mark`), all `<= 2048B`.
  - `0` unexpected HTTP `>= 400` responses or console errors.

### Control-by-Control Mockup Parity Table (§4a)

| Control | Mockup Expectation | Observed LIVE | Observed Post-F5 | Screenshot |
| --- | --- | --- | --- | --- |
| Reasoning effort slider (`ReasoningSlider`) | Stops matching model `reasoning_control` (`Auto\|Off\|On` or `Auto..Max`) | Pass (`Auto\|Off\|Low\|Medium\|High\|Extra high\|Max`) | Preserved in model chip & settings | `step_18_shot_1.png`, `step_20_shot_1.png`, `step_31_shot_1.png` |
| Responses before/after tool-call thoughts (`chat/45`) | Separate `Thought for Xs` before and after `echo`; clean final answer | Pass (`Thought for 2s` -> `echo` -> `Thought for <1s`) | Identical after F5 + matches 3 PG rows | `02a_w6a_responses_live.png`, `02b_w6a_responses_f5.png` |
| Live empty `Thought for <1s` suppression (`chat/57`) | Zero empty `Thought for <1s` rows when thinking text is empty | Pass (`0` blank rows on `w6a-responses-mcp-agent` / `executive_summary`) | Identical after 1st & 2nd F5 | `04b_w6a_child_drilldown_no_steer.png`, `04e_w6a_resumed_completed.png` |
| Pipeline `State (N)` tab & `writer:` badges (`chat/57`) | Last-writer `writer: <node_id>` badge per mutated key on root & child runs | Pass (`State (13)` with `stamp_batch`, `eval_sub_code`, `mark_sub_state`, etc.) | Identical on 1st F5 (paused) & 2nd F5 (`executive_summary`, `post_resume_mark`) | `04c_w6a_live_state_writers.png`, `04d_w6a_paused_post_f5_state.png`, `04f_w6a_completed_post_f5.png` |
| All pipeline node kinds (`Code` Py+JS, `Transforms`, `Router`, `Map`, `Parallel`, `Printer`, `LLM`) | Grouped/collapsed nodes, child transcripts, `View details`, `Task brief` | Pass across all 7 node kinds | Identical after both F5 reloads | `04c`, `04d`, `04e`, `04f` |

**Fixture Provenance (`w6verify`):** Seeded from the real-model baseline Postgres dump, with `w6a-subpipe`, `w6a-responses-mcp-agent`, and `w6a-showcase-pipeline` created via API/UI in Project `#1` and pending attach delegation grants approved via `POST /api/v2/elitea_core/delegation_grant/prompt_lib/1/{app}/{id}/approve` (`HTTP 200`).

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

1. **Postgres-gated Go tests (`ELITEA_TEST_DATABASE_URL` unset locally):** `internal/api/v2/eliteacore`'s `TestBlueprintsImportRoundTrip` fails when no Postgres URL is provided (`agents == 0` guard) and was skipped (`-skip 'TestBlueprintsImportRoundTrip'`); all DB-free unit tests in `eliteacore` passed (`10.662s`), and `elitea-llm-gateway/internal/account` `TestApplyCredentialChange_RowEventDropsTheRow` timed out on credential service setup (`DeadlineExceeded`; untouched by W6A).
2. **Pre-rebase browser stack note:** Live browser + Postgres acceptance on `w6verify` ran on the combined Wave 6 build prior to final rebase onto `origin/main` `1ec96cb49`; post-rebase static, Go, Rust, Web, and Mobile gates all re-ran and passed.
3. **Unfiltered `elitea-worker-rust --lib`:** `transport::input_content::content_grpc_tests` and `artifact_tests` share the pre-existing process-TLS / concurrency sensitivities noted prior to rebase; all 10 targeted `--lib` modules (`848 passed, 0 failed`) plus `cargo clippy --offline --lib --tests -- -D warnings` passed post-rebase.
