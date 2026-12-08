# Wave 5C — V4 Pipeline & Execution Tree Web UI + Immediate `Stopping...` UI Feedback

**Date:** 2026-12-08  
**Scope:** `apps/elitea-web/` only (plus this Worker docs ledger) — zero edits to Wave 5A Web files (`useChatModelSettings.ts`, `useChatBoxModelSelection.ts`, `useChatBoxSend.helpers.ts`), Go Main, or Rust Worker/Runtime.  
**Visual Reference:** Approved `elitea_transcript_subagents_mockup_v4.html` layout & interaction contract paired with Wave 5B's structured wire schemas (`code_lifecycle_v1`, `code_result_v1`, `pipeline_node_v1`, `fanout_summary_v1`, `pipeline_state_v1`, and live `agent_on_transitional_edge` state snapshots).

---

## 1. Business Behaviour Ported vs. Deliberately Not Ported

| Area | Current Platform / V3 Behaviour Referenced | V4 Replatform Decision (`apps/elitea-web`) |
| --- | --- | --- |
| **Stop button latency** | Stop button waited on server/stream settle before disabling or changing label; double-clicks or Escape repeats could re-fire `stop()`. | `useChatStreamTransport.ts` sets `isStopping` synchronously on `stop()` (`useChatStreamTransport.ts:371`) until stream settle/terminal/non-409 failure; `UserInputFooter.tsx:111` and `PipelineControlStrip.tsx:22` immediately disable repeat clicks and display `"Stopping..."`. |
| **Pipeline composer & viewer steering** | V3 Transcript Viewer mounted `TranscriptSteerFooter` (`Steer` input + button) on all active runs; chat composer allowed steering POSTs mid-flight on active streams. | Pipelines do not support mid-flight steering. Composer suppresses steering targets when `isPipelineTarget === true` (`useChatBoxComposer.ts:139`), `ChatMessageList.tsx:146` blocks steering for `isPipeline \|\| inPipelineSubtree`, `SteeringMessages` is suppressed on pipeline runs, and `TranscriptViewerPane.tsx:342` renders `<PipelineControlStrip>` (zero `Steer` input/button in DOM). |
| **Reload metadata parity (F5)** | Only `code_debug_v1` and `fanout_v1` survived `ToolCallStepWire -> ToolActionDraft` conversion, causing V4 pipeline nodes and state to degrade after page reload. | `toolMetaExtract.ts:32`, `wire.ts:135-153`, `traceSteps.ts:83-84`, and `persistedPipelineFields` (`pipelineStateView.ts:154-172`) preserve `node_type`, `language`, `code_lifecycle_v1`, `code_result_v1`, `pipeline_node_v1`, `fanout_summary_v1`, `pipeline_state_v1`, `is_pipeline`, and `pipeline_nodes_v1` cleanly across F5 reload. |
| **Code nodes** | Emitted 3–4 noisy raw steps (`preparation`, `hydration`, `execution`, optional `debug export`) inline in timelines. | Pure selector `groupCodeNodeActions` (`codeNodeGrouping.ts:281`) folds lifecycle phases + sibling result + debug export into ONE `<CodeNodeRow>` (`CodeNodeRow.tsx:42`) with language, bounded JSON preview, inline `[phase] message` errors, and `<CodePhasesBreakdown>` inside `ToolModal` (`ToolModal.tsx:237`), leaving raw reducer `toolActions` untouched. |
| **Pipeline node taxonomy** | Generic flat tool rows hid LLM state deltas, routing hops, and transform runs. | Added `<PipelineLlmNodeRow>`, `<PipelineRouterRow>`, `<PipelineTransformGroup>` (collapsing 2+ adjacent `StateModifier`/`SplitOut`/`Aggregate` steps in-place while keeping standalone single transforms inline), and `Printer: <nodeName>` + `HITL pause` header in `<StaticPauseCard>` (`StaticPauseCard.tsx:79-96`). |
| **Map -> Reduce & State Inspector** | `Map` workers rendered fragmented cards; pure JSON pipeline outputs rendered unformatted Markdown/prose; no shared `State` tab existed. | Added unified `<MapReduceCard>` (`MapReduceCard.tsx:112`) supporting Parallel & Sequential modes, live bucket counters (`Completed`, `Running`, `Needs you`, `Failed`, `Remaining`), clickable worker transcript links, and built-in `Reduce` summary footer; added `<PipelineStateTree>` (`PipelineStateTree.tsx:31`) powering `<PipelineJsonAnswerCard>`, prose `Final state (N keys)` bar (`ApplicationAnswer.tsx`), and accessible WAI-ARIA `Execution \| State (N)` tabs (`PipelineViewerTabs.tsx:59`). |
| **Execution tree grouping** | Flat tree expanded every completed nested descendant and listed every Map worker individually at top level. | `buildBranchPlan` (`executionTreeGrouping.ts:68`) always shows Root + Tier 1 + active/urgent/selected branches, groups Map workers under ONE `<ExecutionTreeMapGroup>` (`ExecutionTreeMapGroup.tsx:44`), and collapses completed `tier >= 2` branches behind a per-parent `Show N completed` toggle. |

Deliberately **not ported**: any legacy fallback to client-side steering injection, unsanitized HTML rendering in state values, or floating V3 `SteeringMessages` over pipeline runs.

---

## 2. Changed & Added Paths

### Modified (`apps/elitea-web/`)
- `src/entities/message/lib/toolActions.ts`
- `src/entities/message/lib/traceSteps.ts`
- `src/entities/message/lib/wire.ts`
- `src/features/chat-input/lib/normalizeNewChatInputProps.ts`
- `src/features/chat-input/lib/normalizeNewChatInputProps.test.ts`
- `src/features/chat-input/ui/NewChatInput.tsx`
- `src/features/chat-input/ui/NewChatInput.types.ts`
- `src/features/chat-input/ui/UserInput.types.ts`
- `src/features/chat-input/ui/UserInputFooter.tsx`
- `src/features/chat-messages/lib/chatStreamReducer.ts`
- `src/features/chat-messages/lib/convertMessagesToChatHistory.ts`
- `src/features/chat-messages/lib/convertMessagesToChatHistory.types.ts`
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
- `src/widgets/chat-box/ui/ChatBox.layout.ts`
- `src/widgets/chat-box/ui/ChatBox.tsx`
- `src/widgets/chat-box/ui/ChatBoxComposer.tsx`
- `src/widgets/chat-box/ui/hooks/useChatBoxComposer.ts`
- `src/widgets/chat-box/ui/hooks/useChatBoxSend.ts`

### Added (`apps/elitea-web/` & docs)
- `src/entities/message/lib/toolMetaExtract.ts`
- `src/features/chat-input/ui/UserInputStopping.test.tsx`
- `src/features/chat-messages/lib/chatStreamPipelineFrames.ts`
- `src/features/chat-messages/lib/codeNodeGrouping.ts`
- `src/features/chat-messages/lib/executionTreeGrouping.ts`
- `src/features/chat-messages/lib/pipelineStateView.ts`
- `src/features/chat-messages/lib/pipelineTimelineItems.ts`
- `src/features/chat-messages/lib/stepNodeCategory.ts`
- `src/features/chat-messages/lib/transcriptPipelineRuns.ts`
- `src/features/chat-messages/lib/v4PipelineStateReload.test.ts`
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
| Oxlint | `npx oxlint -c .oxlintrc.json --deny-warnings` | Passed (`0` warnings, `0` errors across `7181` files, exit `0`) |
| §3.5 Budgets | `node scripts/check-budgets.mjs` | Passed (`OK — 8143 files` within file-length `<= 400`, props `<= 12`, effects `<= 3`, deps `<= 8`, slice public API, exit `0`) |
| Theme Gate | `node scripts/theme-gate.mjs --base <base>` | Passed (`10/10` gates PASS incl. `10-style-ratchet` exact base/head match and `7-brand-pack`, exit `0`) |
| Layer Cycles | `node scripts/check-layer-cycle.mjs` | Passed (`6537` modules, `28907` deps, `0` errors/warnings, exit `0`) |
| Dead Code | `node scripts/check-dead-code.mjs` | Passed (Knip `8266` project / `1853` entry files, `0` issues, exit `0`) |
| i18n Backfill | `node scripts/i18n-backfill.mjs --check` | Passed (`8603` keys across `5831` files / `10689` call sites, exit `0`) |
| TestID Namespace | `node scripts/check-testid-namespace.mjs` | Passed (`3605` static test IDs across `8137` files, exit `0`) |
| MSW Handlers | `npm run check-handlers` | Passed (`5` handler files verified, exit `0`) |
| Legacy Name Check | `node scripts/ci/check-legacy-runtime-name.mjs` | Passed (`25697` tracked files clean, exit `0`) |
| Production Build | `npm run build:app` | Passed (`vite build` built cleanly in `27.05s`, exit `0`) |
| Unit Tests (`vitest`) | `npm run test:unit` | Passed (`2236/2236` test files passed, `21656 passed \| 6 expected fail` (`21662` total, `0` skipped), `610.57s`, exit `0`) |
| Dependency Audit | `npm audit --omit=dev --json` | Pre-existing `4` high advisories (`dompurify`, `ws`, `engine.io-client`, `socket.io-client`); `0` dependencies modified or added |

Targeted Wave 5C specs added/updated:
- `src/features/chat-input/ui/UserInputStopping.test.tsx` (`3` tests): immediate `StopButton` disable & `"Stopping..."`, synchronous `isStopping` in `useChatStreamTransport`, pipeline `steeringTarget === null` suppression.
- `src/features/chat-messages/lib/v4PipelineStateReload.test.ts` (`3` tests): F5 reload metadata forwarding, live `agent_on_transitional_edge` + inertness when state absent, internal key filtering + pure JSON detection.
- `src/features/chat-messages/ui/chat-box/v4PipelineNodes.test.tsx` (`4` tests): collapsed `CodeNodeRow` without raw reducer mutation, missing `code_result_v1` / null output + `[phase]` error inline rendering, `LLMNode`/`Router`/adjacent `Transform` collapse incl. `Aggregate`, `StaticPauseCard` `Printer: <nodeName>` header with all 4 preserved testids.
- `src/features/chat-messages/ui/chat-box/v4PipelineTranscripts.test.tsx` (`4` tests): `PipelineStateTree` modes/filter/copy, pure JSON vs prose final state bar vs normal Markdown, unified `Map -> Reduce` card + worker click + `Reduce` footer, V4 Execution Tree depth grouping + zero-steering viewer + accessible tabs + inline guardrails.
- Updated `CalmTranscripts.test.tsx` and `ApplicationAnswerThinking.mapFrames.test.tsx` for V4 pipeline viewer and `Map -> Reduce` card semantics.

---

## 4. Performance, Durability, Resilience & Security Evidence

### Performance
- **Code & transform grouping at presentation edge:** `groupCodeNodeActions` (`codeNodeGrouping.ts:281`) and `buildBranchPlan` (`executionTreeGrouping.ts:68`) run memoized linear passes without mutating `toolActions` or reducer state. Proved by `v4PipelineNodes.test.tsx:17` and `v4PipelineTranscripts.test.tsx:138`.
- **Execution tree depth collapse & Map worker aggregation:** `buildBranchPlan` collapses completed `tier >= 2` branches behind per-parent expansion state and collapses all contiguous `Map` workers into ONE summary row (`ExecutionTreeMapGroup.tsx:44`), keeping tree DOM size O(active + tier1). Proved by `v4PipelineTranscripts.test.tsx:138`.
- **Inert state updates when unchanged:** `applyPipelineFrame` (`chatStreamPipelineFrames.ts:92`) returns early/inert when `response_metadata.state` is absent (`v4PipelineStateReload.test.ts:72`).

### Durability
- **F5 Reload parity:** `extractSemanticToolMeta` (`toolMetaExtract.ts:32`) forwards `node_type`, `language`, `code_lifecycle_v1`, `code_result_v1`, `pipeline_node_v1`, `fanout_summary_v1`, `pipeline_state_v1`, `is_pipeline`, and `pipeline_nodes_v1` across `wire.ts:135-153` and `persistedPipelineFields` (`pipelineStateView.ts:154-172`). Proved by `v4PipelineStateReload.test.ts:20`.
- **Terminal state preservation without prose inflation:** `ApplicationAnswer.tsx:153,236-251,372-382` decouples `hasPipelineState` from `hasTextContent` so pure-JSON / state-only pipeline answers render `<PipelineJsonAnswerCard>` and remain footer-accessible without falsely setting `hasSpeakableText`.

### Resilience
- **Immediate stop feedback & idempotent abort:** `useChatStreamTransport.ts:371` sets `isStopping = true` synchronously on `stop()`, cleared only on `detach()`, new `subscribeToRun()`, or non-409 terminal error; repeat clicks are blocked in `UserInputFooter.tsx:111` and `PipelineControlStrip.tsx:52`. Proved by `UserInputStopping.test.tsx:48,101`.
- **Degraded Code & Map frames:** `groupCodeNodeActions` and `CodeNodeRow.tsx:42` handle missing `code_result_v1`, `tool_output = null`, and failed phases (`[phase] message`) without throwing (`v4PipelineNodes.test.tsx:98`). `formatBoundedJsonPreview` bounds inline JSON previews (`CodeNodeRow.tsx:45`).
- **Accessible tab & disclosure semantics:** `PipelineViewerTabs.tsx:59-100` implements WAI-ARIA `role="tablist"`, `::after` `borderBlockEnd` active indicator, roving `tabIndex`, arrow/Home/End navigation, and omits fragile `aria-controls`. `ExecutionTreeMapGroup.tsx` / `<details>` use native/isolated containment.

### Security & §3a Assessment (`rules/security.md`)
- **Fail-closed pipeline zero-steering boundary:** Client-side steering is disabled across composer (`useChatBoxComposer.ts:139`), viewer (`TranscriptViewerPane.tsx:342` renders `<PipelineControlStrip>` with zero `<TranscriptSteerFooter>` controls), and dispatch (`ChatMessageList.tsx:146` checks `!targetRun.steerable || targetRun.isPipeline || targetRun.inPipelineSubtree`), with recursive ancestor propagation (`resolvesInPipeline` in `transcriptPipelineRuns.ts:141`). Proved by `UserInputStopping.test.tsx:154` and `v4PipelineTranscripts.test.tsx:138`.
- **Internal pipeline state redaction by default:** `isInternalStateKey` (`pipelineStateView.ts:53`) hides `__*`, `messages`, `chat_history`, `state_types`, `hitl_*`, `parallel_tasks`, `_pipeline_blocked` from default counts (`visibleStateKeyCount`) and `PipelineStateTree` until explicitly toggled (`v4PipelineStateReload.test.ts:118`, `v4PipelineTranscripts.test.tsx:22`).
- **Category Checklist (`rules/security.md`):**
  - *Trust boundaries & identity / AuthN / OAuth / PAT / Egress / SQL / RCE / Sandbox*: Not touched by this pure Web UI track (Go Main & Rust Worker untouched).
  - *Authorization (object level)*: No new routes; steering POST explicitly refused for pipeline & pipeline-subtree runs in UI composer & viewer; server-side enforcement remains in Main.
  - *Input parsing & amplification / XSS / Rendering*: Structured JSON rendered as escaped text nodes (`Typography` / `<pre>`) in `PipelineStateTree.tsx` & `CodeNodeRow.tsx`; Markdown prose still flows through existing `Markdown` sanitizer (`AnswerContent.tsx`); `formatBoundedJsonPreview` bounds inline preview strings.
  - *Secrets*: No tokens, keys, or host paths added (`npm audit` reported only 4 pre-existing high advisories; diff secret-scanned before commit).
  - *Cross-layer differentials*: Wire keys (`code_lifecycle_v1`, `code_result_v1`, `pipeline_node_v1`, `fanout_summary_v1`, `pipeline_state_v1`, `is_pipeline`, `pipeline_nodes_v1`) match Wave 5B JSON schemas.

---

## 5. Recovery Guarantee Matrix (§2 — Web/Browser)

| Component × Phase | Class | Enforcing Code (`path:line`) | Proving Test / Evidence |
| --- | --- | --- | --- |
| **Web/browser × Stream Stop (`stop()`)** | **I — Idempotent retry** | `useChatStreamTransport.ts:371`, `UserInputFooter.tsx:111`, `PipelineControlStrip.tsx:52` | `UserInputStopping.test.tsx:48,101` (synchronous `isStopping`, repeat clicks disabled) |
| **Web/browser × Reload (F5) Hydration** | **R — Resume** | `toolMetaExtract.ts:32`, `wire.ts:135-153`, `pipelineStateView.ts:154-172` | `v4PipelineStateReload.test.ts:20` (live + persisted schemas produce matching rows & state) |
| **Web/browser × Code Execution Display** | **R — Resume / F — Typed failure** | `codeNodeGrouping.ts:281`, `CodeNodeRow.tsx:42`, `CodePhasesBreakdown.tsx:48` | `v4PipelineNodes.test.tsx:17,98` (collapsed phases + `[phase] message` failure) |
| **Web/browser × Map -> Reduce Fan-out** | **R — Resume** | `MapReduceCard.tsx:112`, `ExecutionTreeMapGroup.tsx:44` | `v4PipelineTranscripts.test.tsx:77,138` (buckets + worker drilldown) |
| **Web/browser × Pipeline HITL Pause** | **R — Resume** | `PipelineViewerTabs.tsx:159`, `StaticPauseCard.tsx:79` | `v4PipelineNodes.test.tsx:213`, `v4PipelineTranscripts.test.tsx:138` |
| **Web/browser × Pipeline Steering Guard** | **F — Typed refusal (UI disabled)** | `useChatBoxComposer.ts:139`, `transcriptPipelineRuns.ts:141-170`, `ChatMessageList.tsx:146`, `TranscriptViewerPane.tsx:342` | `UserInputStopping.test.tsx:154`, `v4PipelineTranscripts.test.tsx:138` |

---

## 6. Fixtures & Honest Limitations / Follow-Ups

- **Fixtures:** All tests in `apps/elitea-web/` run against Vitest JSDOM/Node unit fixtures, MSW handlers, and synthetic Wave 5B JSON wire payloads (`code_lifecycle_v1`, `code_result_v1`, `pipeline_node_v1`, `fanout_summary_v1`, `pipeline_state_v1`).
- **Real-browser stack rehearsal:** Not run inside this Web-only worktree track (no Go Main / Rust Worker / Postgres / Docker Compose stack started or edited here). Visual alignment against `elitea_transcript_subagents_mockup_v4.html` was verified structurally via component tests, `theme-gate` token/ratchet verification, and `vite build`.
- **Follow-up:** Run an end-to-end Playwright acceptance rehearsal on the integrated Wave 5A + 5B + 5C disposable stack covering live pipeline SSE stop, F5 reload hydration, Map -> Reduce drill-down, and `State` tab inspection after merge integration.
