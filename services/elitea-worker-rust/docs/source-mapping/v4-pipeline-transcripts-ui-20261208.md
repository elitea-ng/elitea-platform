# Wave 5C — V4 Pipeline & Execution Tree Web UI + Immediate `Stopping...` UI Feedback

**Date:** 2026-12-08  
**Scope:** `apps/elitea-web/` only (plus this Worker docs ledger) — zero edits to Wave 5A Web files (`useChatModelSettings.ts`, `useChatBoxModelSelection.ts`, `useChatBoxSend.helpers.ts`), Go Main, or Rust Worker/Runtime.  
**Visual Reference:** Approved `elitea_transcript_subagents_mockup_v4.html` layout & interaction contract paired with Wave 5B's structured wire schemas (`code_lifecycle_v1`, `code_result_v1`, `pipeline_node_v1`, `fanout_summary_v1`, `pipeline_state_v1`, and live `agent_on_transitional_edge` state snapshots).

---

## 1. Business Behaviour Ported vs. Deliberately Not Ported

| Area | Current Platform / V3 Behaviour Referenced | V4 Replatform Decision (`apps/elitea-web`) |
| --- | --- | --- |
| **Stop button latency & paused stop** | Stop button waited on server/stream settle before disabling or changing label; detached paused runs had no stop fallback. | `useChatStreamTransport.ts` sets `isStopping` synchronously on `stop()` (`useChatStreamTransport.ts:371`) until stream settle/terminal/non-409 failure; `useChatBoxComposer.ts` falls back to `stopTask` for detached paused runs (`needs_you`); `UserInputFooter.tsx` and `PipelineControlStrip.tsx` disable repeat clicks and display `"Stopping..."`. |
| **Pipeline composer & viewer steering** | V3 Transcript Viewer mounted `TranscriptSteerFooter` (`Steer` input + button) on all active runs; chat composer allowed steering POSTs mid-flight on active streams. | Pipelines do not support mid-flight steering. Composer suppresses steering targets when `isPipelineTarget === true` (`useChatBoxComposer.ts`), `ChatMessageList.tsx` blocks steering for `isPipeline \|\| inPipelineSubtree`, `SteeringMessages` is suppressed on pipeline runs, `TranscriptViewerPane.tsx` renders `<PipelineControlStrip>`, and `readOnlyNotice` / `hideHitlActions` cleanly gate all HITL, `staticPause`, stop, and steering controls. |
| **Reload parity & lazy `tool_output` hydration (F5)** | List/trace rows omit heavy `tool_output` fields after F5 reload; `pipeline_state_v1` envelope metadata (`{ revision, keys, internal_keys, truncated }`) sits in `metadata` while JSON state lives in `tool_output`. | `toolMetaExtract.ts`, `wire.ts`, `traceSteps.ts`, `toolActions.ts`, `chatStreamThinkingFrames.ts`, and `persistedPipelineFields` (`pipelineStateView.ts`) forward `node_type`, `language`, `code_lifecycle_v1`, `code_result_v1`, `pipeline_node_v1`, `fanout_summary_v1`, `pipeline_state_v1`, `is_pipeline`, `finish_reason`, and `thinking_step` metadata; `usePipelineStateHydration.ts` and `CodeNodeRow.tsx` lazily hydrate persisted `tool_output` via `useTraceStepDetail`; `node_type === 'pipeline_state'` rows are excluded from visible timelines. |
| **Code nodes** | Emitted 3–4 noisy raw steps (`preparation`, `hydration`, `execution`, optional `debug export`) inline in timelines; `finish_reason: 'error'` and Wave 5B `code_result_v1` fields (`phase_error`, `phase_timings_ms`, `output_keys`) were missed. | Pure selector `groupCodeNodeActions` (`codeNodeGrouping.ts`) folds lifecycle phases + Wave 5B `code_result_v1` + same-activation debug export into ONE `<CodeNodeRow>` (`CodeNodeRow.tsx`) with language, bounded JSON preview, inline `[phase] message` errors, and bounded `<CodePhasesBreakdown>` inside `ToolModal` (`ToolModal.tsx`), leaving standalone debug-export rows intact and keeping `ToolModal` lazy detail fetch unblocked. |
| **Pipeline node taxonomy** | Generic flat tool rows hid LLM state deltas, routing hops, and transform runs. | `stepNodeCategory.ts` reads Wave 5B `target_node` / `selected_branch` / `changed_keys` / `item_count` / `transition` / `model_name`, rendering `<PipelineLlmNodeRow>`, `<PipelineRouterRow>`, `<PipelineTransformGroup>` (deduplicating synthetic `edge-*` rows against `pipeline_node_v1` and collapsing 2+ adjacent transforms in-place), and `Printer: <nodeName>` + `HITL pause` headers in `<StaticPauseCard>`. |
| **Map -> Reduce & State Inspector** | `Map` workers rendered fragmented cards; pure JSON pipeline outputs rendered raw prose; no shared `State` tab existed. | Added `<MapReduceCard>` + `mapReduceMeta.ts` folding `fanout_summary_v1` container rows with server counts (`completed`, `running`, `remaining`, `paused`, `failed`, `cancelled`, `max_concurrency: 1` Sequential mode, `worker`, `on_error`) and `messageId`-scoped worker links; added bounded, prototype-safe `<PipelineStateTree>` (`PipelineStateTree.tsx`) with 50-row pagination, lazy raw serialization, `<PipelineJsonAnswerCard>`, prose `Final state (N keys)` disclosure, and fixed-weight WAI-ARIA `Execution \| State (N)` tabs (`PipelineViewerTabs.tsx`). |
| **Execution tree grouping** | Flat tree expanded every completed nested descendant and listed every Map worker individually at top level. | `buildBranchPlan` (`executionTreeGrouping.ts`) always shows Root + Tier 1 + active/urgent/selected branches, groups Map workers under ONE `<ExecutionTreeMapGroup>` (`ExecutionTreeMapGroup.tsx`), collapses completed `tier >= 2` branches behind a per-parent `Show N completed` toggle, and matches child `parent_agent_path` state snapshots + writers cleanly (`transcriptPipelineRuns.ts`). |

Deliberately **not ported**: any legacy fallback to client-side steering injection, unsanitized HTML rendering in state values, or floating V3 `SteeringMessages` over pipeline runs.

---

## 2. Changed & Added Paths

### Modified (`apps/elitea-web/`)
- `src/entities/message/lib/toolActions.ts`
- `src/entities/message/lib/traceSteps.ts`
- `src/entities/message/lib/traceSteps.test.ts`
- `src/entities/message/lib/wire.ts`
- `src/features/chat-conversation-list/lib/hooks/useConversationActivity.hooks.ts`
- `src/features/chat-conversation-list/lib/hooks/useConversationActivity.hooks.test.ts`
- `src/features/chat-input/lib/normalizeNewChatInputProps.ts`
- `src/features/chat-input/lib/normalizeNewChatInputProps.test.ts`
- `src/features/chat-input/ui/NewChatInput.tsx`
- `src/features/chat-input/ui/NewChatInput.types.ts`
- `src/features/chat-input/ui/UserInput.types.ts`
- `src/features/chat-input/ui/UserInputFooter.tsx`
- `src/features/chat-messages/lib/chatStreamFrame.ts`
- `src/features/chat-messages/lib/chatStreamReducer.ts`
- `src/features/chat-messages/lib/chatStreamThinkingFrames.ts`
- `src/features/chat-messages/lib/chatStreamToolFrames.ts`
- `src/features/chat-messages/lib/chatStreamTurnFrames.ts`
- `src/features/chat-messages/lib/convertMessagesToChatHistory.ts`
- `src/features/chat-messages/lib/convertMessagesToChatHistory.types.ts`
- `src/features/chat-messages/lib/fanoutFrames.ts`
- `src/features/chat-messages/lib/transcriptCloudLanes.ts`
- `src/features/chat-messages/lib/transcriptRuns.ts`
- `src/features/chat-messages/lib/transcriptRuns.types.ts`
- `src/features/chat-messages/model/transcriptViewerContext.tsx`
- `src/features/chat-messages/model/useChatStreamTransport.ts`
- `src/features/chat-messages/model/useChatStreamTransport.types.ts`
- `src/features/chat-messages/ui/ToolModal.tsx`
- `src/features/chat-messages/ui/chat-box/AnswerContent.tsx`
- `src/features/chat-messages/ui/chat-box/ApplicationAnswer.tsx`
- `src/features/chat-messages/ui/chat-box/ApplicationAnswerThinking.tsx`
- `src/features/chat-messages/ui/chat-box/ApplicationAnswerThinking.mapFrames.test.tsx`
- `src/features/chat-messages/ui/chat-box/ApplicationAnswerThinkingTimeline.tsx`
- `src/features/chat-messages/ui/chat-box/CalmTranscripts.test.tsx`
- `src/features/chat-messages/ui/chat-box/ChatMessageList.tsx`
- `src/features/chat-messages/ui/chat-box/ChatMessageList.types.ts`
- `src/features/chat-messages/ui/chat-box/ExecutionTreeRail.tsx`
- `src/features/chat-messages/ui/chat-box/StaticPauseCard.tsx`
- `src/features/chat-messages/ui/chat-box/StepCategoryIcon.tsx`
- `src/features/chat-messages/ui/chat-box/TranscriptViewerPane.tsx`
- `src/features/chat-messages/ui/chat-box/TranscriptViewerRows.tsx`
- `src/features/chat-messages/ui/chat-box/TranscriptWorkbenchShell.tsx`
- `src/shared/i18n/en.json`
- `src/shared/lib/conversationActivity.ts`
- `src/shared/lib/conversationActivity.test.ts`
- `src/widgets/chat-box/ui/ChatBox.layout.ts`
- `src/widgets/chat-box/ui/ChatBox.tsx`
- `src/widgets/chat-box/ui/ChatBoxComposer.tsx`
- `src/widgets/chat-box/ui/ChatBoxContinuation.test.tsx`
- `src/widgets/chat-box/ui/ChatBoxContinuation.tsx`
- `src/widgets/chat-box/ui/hooks/useChatBoxComposer.ts`
- `src/widgets/chat-box/ui/hooks/useChatBoxSend.ts`

### Added (`apps/elitea-web/` & docs)
- `src/entities/message/lib/toolMetaExtract.ts`
- `src/features/chat-input/ui/UserInputStopping.test.tsx`
- `src/features/chat-messages/lib/chatStreamCodeDebugCompletion.ts`
- `src/features/chat-messages/lib/chatStreamPartialTrace.ts`
- `src/features/chat-messages/lib/chatStreamPipelineFrames.ts`
- `src/features/chat-messages/lib/codeNodeGrouping.ts`
- `src/features/chat-messages/lib/executionTreeGrouping.ts`
- `src/features/chat-messages/lib/mapReduceMeta.ts`
- `src/features/chat-messages/lib/pipelineStateView.ts`
- `src/features/chat-messages/lib/pipelineTimelineItems.ts`
- `src/features/chat-messages/lib/stepNodeCategory.ts`
- `src/features/chat-messages/lib/transcriptPipelineRuns.ts`
- `src/features/chat-messages/lib/v4PipelineStateReload.test.ts`
- `src/features/chat-messages/model/usePipelineStateHydration.ts`
- `src/features/chat-messages/ui/CodePhasesBreakdown.tsx`
- `src/features/chat-messages/ui/chat-box/CodeNodeRow.tsx`
- `src/features/chat-messages/ui/chat-box/ExecutionTreeMapGroup.tsx`
- `src/features/chat-messages/ui/chat-box/MapReduceCard.tsx`
- `src/features/chat-messages/ui/chat-box/PipelineControlStrip.tsx`
- `src/features/chat-messages/ui/chat-box/PipelineJsonAnswerCard.tsx`
- `src/features/chat-messages/ui/chat-box/PipelineLlmNodeRow.tsx`
- `src/features/chat-messages/ui/chat-box/PipelineRouterRow.tsx`
- `src/features/chat-messages/ui/chat-box/PipelineStateTree.tsx`
- `src/features/chat-messages/ui/chat-box/PipelineTimelineItemView.tsx`
- `src/features/chat-messages/ui/chat-box/PipelineTransformGroup.tsx`
- `src/features/chat-messages/ui/chat-box/PipelineViewerTabs.tsx`
- `src/features/chat-messages/ui/chat-box/v4PipelineNodes.test.tsx`
- `src/features/chat-messages/ui/chat-box/v4PipelineTranscripts.test.tsx`
- `services/elitea-worker-rust/docs/source-mapping/v4-pipeline-transcripts-ui-20261208.md`
- `services/elitea-worker-rust/docs/source-mapping/README.md` (ledger bullet entry)

---

## 3. Verification & Test Results (Observed After Final Code Edit)

| Check | Command | Result |
| --- | --- | --- |
| TypeScript | `npm run typecheck` | Passed (`tsc --noEmit`, exit `0`) |
| Oxlint | `npm run lint -- --deny-warnings` | Passed (`0` warnings, `0` errors across `7185` files, `8.5s`, exit `0`) |
| §3.5 Budgets | `node scripts/check-budgets.mjs` | Passed (`OK — 8147 files` within file-length `<= 400`, props `<= 12`, effects `<= 3`, deps `<= 8`, slice public API, exit `0`) |
| Theme Gate | `npm run theme-gate -- --base /tmp/w5c-ratchet-base` | Passed (`10/10` gates PASS incl. `10-style-ratchet` exact base/head match and `7-brand-pack` `5/5`, exit `0`) |
| Layer Cycles | `node scripts/check-layer-cycle.mjs` | Passed (`6541` modules, `28942` deps, `0` errors/warnings, exit `0`) |
| Dead Code | `node scripts/check-dead-code.mjs` | Passed (Knip `8270` project / `1853` entry files, `0` issues, exit `0`) |
| i18n Backfill | `node scripts/i18n-backfill.mjs --check` | Passed (`8608` keys across `5835` files / `10694` call sites, exit `0`) |
| TestID Namespace | `node scripts/check-testid-namespace.mjs` | Passed (`3607` static test IDs across `8141` files, exit `0`) |
| MSW Handlers | `npm run check-handlers` | Passed (`5` handler files verified, exit `0`) |
| Legacy Name Check | `node ../../scripts/ci/check-legacy-runtime-name.mjs` | Passed (`25726` tracked files clean, exit `0`) |
| Production Build | `npm run build:app` | Passed (`vite build` built cleanly in `29.16s`, exit `0`) |
| Targeted Unit Tests (`vitest`, Node `v24.19.0`) | `npm run test:unit -- --maxWorkers=6 src/entities/message src/features/chat-messages src/widgets/chat-box src/features/chat-input src/shared/lib/conversationActivity.test.ts src/features/chat-conversation-list` | Passed (`268/268` test files passed, `2529 passed \| 2 expected fail` (`2531` total), `82.27s`, exit `0`) |
| Full Unit Suite (`vitest`, prior commit `53463ab6b`) | `npm run test:unit -- --maxWorkers=6` | Passed (`2236/2236` test files passed, `21660 passed \| 6 expected fail` (`21666` total, `0` skipped), `725.47s`, exit `0`) |
| Dependency Audit | `npm audit --omit=dev --json` | Pre-existing `4` high advisories (`dompurify`, `ws`, `engine.io-client`, `socket.io-client`); `0` dependencies modified or added |

Targeted Wave 5C specs added/updated:
- `src/entities/message/lib/traceSteps.test.ts` (`10` tests): F5 reload metadata forwarding including top-level `row.model_name` on `thinking_step` and `row.finish_reason` on `tool_call`.
- `src/features/chat-input/ui/UserInputStopping.test.tsx` (`3` tests): immediate `StopButton` disable & `"Stopping..."`, synchronous `isStopping` in `useChatStreamTransport`, pipeline `steeringTarget === null` suppression.
- `src/features/chat-messages/lib/v4PipelineStateReload.test.ts` (`6` tests): F5 reload metadata forwarding, Wave 5B `pipeline_state_v1` metadata envelope + `tool_output` JSON split, lazy `traceStepId` preservation, `agent_on_transitional_edge` inertness & `edge-*` deduplication, child `parent_agent_path` state/writer matching, prototype-property & byte-cap safety, live `partial_message` `fanout_summary_v1` progress updates, chunked `pipeline_state` assembled output fallback, root steerable Agent calling child Saved Pipeline scoping, and root pipeline node naming (`authorName` / `assistantName` over `message.name`).
- `src/features/chat-messages/ui/chat-box/v4PipelineNodes.test.tsx` (`6` tests): collapsed `CodeNodeRow` without raw reducer mutation, missing `code_result_v1` / null output + `[phase]` error inline rendering, Wave 5B `code_result_v1` `phase_error`/`phase_timings_ms` + `finish_reason: 'error'`, F5 lazy `CodeNodeRow` preview hydration without blocking `ToolModal`, persisted `PipelineLlmNodeRow` (`row.model_name`, `hasThinking: true` -> `<ThoughtBurstRow>` lazy hydration, `View details`), live `AgentLlmEnd` structured-output `node_type: 'llm'` rendering as `LLM node` (empty text/thinking), `node_type: 'pipeline_state'` & `kind: 'parallel'` `fanout_summary_v1` timeline suppression, `StaticPauseCard` header with all 4 preserved testids.
- `src/features/chat-messages/ui/chat-box/v4PipelineTranscripts.test.tsx` (`5` tests): `PipelineStateTree` modes/filter/copy + 50-row pagination + prototype safety, pure JSON vs prose final state bar vs normal Markdown, unified `Map -> Reduce` card (`max_concurrency: 1`, `fanout_summary_v1` folding, server counters, `worker`/`on_error`) + worker click, V4 Execution Tree depth grouping + zero-steering tabs + lazy `State` tab hydration + `readOnly`/`hideHitlActions` mutation gating + empty `chat-transcript-steps-card` suppression when filtered actions are empty.
- `src/shared/lib/conversationActivity.test.ts` & `src/features/chat-conversation-list/lib/hooks/useConversationActivity.hooks.test.ts`: immediate `running -> idle` overlay settlement on `applyConversationActivity(..., 'settled', id)` even when server refetch retains the same `last_activity_at` (e.g. `CANCELLED`), while preserving `needs_you`.
- `src/widgets/chat-box/ui/ChatBoxContinuation.test.tsx`: `readOnly` gating verifying `hideHitlActions`, `hideContinueButton`, omitted `staticPause` / `onHitlResume` / `onStopRun`, and disabled steering.
- Updated `CalmTranscripts.test.tsx` and `ApplicationAnswerThinking.mapFrames.test.tsx` for V4 pipeline viewer and `Map -> Reduce` card semantics.

---

## 4. Performance, Durability, Resilience & Security Evidence

### Performance
- **Bounded rendering & lazy serialization:** `PipelineStateTree.tsx` paginates at `50` entries (`Show more`), caps per-value preview characters (`MAX_STATE_PREVIEW_CHARS = 1024`), and computes raw JSON lazily only in `Raw JSON` mode or `Copy JSON`. Proved by `v4PipelineTranscripts.test.tsx`.
- **Presentation-edge grouping & depth collapse:** `groupCodeNodeActions` (`codeNodeGrouping.ts`) and `buildBranchPlan` (`executionTreeGrouping.ts`) collapse multi-phase Code steps, Map workers (`ExecutionTreeMapGroup.tsx`), and completed `tier >= 2` branches in linear passes.
- **Linear pure-JSON detection & inert frames:** `parsePureJsonPipelineAnswer` (`pipelineStateView.ts`) enforces `MAX_STATE_JSON_BYTES` (`512 KiB`) before parsing without backtracking regex; `applyPipelineFrame` (`chatStreamPipelineFrames.ts`) stays inert when pipeline/state signals are absent.

### Durability
- **F5 Reload parity & lazy detail hydration:** `persistedPipelineFields` (`pipelineStateView.ts`) and `usePipelineStateHydration.ts` preserve key counts and lazily hydrate persisted `pipeline_state` `tool_output` via `useTraceStepDetail` on `State` tab / `Final state` disclosure open; `CodeNodeRow.tsx` lazily hydrates `code_result_v1` previews without overwriting `toolOutputs` with error messages so `ToolModal` remains fetchable. Proved by `v4PipelineStateReload.test.ts`, `v4PipelineNodes.test.tsx`, and `v4PipelineTranscripts.test.tsx`.

### Resilience
- **Immediate stop feedback & paused stop fallback:** `useChatStreamTransport.ts:371` sets `isStopping = true` synchronously on `stop()`, `useChatBoxComposer.ts` falls back to `stopTask` on detached paused runs (`needs_you`), and `PipelineControlStrip.tsx` / `UserInputFooter.tsx` disable repeat clicks. Proved by `UserInputStopping.test.tsx`.
- **Bounded phase logs & accessible tab navigation:** `CodePhasesBreakdown.tsx` bounds `stdout`/`stderr`/`error` output; `PipelineViewerTabs.tsx` uses WAI-ARIA `role="tablist"`, `::after` `borderBlockEnd`, fixed `fontWeight: 500`, roving `tabIndex`, arrow navigation, and zero `aria-controls`.

### Security & §3a Assessment (`rules/security.md`)
- **Prototype-property safety & input bounds:** `pipelineStateView.ts` and `chatStreamPipelineFrames.ts` use `Object.hasOwn` and `Object.defineProperty` on untrusted keys (`__proto__`, `constructor`, `toString`), and enforce `MAX_STATE_JSON_BYTES` (`512 KiB`) before `JSON.parse`. Proved by `v4PipelineStateReload.test.ts` and `v4PipelineTranscripts.test.tsx`.
- **Read-only & pipeline zero-steering boundary:** `ChatBox.tsx`, `ChatBoxContinuation.tsx`, `ChatMessageList.tsx`, `TranscriptViewerPane.tsx`, and `PipelineViewerTabs.tsx` enforce `readOnlyNotice` / `hideHitlActions` (stripping `ChatHitlActions`, `StaticPauseCard`, `onStopRun`, and `Steer`) and block steering across all `isPipeline || inPipelineSubtree` runs (`resolvesInPipeline` in `transcriptPipelineRuns.ts`). Proved by `ChatBoxContinuation.test.tsx`, `UserInputStopping.test.tsx`, and `v4PipelineTranscripts.test.tsx`.
- **Internal pipeline state redaction by default:** `isInternalStateKey` (`pipelineStateView.ts`) hides `__*`, `messages`, `chat_history`, `state_types`, `hitl_*`, `parallel_tasks`, `_pipeline_blocked`, and `pipeline_state_v1.internal_keys` from default `State` counts/views.
- **Category Checklist (`rules/security.md`):**
  - *Trust boundaries & identity / AuthN / OAuth / PAT / Egress / SQL / RCE / Sandbox*: Not touched by this pure Web UI track (Go Main & Rust Worker untouched).
  - *Authorization / mutation gating*: Client-side read-only and pipeline zero-steering boundaries fail closed; server-side enforcement remains in Main.
  - *Input parsing & amplification / XSS / Rendering*: JSON state/preview parsed under byte limits and rendered via text nodes (`<pre>`/`Typography`); Markdown prose uses existing sanitizer; phase logs bounded.
  - *Secrets*: Diff secret-scanned; `npm audit --omit=dev` shows only `4` pre-existing advisories, `0` deps added/changed.
  - *Cross-layer differentials*: All Wave 5B schemas (`code_lifecycle_v1`, `code_result_v1`, `pipeline_node_v1`, `fanout_v1`, `fanout_summary_v1`, `pipeline_state_v1`, `thinking_step` metadata) aligned live and on reload.

---

## 5. Recovery Guarantee Matrix (§2 — Web/Browser)

| Component × Phase | Class | Enforcing Code (`path:line`) | Proving Test / Evidence |
| --- | --- | --- | --- |
| **Web/browser × Stream Stop (`stop()`) & Paused Stop** | **I — Idempotent retry** | `useChatStreamTransport.ts:371`, `useChatBoxComposer.ts`, `UserInputFooter.tsx`, `PipelineControlStrip.tsx` | `UserInputStopping.test.tsx` (synchronous `isStopping`, repeat clicks disabled) |
| **Web/browser × Reload (F5) State & Node Hydration** | **R — Resume** | `toolMetaExtract.ts`, `traceSteps.ts`, `pipelineStateView.ts`, `usePipelineStateHydration.ts`, `CodeNodeRow.tsx` | `v4PipelineStateReload.test.ts`, `v4PipelineNodes.test.tsx`, `v4PipelineTranscripts.test.tsx` |
| **Web/browser × Code Execution Display** | **R — Resume / F — Typed failure** | `codeNodeGrouping.ts`, `chatStreamToolFrames.ts`, `CodeNodeRow.tsx`, `CodePhasesBreakdown.tsx` | `v4PipelineNodes.test.tsx` (`code_result_v1` timings/errors + `finish_reason: 'error'`) |
| **Web/browser × Map -> Reduce Fan-out** | **R — Resume** | `fanoutFrames.ts`, `mapReduceMeta.ts`, `MapReduceCard.tsx`, `ExecutionTreeMapGroup.tsx` | `v4PipelineTranscripts.test.tsx` (`max_concurrency: 1`, `fanout_summary_v1` folding, worker drilldown) |
| **Web/browser × Pipeline HITL & Read-Only Gating** | **R — Resume / F — Typed refusal** | `PipelineViewerTabs.tsx`, `StaticPauseCard.tsx`, `ChatBoxContinuation.tsx`, `ChatMessageList.tsx` | `v4PipelineNodes.test.tsx`, `v4PipelineTranscripts.test.tsx`, `ChatBoxContinuation.test.tsx` |
| **Web/browser × Pipeline Steering Guard** | **F — Typed refusal (UI disabled)** | `useChatBoxComposer.ts`, `transcriptPipelineRuns.ts`, `ChatMessageList.tsx`, `TranscriptViewerPane.tsx` | `UserInputStopping.test.tsx`, `v4PipelineTranscripts.test.tsx` |

---

## 6. Fixtures & Honest Limitations / Follow-Ups

- **Fixtures & Unit/Static Environment:** Unit tests in `apps/elitea-web/` ran against Vitest JSDOM/Node unit fixtures, MSW handlers, and Wave 5B JSON wire payloads (`code_lifecycle_v1`, `code_result_v1`, `pipeline_node_v1`, `fanout_v1`, `fanout_summary_v1`, `pipeline_state_v1`). `AgentAvatar.media.test.tsx` requires Node `>= 24` (`v24.19.0`) and passes under `/opt/homebrew/bin/node`. On `5f5029764`, the targeted Vitest suite (`268/268` files, `2529` passed + `2` expected fail) ran alongside all static gates and `npm run build:app`; full `2236`-file suite (`21660` passed + `6` expected fail) was observed on `53463ab6b`.
- **Live Real-Model Browser & F5 Reload Evidence (`w5verify`):** Verified in Chromium (zero mocks) on `http://w5verify.localhost:18520/app/` against combined rehearsal checkout `b942503bf` (`origin/main` `027bc175b` + Wave 5A `dac18b00a` + Wave 5B `a3010e715` + Wave 5C `5f5029764`, `verify-profile`: `50 passed, 0 failed`, shared migration head `354`).
  - **Images & §3b binary/asset checks:**
    - `ghcr.io/elitea-ng/elitea-main:w5-verify` (`sha256:885b34b5899a6856de9b4c45a78c50f9b7a6063c031448bb0743d385c39328e9`): `runtime.pipeline_trace.v1` count=1, `0354_model_reasoning_defaults_gpt6` count=2.
    - `ghcr.io/elitea-ng/elitea-worker-rust:w5-verify` (`sha256:e128454623d617098fd59c5c7d48299004ea5d6bf74f58c80db75547f3d89256`): `runtime.pipeline_trace.v1` count=1, `code_result_v1` count=1.
    - `ghcr.io/elitea-ng/elitea-web:w5-verify` (`sha256:e76bc305c99e9a1ab35e1594d947763728e1526bfc6bb247634c4a48f96be229`): bundle markers `chat-code-node-row` (`ClearChatButton-GNdldvgt.js`) and `chat-model-settings-error-toast` (`chat-DI_K6ptm.js`).
  - **Fixture honesty:** All new test pipelines (`Wave 5 Pure JSON Pipeline` id=`7`, `Wave 5 Suspend Cancel Test` id=`8`, `Wave 5 Fail Stop Test` id=`6`) and chats (`/app/chat/33`, `/app/chat/37`, `/app/chat/38`, `/app/chat/40`, `/app/chat/41`) were created via UI as `admin@centry.user` (on disposable `w5verify` DB only, `elitea_auth.identity_bindings.issuer` was rebound to `http://oidc.localhost:18528`; source `.dump` untouched).
  - **Scenario 2 — `Wave 4 Support Router Pipeline v2` (`/app/chat/38` & `/app/chat/33`, live + F5 reload, `0` HTTP `>= 400`):** Live AND after F5 reload showed `LLM node: classify_ticket` (`global.anthropic.claude-haiku-5-5`), `Routed: route_by_urgency -> format_standard`, collapsed `Code node: format_standard` with JSON preview + `<CodePhasesBreakdown>` phase modal (`preparation`/`hydration`/`execution`), `Root > Wave 4 Support Router Pipeline v2` header & Execution tree, lazy `State (3)` tab hydration, and `"Pipeline execution · steering disabled · Guardrails appear inline"`.
  - **Scenario 3 — Suspended `Wave 5 Suspend Cancel Test` (`/app/chat/41` & `/app/chat/40`):** Live suspended run (`Execution paused`) settled on Stop click with immediate **`Stopping...`** disabled feedback -> **`Run stopped / Execution was cancelled. / CANCELLED`** in **`3.64s`** (`0.13s` server-side) and immediately cleared the left sidebar row spinner to `Finished` in **`3.68s`** without F5; Pipeline Viewer rendered failed `[execution] Code output did not match the declared schema.` inline cleanly. *(Note: pre-existing Main `CancelExecution` deletes unsalvaged message groups (`deleted=true, salvaged=false`), removing unsalvaged cancelled turns on F5 reload and returning 404 on `GET /message_feedback` for the deleted message UUID.)*
  - **Scenario 4 — `Wave 5 Pure JSON Pipeline` (`/app/chat/37`, live + F5 reload, `0` HTTP `>= 400`):** Rendered `PipelineJsonAnswerCard` (`Final Pipeline State JSON (3 keys)`), `Tree <-> Raw JSON`, `Show internal keys`, and `Copy JSON` cleanly live and after F5 reload.
- **Wave 5C Mini-ETL All-Node-Kinds & F5 Follow-Up Verification (`w5etl`, combined checkout `674e849b7`):**
  - **Additional changes (`apps/elitea-web/`):** `traceSteps.ts` (`fanout_v1`, `parent_agent_path`, `sibling_ordinal` forwarding), `toolMetaExtract.ts` + `toolActions.ts` (`resolveFanoutMemberActionType` restoring `map`/`parallel` action types on reload while keeping live `agent_fanout_member` clean), `stepNodeCategory.ts` (filtering unnamed empty synthetic `node_type: 'llm'` envelopes with `hasThinking === false` and adding `isFanoutMemberEnvelopeAction`), `ApplicationAnswerThinking.tsx` (unifying batched `Map` workers by `fanout_v1` activation into ONE `MapReduceCard`), `pipelineTimelineItems.ts` + `ApplicationAnswerThinkingTimeline.tsx` + `TranscriptViewerPane.tsx` + `transcriptRuns.ts` (hiding redundant outer `fanout-member` & self-wrapper `Toolkit call` rows inside child transcripts when concrete inner steps exist, without mutating `rawActions`), and `PipelinePrinterRow.tsx` + `StepCategoryIcon.tsx` (`Printer: <nodeId>` with `Paused for reply` / `Printed` badge).
  - **Checks after final code edit (`apps/elitea-web/`):** `npm run typecheck` (`0` errors), `npm run lint` (`0` warnings, `0` errors), `node ../../scripts/ci/check-legacy-runtime-name.mjs` (`25727` tracked files clean), targeted Vitest (`6` chat-box files `48/48` passed + `7` `entities/message` files `111/111` passed).
  - **Redeployed `:w5-verify` images & §3b binary/bundle checks (`verify-profile`: `50 passed, 0 failed`):**
    - `ghcr.io/elitea-ng/elitea-main:w5-verify` (`sha256:3a2b9e4a5c1a3682f5091449289b294749190ac07502365b66b55c31a611323a`): `"code result metadata exceeds 2048 bytes"` count=`1`.
    - `ghcr.io/elitea-ng/elitea-worker-rust:w5-verify` (`sha256:7addad598b5fbb654914a9c72c1670cd3ba53acd5671623e072115672493252f`): `"fanout-member:"` count=`1`, `"pipeline_state_v1"` count=`1`.
    - `ghcr.io/elitea-ng/elitea-web:w5-verify` (`sha256:cca1f945765f51feca406210270b31a128e47e7cfd37ea843a99952c93c6a8a2`): `"chat-pipeline-printer-row"` count=`1`, `"Paused for reply"` count=`1`.
  - **Fixture honesty & Live -> F5 -> `"Continue"` Resume -> Second F5 Showcase (`http://w5etl.localhost:18520/app/chat/34`, `0` HTTP `>= 400`, `0` app console errors):**
    - Fixtures `Wave 5 ETL Silver Partition` (`app_id=6`, `ver_id=8`) and `Wave 5 Mini-ETL Medallion` (`app_id=7`, `ver_id=9`) were created via authenticated Main API in Project `1` (`promptlib_public`) on disposable stack `w5etl`.
    - Verified across **Phase 1 (LIVE paused at `Printer: steward_review`)**, **Phase 2 (F5 while paused)**, **Phase 3 (Reply `"Continue"` -> resumed `LLM node: executive_summary`)**, and **Phase 4 (Second F5 reload)**:
      - `Code node: bronze_extract [python]` + `ToolModal` phases (`preparation`/`hydration`/`execution`); `Transforms (3 steps)` (`StateModifier: stamp_batch · SplitOut: split_order_lines · Aggregate: aggregate_by_region`); `Routed: quality_router → silver_map`; ONE unified `Map → Reduce` (`Completed (3)`); clean worker transcript (`Code node: clean_batch` + `StateModifier: stamp_silver`, zero wrapper spam); `Parallel · 2 concurrent runs` + `gold_js_calc` (`Code node: gold_js_calc [javascript]`) + `w3a-saved-analyst`; standalone `StateModifier: prepare_review`; V4 `Printer: steward_review` (`Paused for reply` -> `executive_summary`); `Runs (6)` (`Map · Wave 5 ETL Silver Partition (3/3)`) & `State (13)` hydrated both LIVE and after F5 while paused; zero phantom `LLM node: Node` and zero Steering (`Pipeline execution · steering disabled · Guardrails appear inline`); reply `"Continue"` resumed from checkpoint into `LLM node: executive_summary [global.anthropic.claude-haiku-5-5]` with 3-bullet summary, `Runs (7)`, and `State (13)` `answer` populated, surviving the second F5 cleanly. *(Known UI follow-up: because `parallel_compiler::compile_code_branch` currently emits direct `CodeNode` traces without `parent_agent_call_id`, `gold_js_calc` displays `Code node: gold_js_calc [javascript]` in the coordinator timeline while its `T1` Parallel Branch shows the fallback `Toolkit call: gold_js_calc` envelope.)*
