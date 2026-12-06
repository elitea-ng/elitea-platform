# `v3` Calm Transcripts & Subagents UX + Isolated Null-Origin HTML Preview (PR 3-A — 2026-12-04)

Date: 2026-12-04
Branch: `feat/w3a-calm-transcripts-ui`
Base: `58cc6329e`
Scope: Full-stack UI + trace projection changes across `apps/elitea-web` (`src/entities/message/`, `src/features/chat-messages/`, `src/widgets/chat-box/`, `src/shared/i18n/en.json`, `src/shared/ui/sub-agent-lane/`, unit/security tests, and E2E selector updates), `services/elitea-main` (`internal/infra/db/repos/agent_trace.go` bounded `display_target`/`loaded_skill`/`agent_type`/`fanout_v1` projection + `internal/api/v2/messagetraces/handler.go` zero-TOAST-on-new-rows legacy SQL fallback + unit/PostgreSQL integration tests), plus this source-mapping ledger. No Rust Worker changes, NATS changes, or database migrations touched.

---

## 1. Business Behaviour Taken from Current Platform / `v3` Spec vs Deliberately Not Ported

### Aligned / Implemented Across All Chat Modes
1. **Coordinator `thinking_step` Reload Persistence & Real Status Preservation** (`useConversationTraceSteps.ts:29`, `traceSteps.ts:159`, `toolActions.ts:158,295`, `traceStepDetail.tsx:37`):
   - Removed the `kind: 'tool_call'` filter in `useConversationTraceSteps.ts` and relaxed `isThinkingRow` in `traceSteps.ts` so coordinator-level `thinking_step` rows (without `parent_agent_name`) survive page reload alongside sub-agent `thinking_step` rows, deduplicated by `trace_step_id`.
   - `buildToolActions` (`toolActions.ts:295`) preserves real `error`, `cancelled`, `action_required`, `processing`, and `complete` statuses instead of hardcoding `complete`.
   - `TraceStepDetail` (`traceStepDetail.tsx:37`) hydrates `thinking` and `text` fields on demand via `GET /elitea_core/message_trace/{id}` when a collapsed reloaded `Thought for Ns` row is expanded.
2. **Chronological Calm Activity Rail** (`ApplicationAnswerThinking.tsx`, `ActionView.tsx`, `ThoughtBurstRow.tsx`, `SubAgentAccordion.tsx`, `PersistedMessageTrace.tsx`, `CloudSubAgents.tsx`):
   - Outer disclosure (`ApplicationAnswerThinking.tsx:245`): **`Worked for {{duration}}`** with 1s live elapsed ticking while streaming (`isStreaming`), settling cleanly to wall-clock duration once complete or reloaded.
   - Interleaved coordinator/sub-agent model reasoning bursts (`ThoughtBurstRow.tsx:54`): quiet collapsed **`Thought for {{duration}}`** rows expanding plain-text escaped reasoning (no `Inspect JSON` chrome).
   - Quiet single-line semantic step rows (`ActionView.tsx`, `stepCategory.ts`): zero raw tool names surfaced (`StepCategoryIcon` violet sparkle `✦` for skill/context operations): **`Loaded skill:`** / **`Loading skill:`** (`load_skill`), **`Loaded skill file:`** / **`Loading skill file:`** (`read_skill_file`, `load_skill_resource`), **`Executed skill code file:`** / **`Executing skill code file:`** (`run_skill_script`), **`Listed skills:`** / **`Listing skills:`** (`list_skills`), **`Loaded project context:`** / **`Loading project context:`** (`read_project_context`), **`Searched project context:`** (`search_project_context`), **`Listed project context:`** (`list_project_context`), **`MCP call:`**, and **`Toolkit call:`**, with status pill, concise target/summary (including plain-text `argsSummary` fallback for `CloudSubAgents`), and **`View details`** link.
   - Unified delegation rows (`SubAgentAccordion.tsx`): **`Spawning subagent:`**, **`Calling saved agent:`**, **`Calling saved pipeline:`**, and **`Message from:`** with clickable `↗` pill (`chat-subagent-open-transcript-pill`) and **`Open full transcript →`** inside expanded details.
   - Contiguous `2..16` sub-agent fan-outs grouped cleanly under **`Parallel · N concurrent runs`** or **`Map → Reduce · N items`** (`ApplicationAnswerThinking.tsx`, `CloudSubAgents.tsx`), while `> 16` same-worker `Map` runs keep status-bucket accordions (`ApplicationAnswerThinking.grouping.test.tsx`).
3. **Full-Height V3 3-Pane Workbench + Streamlined Execution Tree + Right-Side Transcript Viewer + Status Pill** (`transcriptRuns.ts`, `transcriptViewerContext.tsx`, `ExecutionTreeRail.tsx`, `TranscriptViewerPane.tsx`, `TranscriptViewerRows.tsx`, `TranscriptSteerFooter.tsx`, `RunsStatusPill.tsx`, `TranscriptWorkbenchShell.tsx`, `ChatBox.tsx`, `ChatBox.layout.ts`, `ChatMessageList.tsx`):
   - Hosted inside `TranscriptWorkbenchShell.tsx` + `ChatBox.tsx` + `ChatMessageList.tsx` so the parent composer, starter prompts, and **`Runs (N)`** / **`N running · M need you`** status pill remain strictly in the left chat column while `TranscriptViewerPane` (`Root` + `T1`–`T6` breadcrumbs, soft-washed `Completed`/`Running`/`Needs you`/`Failed` badges, singular/plural step counts without `—` placeholders, collapsed **`Task brief`**, hairline-divided `chat-transcript-steps-card` accordions with `View details` modal hydration including reloaded `traceStepId` steps, `Split view` / `Full view` toggle) and Linear-style nested `ExecutionTreeRail` (`268px`, recursive parent-child tree with vertical branch guides, 2-line rows `T{tier} · {kind}` + `Parallel · N`/`Cached`, left primary accent bar, zero box outline) span full workbench height on the right.
   - `TranscriptSteerFooter` (`TranscriptSteerFooter.tsx`) stays anchored at the bottom of `TranscriptViewerPane`: active while streaming & steerable, cleanly disabled with caption when completed/stopped.
   - Preserves existing `ChatHitlActions.tsx` (`SensitiveToolCard`, `AnswerQuestionsControl`), `StaticPauseCard.tsx`, `ChatBoxComposer`, and desktop-to-cloud offload (`SubAgentLaneCard`) untouched.
4. **Split `Input` | `Output` Modal + Artifact Chips** (`ToolModal.tsx`, `toolArtifactRefs.ts`):
   - `View details` opens lazy `ToolModal` with independent **`Input`** and **`Output`** copy buttons, `GET /elitea_core/message_trace/{id}` hydration, and clickable artifact chips (`toolArtifactRefs.ts:28,93`, capped at 16 refs) launching `.html` files into the isolated preview modal (`ToolModal.tsx:180,267`) or downloading binary artifacts.
   - `ThoughtBurstRow` (`ThoughtBurstRow.tsx:62,70`) invokes `useTraceStepDetail` only when expanded on a persisted `thinking_step` row lacking inline text.
5. **Isolated Null-Origin Inline HTML Mockup Preview** (`htmlPreview.helpers.ts`, `IsolatedHtmlPreview.tsx`, `HtmlPreviewModal.tsx`, `NormalAttachment.tsx`):
   - Wired for `.html`/`.htm`/`text/html` attachments and tool-output artifact chips inside a null-origin `<iframe sandbox="allow-scripts" referrerPolicy="no-referrer" srcDoc=...>`, prefixed with strict `<meta http-equiv="Content-Security-Policy" ...>` and bounded to `MAX_HTML_PREVIEW_BYTES = 2 MiB` with download-only fallback.
6. **Durable Trace Target & Reload Parity Across `elitea-main` + `elitea-web`** (`services/elitea-main/internal/infra/db/repos/agent_trace.go:38,1125-1142,1267-1445`, `services/elitea-main/internal/api/v2/messagetraces/handler.go:255-326,545-598`, `apps/elitea-web/src/entities/message/lib/{wire.ts,traceSteps.ts,toolActions.ts}`, `apps/elitea-web/src/features/chat-messages/lib/{stepCategory.ts,approvalBuckets.ts,thinkingBlocks.helpers.ts}`, `apps/elitea-web/src/features/chat-messages/ui/ToolModal.tsx`, `apps/elitea-web/src/features/chat-messages/ui/chat-box/{TranscriptWorkbenchShell.tsx,TranscriptViewerPane.tsx,TranscriptViewerRows.tsx,ApplicationAnswer.tsx}`):
   - **`agent_trace.go`**: Added `fanout_v1` to `currentAgentToolMetadataKeys`, bounded `normalizeCurrentAgentFanoutV1`, control-char stripping `sanitizeCurrentAgentDisplayText` (`<= 256` runes), and `extractCurrentAgentDisplayTarget` projecting `display_target`, `loaded_skill`, and `agent_type` ONLY for the 11 semantic/delegation tools (`load_skill`, `read_skill_file`, `load_skill_resource`, `run_skill_script`, `list_skills`, `read_project_context`, `load_project_context`, `search_project_context`, `list_project_context`, `spawn_agent`, `launch_capability`), always stamping `display_target` (including `""`) for those 11 tools so `listSteps` skips `tool_inputs` on all new rows while never leaking non-semantic tool inputs (`run_code`, `http_request`).
   - **`messagetraces/handler.go`**: Preserves the zero-TOAST invariant on all newly projected rows by guarding both SQL `fallback_target` and `fallback_agent_type` expressions with `COALESCE(jsonb_typeof(trace.attrs->'tool_meta'), '') <> 'object' OR NOT ((trace.attrs->'tool_meta') ? 'display_target')` before touching `trace.tool_inputs` (only legacy pre-fix rows evaluate the `LOWER(BTRIM(trace.tool_name))` + `jsonb_typeof` + `^0*[1-9][0-9]*$` fallback).
   - **Web reload hydration & balanced split-view**: Restores `display_target`, `loaded_skill`, `agent_type`, `fanout_v1` in `toolActions.ts` and `stepCategory.ts` (including `Called saved:` for `launch_capability`), stops fabricating `error: 'error'` in `traceSteps.ts` while still re-fetching full `Input`/`Output` on clicked error trace steps in `ToolModal.tsx`, uses prototype-safe (`Object.create(null)` + `Object.hasOwn`) `deriveSubAgentTypeByName` isolated from inner-tool `toolkit_type`, and balances `TranscriptWorkbenchShell`/`TranscriptViewerPane` grid fractions so main chat and split viewer stay readable alongside `ExecutionTreeRail` at `1280x800`.
7. **V3 Conformant Collapsible Timeline Rows, `"Subagent"` Label & Genuine Thinking Filter** (`agent_trace.go:808-812`, `messagetraces/handler.go:304-312`, `ActionView.tsx`, `SubAgentAccordion.tsx`, `ExecutionTreeRail.tsx`, `SubAgentLaneCard.tsx`, `transcriptRuns.ts`, `ApplicationAnswerThinking.tsx`, `en.json`):
   - Replaced `"Temporary"` with `"Subagent"` across subagent chips, lanes, and execution tree labels while preserving `"Saved Agent"` / `"Saved Pipeline"` distinctions.
   - Made `ActionView` rows collapsible inline (`>` chevron -> `<Collapse>` panel with deterministic `{duration} · {status} · {tool}` header, plain-text escaped output preview hydrated lazily via `useTraceStepDetail`, and explicit **`View details`** link opening split `ToolModal`).
   - Stamped `attrs["has_thinking"]` on persisted `thinking_step` rows (`agent_trace.go`, with zero-TOAST legacy SQL fallback `fallback_has_thinking` in `messagetraces/handler.go`) and omitted coordinator/subagent final-answer-only shells where `hasThinking === false` so non-thinking models never render fake `Thought for <1s>` rows while genuine intermediate/final reasoning bursts stay chronological.

### Live Steering Integration & Suppressed-Plumbing Behaviour
- **Live `Steer` Execution** (`ChatMessageList.tsx`, `TranscriptViewerPane.tsx:274`, `TranscriptSteerFooter.tsx:33-168`, `en.json`): `ChatMessageList` wires `onSteerRun` into `TranscriptWorkbenchShell` when `steering && projectId && isStreaming`, sending live mid-flight guidance through `queueSteering` with sanitized run names, syncing accepted items into `useChatSteeringStore`, and surfacing rejected/ended/rate-limited sends via inline `role="alert"` (`data-testid="chat-transcript-steer-error"`) in `TranscriptSteerFooter` while keeping the draft intact. Completed/non-steerable turns (`!isSteerable`, `TranscriptSteerFooter.tsx:60-104`) keep the footer anchored in a cleanly disabled read-only state with caption instead of vanishing.
- **Orchestrator Plumbing Suppression** (`stepCategory.ts:61`, `TranscriptViewerRows.tsx:108`, `transcriptRuns.ts:202`): Hides successful/settled orchestrator discovery/launch plumbing (`search_capabilities`, `describe_capability`, `spawn_agent`, `wait_agent`, `launch_capability`) from timeline and transcript step counts while preserving failed (`isError`/`status === 'error'`) and HITL-paused (`status === 'action_required'`) rows for operator visibility.
- **`Inspect JSON` Developer Chrome & Unsanitized HTML Rendering**: Never ported `dangerouslySetInnerHTML`, unsandboxed iframes (`allow-same-origin`), raw `JSON` noise on reasoning bursts, or legacy non-token CSS/colors. All styling uses `theme.vars.palette.role.*`, `theme.vars.shape.*`, and spacing scale `[0, 0.5, 1, 1.5, 2, 3, 4]`.

---

## 2. Changed Paths

### Modified Files
- `apps/elitea-web/src/entities/message/lib/wire.ts`
- `apps/elitea-web/src/entities/message/lib/traceSteps.ts`
- `apps/elitea-web/src/entities/message/lib/toolActions.ts`
- `apps/elitea-web/src/entities/message/lib/traceSteps.test.ts`
- `apps/elitea-web/src/entities/message/lib/toolActions.test.ts`
- `apps/elitea-web/src/features/chat-messages/lib/approvalBuckets.ts`
- `apps/elitea-web/src/features/chat-messages/lib/persistedMemberThinking.test.ts`
- `apps/elitea-web/src/features/chat-messages/lib/stepCategory.ts`
- `apps/elitea-web/src/features/chat-messages/lib/thinkingBlocks.helpers.ts`
- `apps/elitea-web/src/features/chat-messages/model/transcriptViewerContext.tsx`
- `apps/elitea-web/src/features/chat-messages/model/useConversationTraceSteps.ts`
- `apps/elitea-web/src/features/chat-messages/model/traceStepDetail.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/ActionView.test.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/ActionView.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/ToolModal.test.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/ToolModal.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/ToolModalPane.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/attachments/NormalAttachment.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/sub-agent-section/SubAgentAccordion.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswer.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswer.styles.ts`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswerThinking.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ChatMessageList.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ChatMessageList.types.ts`
- `apps/elitea-web/src/widgets/chat-box/ui/ChatBox.layout.ts`
- `apps/elitea-web/src/widgets/chat-box/ui/ChatBox.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/CloudSubAgents.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/PersistedMessageTrace.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswer.test.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswerThinking.test.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/CloudSubAgents.test.tsx`
- `apps/elitea-web/src/features/workspace/ui/SubAgentLanes.test.tsx`
- `apps/elitea-web/src/pages/pipelines/ui/PipelineTestChatCodeDebug.test.tsx`
- `apps/elitea-web/e2e/streaming/chat.tail-trace-steps.spec.ts`
- `apps/elitea-web/e2e/streaming/chat.tail-artifacts-read-file.spec.ts`
- `apps/elitea-web/e2e/streaming/chat.toolkit.spec.ts`
- `apps/elitea-web/src/shared/i18n/en.json`
- `apps/elitea-web/src/shared/ui/sub-agent-lane/SubAgentLaneCard.tsx`
- `services/elitea-main/internal/api/v2/messagetraces/handler.go`
- `services/elitea-main/internal/api/v2/messagetraces/messagetraces_postgres_integration_test.go`
- `services/elitea-main/internal/infra/db/repos/agent_trace.go`
- `services/elitea-main/internal/infra/db/repos/agent_trace_test.go`

### Added Files
- `services/elitea-main/internal/api/v2/messagetraces/handler_test.go`
- `apps/elitea-web/src/features/chat-messages/lib/stepCategory.ts`
- `apps/elitea-web/src/features/chat-messages/lib/thinkingBlocks.helpers.ts`
- `apps/elitea-web/src/features/chat-messages/lib/toolArtifactRefs.ts`
- `apps/elitea-web/src/features/chat-messages/lib/transcriptRuns.ts`
- `apps/elitea-web/src/features/chat-messages/model/transcriptViewerContext.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/attachments/htmlPreview.helpers.ts`
- `apps/elitea-web/src/features/chat-messages/ui/attachments/IsolatedHtmlPreview.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/attachments/HtmlPreviewModal.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/attachments/IsolatedHtmlPreview.test.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/CalmActivity.styles.ts`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/StepCategoryIcon.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ThoughtBurstRow.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ExecutionTreeRail.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/TranscriptSteerFooter.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/TranscriptViewerPane.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/TranscriptViewerRows.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/RunsStatusPill.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/TranscriptWorkbenchShell.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/AnswerAttachments.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/AnswerAttachments.test.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswer.types.ts`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswer.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ChatMessageList.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/attachments/MessageAttachmentList.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/attachments/NormalAttachment.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/CalmTranscripts.test.tsx`
- `services/elitea-worker-rust/docs/source-mapping/calm-transcripts-subagents-ui-20261204.md` (this doc)
- `services/elitea-worker-rust/docs/source-mapping/README.md`

---

## 3. §1 Enforced Properties (Performance / Durability / Resilience / Security)

| Property | Mechanism (`path:line`) | Proving Test | Measured Result |
| --- | --- | --- | --- |
| **Performance** | `handler.go:259-299` guards legacy SQL fallback with `COALESCE(jsonb_typeof(trace.attrs->'tool_meta'), '') <> 'object' OR NOT ((trace.attrs->'tool_meta') ? 'display_target')` and `agent_trace.go:1125` always stamps `display_target` (including `""`) for semantic tools so newly projected rows never detoast heavy TOASTed `tool_inputs`; `ToolModal` remains lazy-mounted (`ActionView.tsx:24,297`) so zero `CodeMirror`/modal trees serialize closed tool payloads; `ThoughtBurstRow.tsx:62,70` only invokes `useTraceStepDetail` when `expanded && inlineText === ''`; `ToolModal.tsx:180` memoizes `previewSource` over primitive `[projectId, previewBucket, previewFilePath]` so parent updates do not cancel/refetch `HtmlPreviewModal` (`HtmlPreviewModal.tsx:92`); `useTranscriptViewer` splits memo deps (`transcriptViewerContext.tsx:87`) within `hook-deps <= 8` budget; `check-budgets.mjs` enforces §3.5 limits. | `TestTraceListingLegacyDisplayTargetFallbackAndNoDetoast`; `ActionView.test.tsx:82`; `IsolatedHtmlPreview.test.tsx`; `CalmTranscripts.test.tsx`; `node scripts/check-budgets.mjs`. | Real PostgreSQL `listSteps` keeps `display_target: ""` without detoasting `tool_inputs` on sentinel rows; `7963` files pass all §3.5 budgets; 50 closed tool rows cause `0` `toJSON` serializations, `0` eager trace fetches, and `0` redundant artifact refetches. |
| **Durability** | Go trace projector (`agent_trace.go:1378-1445`) persists sanitized `<=256`-rune `display_target`, `loaded_skill`, `agent_type`, and allowlisted `fanout_v1` in bounded `attrs` (`<= 8 KiB`); `handler.go` fills legacy pre-PR rows on read; coordinator `thinking_step` reload retention & `trace_step_id` deduplication (`traceSteps.ts:104,131,159`; `useConversationTraceSteps.ts:29`); real terminal/error/processing/action_required status retention (`toolActions.ts:158,295`); `Worked for` / `Thought for` reload hydration via `GET /elitea_core/message_trace/{id}` (`traceStepDetail.tsx:64`); multi-turn legacy run-ID disambiguation (`transcriptRuns.ts`). | `TestCurrentAgentTraceDisplayTargetAndFanoutPersistence`; `TestMergeFallbackDisplayTarget`; `traceSteps.test.ts`; `toolActions.test.ts`; `persistedMemberThinking.test.ts`; `CalmTranscripts.test.tsx`. | Reloaded skill/file/script/context targets, `Called saved:` rows, coordinator reasoning, and failed/cancelled/running steps retain identity, real status, and lazy detail hydration across reloads without duplication. |
| **Resilience** | HTML preview hard-capped at `MAX_HTML_PREVIEW_BYTES = 2 * 1024 * 1024` (`htmlPreview.helpers.ts:5,82,120`; `HtmlPreviewModal.tsx:44`) with download-only fallback; artifact chip extraction bounded to 16 refs (`toolArtifactRefs.ts:93`); heterogeneous `> 16` contiguous `sub` fan-outs group cleanly without trailing splits (`ApplicationAnswerThinking.tsx`); live `Steer` control gated by `steering && projectId && isStreaming && activeRun.steerable` (`ChatMessageList.tsx`, `TranscriptSteerFooter.tsx:53-104`) with inline `role="alert"` error surfacing (`TranscriptSteerFooter.tsx:150-158`) and disabled anchored footer when finished. | `IsolatedHtmlPreview.test.tsx`; `ApplicationAnswerThinking.grouping.test.tsx`; `CalmTranscripts.test.tsx` (`steer rejection errors`). | Oversized HTML (`> 2 MiB`) renders `html-preview-fallback` download card without mounting `iframe`; >16 same-name sub-agents collapse to 4 status accordions; refused steering preserves draft and renders `role="alert"`. |
| **Security (§3a)** | **`W3A-UI-01`, `W3A-UI-02` & `W3A-UI-03` hardening**: Null-origin `<iframe sandbox="allow-scripts" referrerPolicy="no-referrer">` strictly omitting `allow-same-origin`/`allow-forms`/`allow-popups`/`allow-top-navigation`/`allow-modals` (`htmlPreview.helpers.ts:12`; `IsolatedHtmlPreview.tsx:82`); `srcDoc` uses non-backtracking linear-time `<head>` prefix check (`SAFE_HEAD_PREFIX_RE` with single `\s` delimiter, rejecting pseudo-tags/quoted attrs/comments cleanly) and injects strict meta CSP including `base-uri 'none'` (`htmlPreview.helpers.ts:19,25,86`) while rejecting NUL bytes and unsupported binary MIME types (`isSupportedHtmlBlob`, `HtmlPreviewModal.tsx`, `IsolatedHtmlPreview.tsx`); shared `isSafeArtifactFilepath` (`toolArtifactRefs.ts:28`, `NormalAttachment.tsx:96,123,166`) rejects control chars, backslashes, raw `.` / `..`, and encoded `%2f`/`%2e`/`%5c` traversal across preview, download, and canvas routing; untrusted model/subagent/trace text stays plain-text escaped via React text interpolation. | `IsolatedHtmlPreview.test.tsx`; `ToolModal.test.tsx:272`; `CalmTranscripts.test.tsx`; `npm run theme-gate -- --base`. | `sandbox === 'allow-scripts'`, `base-uri 'none'` + CSP injected ahead of adversarial preambles, `60k`-space `<head` completes in `<100ms`, `%2e%2e`/`..`/`\`/`\0` artifact refs dropped, `<script>`/`<img onerror style=...>` payloads escaped as text nodes. |

---

## 4. §2 Recovery Guarantees (Phase × Component)

All touched paths are pure client UI (`Web/browser`) reading durable `Main` / `PostgreSQL` checkpoints and trace projections; zero `L` (Lost) rows introduced:

| Component × Phase | Class | Code (`path:line`) | Proving Evidence |
| --- | --- | --- | --- |
| `Main` / `PostgreSQL` × trace projection & listSteps read | **R — Resume** | `services/elitea-main/internal/infra/db/repos/agent_trace.go:1125-1142,1378-1445`, `services/elitea-main/internal/api/v2/messagetraces/handler.go:255-326,567-598` | `agent_trace_test.go` (`TestCurrentAgentTraceDisplayTargetAndFanoutPersistence`), `handler_test.go`, `messagetraces_postgres_integration_test.go` (`TestTraceListingLegacyDisplayTargetFallbackAndNoDetoast`). |
| `Web/browser` × model call (reasoning burst reload) | **R — Resume** | `useConversationTraceSteps.ts:29`, `traceSteps.ts:159`, `ThoughtBurstRow.tsx:62,70` | `traceSteps.test.ts`, `persistedMemberThinking.test.ts`, `CalmTranscripts.test.tsx` (reload hydrates coordinator `thinking_step` via `GET /elitea_core/message_trace/{id}`). |
| `Web/browser` × tool call / HITL pause / fan-out reload | **R — Resume** | `toolActions.ts:295`, `transcriptRuns.ts:149,257`, `ApplicationAnswerThinking.tsx`, `approvalBuckets.ts:196` | `toolActions.test.ts`, `ApplicationAnswerThinking.grouping.test.tsx`, `CalmTranscripts.test.tsx`. |
| `Web/browser` × output delivery / HTML artifact preview | **I — Idempotent / F — Typed failure** | `IsolatedHtmlPreview.tsx:53`, `HtmlPreviewModal.tsx:44` | `IsolatedHtmlPreview.test.tsx` (2 MiB limit falls back deterministically to download card). |

---

## 5. Verification Results (Observed)

All Go checks run inside `services/elitea-main/` (`ELITEA_TEST_DATABASE_URL` pointing at ephemeral `postgres:17`):
- `go test -race -v -count=1 ./internal/infra/db/repos -run 'TestCurrentAgentTrace|DisplayTarget|Fanout|Thinking'`: **PASS** (`3.953s`, 0 skipped).
- `go test -race -v -count=1 ./internal/api/v2/messagetraces/...`: **PASS** (`1.748s`, all 10 unit + PostgreSQL integration tests passed, 0 skipped).
- `go vet ./internal/infra/db/repos/... ./internal/api/v2/messagetraces/...`: **PASS** (exit `0`).

All Web checks run inside `apps/elitea-web/` with Node `v24.19.0` (`PATH="/opt/homebrew/opt/node@24/bin:$PATH"`):

- `npm run typecheck`: **0 errors** (exit `0`).
- `npm run lint -- --deny-warnings`: **0 warnings, 0 errors** across `7058` files (`212` rules, exit `0`).
- `node scripts/check-budgets.mjs`: **OK** (`7963` files within §3.5 budgets).
- `node scripts/check-testid-namespace.mjs`: **OK** (`3519` statically resolved test IDs in one namespace across `7957` files).
- `node scripts/i18n-backfill.mjs --check`: **OK** (`8496` keys in `en.json`, `0` drift / `0` missing literals across `5689` source files).
- `node scripts/check-stale-disclosure.mjs`: **OK** (`10` claims, `10` probes).
- `node scripts/check-layer-cycle.mjs`: **OK** (`6382` modules, `28294` dependencies, `0` errors/warnings).
- `node scripts/check-dead-code.mjs`: **OK** (Knip `0` unused exports/files across `8082` project / `1777` entry files).
- `npx vitest run` (full repository Vitest run across all projects, including `EditApplication.test.tsx`, `PipelineTestChatCodeDebug.test.tsx`, `ActionView.test.tsx`, and `CalmTranscripts.test.tsx` single-tree composer persistence): **2313 test files passed (2313)**, **22510 passed | 6 expected fail | 1 skipped (22517)** (`0` unexpected failures).
- `npm audit --omit=dev`: reported **4 pre-existing high advisories** (`dompurify <=3.4.18` × 2, `ws 8.0.0 - 8.22.2` / `engine.io-client` / `socket.io-client` × 2); `0` new dependencies added (`package.json` and `package-lock.json` unmodified).
- Secret scan (`git diff | grep -iE ...`): **`SECRET_SCAN_CLEAN`**.

### Fixtures & Live Browser Rehearsal (`w3arehearse`, `2026-12-06`)
- **Vitest / MSW fixtures**: Created programmatically in unit/component tests (`AnswerAttachments.test.tsx`, `CalmTranscripts.test.tsx`, `IsolatedHtmlPreview.test.tsx`, `ActionView.test.tsx`).
- **Post-fix Web checks (`e7be9d0e3`, Node `v24.19.0`)**: `tsc --noEmit` (`0`), `oxlint --deny-warnings` (`7060` files, `0` warnings/errors), `check-budgets` (`7965` files OK), `i18n-backfill --check` (`8496` keys), `check-testid-namespace` (`3520` IDs), `check-stale-disclosure`, `check-layer-cycle` (`6383` modules), `check-dead-code` (`8084` files), `check-handlers`, and 6 targeted Vitest suites (`89/89` passed).
- **Rehearsal images & §3b binary/bundle verification (zero mocks; `verify-profile: 50 passed, 0 failed`)**:
  - `ghcr.io/elitea-ng/elitea-main:w3a-rehearse` (`sha256:ed38e571e3bea642cb98b4c74f8760cb5163639c68e1a39ac6d4013b3f406671`; extracted `/elitea-main` sha256 `4bd78843f31b0816bb3a30f812ec4c60854c558cada283d8aa0dae9441a9db22`; verified `display_target`, `has_thinking`, `fallback_has_thinking`, `ensureSystemAttachmentBucket`).
  - `ghcr.io/elitea-ng/elitea-web:w3a-rehearse` (`sha256:7edeb3d27c52c7703e4ec3999d5d83a3eef2d31fc9b9a097f368932257c4354c`; extracted `spa/assets/index-CCli0aMV.js` sha256 `51e83091dd4b27103810a684549b85dec957e91149247ddf653bf50824681121`; verified `attachment-preview-html`, `display_target`, `Executed skill code file:`, `Called saved:`, `View details`, `Subagent`, `has_thinking`; `LEGACY_TOGGLE_MATCHES=0` for legacy `Skills Builder` / `Project Context Builder`).
  - `ghcr.io/elitea-ng/elitea-worker-rust:w3a-rehearse` (`sha256:2284d7b65329a44d492279389e4918c82d9341b9bf6f78e4203e76d2bba73ed2`; extracted binary sha256 `1308b143eaeaa2049f866b1025caadedc359f2c14c80a498dc5e7b61de26dd44`; local Docker Desktop 16 GiB VM built throwaway `w3a-rehearse` with `lto = false` / `codegen-units = 16` + `CARGO_BUILD_JOBS=2` — `Cargo.toml` on all PR branches remains unmodified).
- **Live Browser Scenarios (`http://w3arehearse.localhost:18540/app/`, `1280x800`, Project `1`):**
  - **Scenario A (Reload Chats `24` & `13`)**: Persisted semantic labels (`Loaded skill: w3a-multi-artifact-skill`, `Loaded skill file: references/guide.md`, `Executed skill code file: scripts/generate_artifacts.py`), zero empty `Thought for <1s>` duplicates, collapsible `ActionView` rows expanding `{duration} · {status} · {tool}` + JSON preview + `View details` -> `ToolModal`, `"Subagent"` badge (`0` `"Temporary"`), balanced 2-pane `TranscriptWorkbenchShell` + `ExecutionTreeRail`.
  - **Scenario B1 (Chat `26` `27d4c9e2-...`, `global.openai.gpt-5.6-luna` smoke)** & **Scenario B2 (Chat `27` `1bb1f49f-...`, natural language — zero tool/script names)**: Both executed Turn 1 -> pinned `w3a-multi-artifact-skill` -> chained Turn 2 (`summarize_inputs.py` -> `avg_score: 96.0`) -> hard reload preserving V3 labels and stripped read-only cards (`chart.png`, `dashboard.html`, `metrics.json`, `chained_summary.json`; `0` Remove buttons). Clicking `Preview HTML` opened `<iframe data-testid="html-preview-iframe" sandbox="allow-scripts">` (opaque null origin; parent document unreadable; parent nginx CSP blocked inline `<script>` inside `srcDoc`, leaving `"checking isolation..."` fail-closed). *(Live note: assistant attachment cards rendered after reload/sync because live SSE frames omit `attachment_message` items and step `output` loads lazily; see Follow-Up 5.)*
  - **Scenario C (Chat `29` `daf9753e-...`, `eu.anthropic.claude-sonnet-4-6` natural language)**: `Parallel · 2 concurrent runs` rendered `Spawned` `Skills Inspector` & `Agents Inspector` with `"Subagent"` badge (`0` `"Temporary"`), balanced `TranscriptViewerPane` + `ExecutionTreeRail`, expanded `Thought for <1s>` in child lane, and persisted across hard reload. *(Saved-agent `launch_capability` `Called saved: agent #2` returned `DELEGATION_GRANT_INVALID` on existing Project 1 fixture; tracked outside PR 3-A.)*
  - **Scenario D (Chat `30` `ab4a0594-...`, `global.openai.gpt-5.6-luna`, combined `elitea_builder` natural language)**: Single `Elitea MCP Tools` toggle (`0` legacy builder toggles); created Project 1 skill `2` (`w3a-builder-live-check`, `"Wave 3A Builder Live Check"`), verified across hard reload and in Workshop -> Skills (`/app/skills/all/2`).
- **Gateway LLM Token Totals across B1+B2+C+D (`gateway.llm_request_logs`, `>= 2026-12-06T12:34:00Z`)**:
  - `global.openai.gpt-5.6-luna`: `29` calls, `105,875` prompt / `2,678` completion / `44,652` cache_read / `60,939` cache_write tokens (`36,324` ms).
  - `eu.anthropic.claude-sonnet-4-6`: `7` calls, `43,182` prompt / `8,983` completion tokens (`68,301` ms).
  - `eu.anthropic.claude-haiku-4-5-20251001-v1:0` (brief/goal checks): `18` calls, `16,462` prompt / `3,911` completion tokens (`29,261` ms).
- **Teardown**: `w3arehearse` torn down cleanly via `stack.sh down --name w3arehearse --volumes` (`0` remaining containers/volumes).

---

## 6. Follow-Ups (Polishing Phase)
1. **Subagent Code Execution (`run_code` / `run_skill_script`)**: Enable gated subagent access under explicit monotonic parent `SubAgentGrant` + `UntrustedSkillScriptGate` confirmation bubbling in `agent-runtime` / `elitea-worker-rust` (`child.rs`, `ordinary.rs`).
2. **Cross-Provider Intermediate Thinking Summaries**: Route OpenAI GPT-5.x/o-series tool-calling turns via `/llm/v1/responses` with `reasoning: { effort, summary: "auto" }` (plus Gemini `include_thoughts` and Bedrock/Anthropic thinking defaults enabled on orchestrator chats) so intermediate `Thought for <time>` bursts populate across providers.
3. **Air-Gapped Sandbox Warm Container Pool**: Pre-warm idle gVisor/CPython sandboxes in `elitea-sandbox-supervisor` to cut `run_code` / `run_skill_script` cold-start latency (~6–7s) to sub-second.
4. **Live Stream Settlement Refresh for Assistant Attachments**: Invalidate/refetch conversation messages on SSE completion (or emit settled `attachment_message` items over stream settlement) so generated skill-output cards appear immediately before reload.
5. **Saved-Agent Delegation Grant Fixture / Serialization Investigation**: Investigate `DELEGATION_GRANT_INVALID` (`admitted delegation grant payload is malformed JSON`) observed when calling pre-seeded saved agent `w3a-saved-analyst-openai` via dynamic `launch_capability`.
