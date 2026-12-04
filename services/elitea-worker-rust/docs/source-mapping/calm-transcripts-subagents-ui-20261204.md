# `v3` Calm Transcripts & Subagents UX + Isolated Null-Origin HTML Preview (PR 3-A — 2026-12-04)

Date: 2026-12-04
Branch: `feat/w3a-calm-transcripts-ui`
Base: `58cc6329e`
Scope: Pure `apps/elitea-web` Phase-1 UI/UX overhaul (`src/entities/message/`, `src/features/chat-messages/`, `src/shared/i18n/en.json`, unit/security tests, and E2E selector updates) plus this source-mapping ledger. No Go Main, Rust Worker, NATS, or database migrations touched.

---

## 1. Business Behaviour Taken from Current Platform / `v3` Spec vs Deliberately Not Ported

### Aligned / Implemented Across All Chat Modes
1. **Coordinator `thinking_step` Reload Persistence & Real Status Preservation** (`useConversationTraceSteps.ts:29`, `traceSteps.ts:159`, `toolActions.ts:295`, `traceStepDetail.tsx:37`):
   - Removed the `kind: 'tool_call'` filter in `useConversationTraceSteps.ts` and relaxed `isThinkingRow` in `traceSteps.ts` so coordinator-level `thinking_step` rows (without `parent_agent_name`) survive page reload alongside sub-agent `thinking_step` rows, deduplicated by `trace_step_id`.
   - `buildToolActions` (`toolActions.ts:295`) preserves real `error`, `cancelled`, `action_required`, `processing`, and `complete` statuses instead of hardcoding `complete`.
   - `TraceStepDetail` (`traceStepDetail.tsx:37`) hydrates `thinking` and `text` fields on demand via `GET /elitea_core/message_trace/{id}` when a collapsed reloaded `Thought for Ns` row is expanded.
2. **Chronological Calm Activity Rail** (`ApplicationAnswerThinking.tsx`, `ActionView.tsx`, `ThoughtBurstRow.tsx`, `SubAgentAccordion.tsx`, `PersistedMessageTrace.tsx`, `CloudSubAgents.tsx`):
   - Outer disclosure (`ApplicationAnswerThinking.tsx:245`): **`Worked for {{duration}}`** with 1s live elapsed ticking while streaming (`isStreaming`), settling cleanly to wall-clock duration once complete or reloaded.
   - Interleaved coordinator/sub-agent model reasoning bursts (`ThoughtBurstRow.tsx:54`): quiet collapsed **`Thought for {{duration}}`** rows expanding plain-text escaped reasoning (no `Inspect JSON` chrome).
   - Quiet single-line semantic step rows (`ActionView.tsx`, `stepCategory.ts`): **`Loaded project context:`** (`read_project_context`, `search_project_context`, `list_project_context`), **`Loaded skill:`** (`load_skill`, `read_skill_file`, `run_skill_script`), **`MCP call:`**, and **`Toolkit call:`** with `StepCategoryIcon`, status pill, concise summary, and **`View details`** link.
   - Unified delegation rows (`SubAgentAccordion.tsx`): **`Spawning subagent:`**, **`Calling saved agent:`**, **`Calling saved pipeline:`**, and **`Message from:`** with clickable `↗` pill (`chat-subagent-open-transcript-pill`) and **`Open full transcript →`** inside expanded details.
   - Contiguous `2..16` sub-agent fan-outs grouped cleanly under **`Parallel · N concurrent runs`** or **`Map → Reduce · N items`** (`ApplicationAnswerThinking.tsx`, `CloudSubAgents.tsx`), while `> 16` same-worker `Map` runs keep status-bucket accordions (`ApplicationAnswerThinking.grouping.test.tsx`).
3. **Streamlined Execution Tree + Right-Side Transcript Viewer + Status Pill** (`transcriptRuns.ts`, `transcriptViewerContext.tsx`, `ExecutionTreeRail.tsx`, `TranscriptViewerPane.tsx`, `RunsStatusPill.tsx`, `TranscriptWorkbenchShell.tsx`, `ChatMessageList.tsx:183`):
   - Hosted platform-wide inside `ChatMessageList.tsx` (`Root` + `T1`–`T6` tiers, nested `Application` / `Pipeline` / ephemeral runs, call-stack breadcrumb, single-line metadata bar `Tier | Kind | Model | Duration | Steps | Usage`, collapsed **`Task brief`**, `Split view` / `Full view` toggle, child transcript jump links, and live footer **`Runs (N)`** + **`N running · M need you`** status pill).
   - Preserves existing `ChatHitlActions.tsx` (`SensitiveToolCard`, `AnswerQuestionsControl`), `StaticPauseCard.tsx`, and `ChatBoxComposer` untouched.
4. **Split `Input` | `Output` Modal + Artifact Chips** (`ToolModal.tsx`, `toolArtifactRefs.ts`):
   - `View details` opens lazy `ToolModal` with independent **`Input`** and **`Output`** copy buttons, `GET /elitea_core/message_trace/{id}` hydration, and clickable artifact chips (`toolArtifactRefs.ts:93`, capped at 16 refs) launching `.html` files into the isolated preview modal or downloading binary artifacts.
5. **Isolated Null-Origin Inline HTML Mockup Preview** (`htmlPreview.helpers.ts`, `IsolatedHtmlPreview.tsx`, `HtmlPreviewModal.tsx`, `NormalAttachment.tsx`):
   - Wired for `.html`/`.htm`/`text/html` attachments and tool-output artifact chips inside a null-origin `<iframe sandbox="allow-scripts" referrerPolicy="no-referrer" srcDoc=...>`, prefixed with strict `<meta http-equiv="Content-Security-Policy" ...>` and bounded to `MAX_HTML_PREVIEW_BYTES = 2 MiB` with download-only fallback.

### Deliberately Not Ported / Phase-2 Deferred
- **Interactive `Steer` Backend Execution (Phase 2)**: `TranscriptViewerPane.tsx` intentionally gates the `Steer` input behind `viewer.onSteerRun && activeRun.steerable` so Phase-1 users never see a dead/broken steer box when backend worker steering is absent.
- **`Inspect JSON` Developer Chrome & Unsanitized HTML Rendering**: Never ported `dangerouslySetInnerHTML`, unsandboxed iframes (`allow-same-origin`), raw `JSON` noise on reasoning bursts, or legacy non-token CSS/colors. All styling uses `theme.vars.palette.role.*`, `theme.vars.shape.*`, and spacing scale `[0, 0.5, 1, 1.5, 2, 3, 4]`.

---

## 2. Changed Paths

### Modified Files
- `apps/elitea-web/src/entities/message/lib/wire.ts`
- `apps/elitea-web/src/entities/message/lib/traceSteps.ts`
- `apps/elitea-web/src/entities/message/lib/toolActions.ts`
- `apps/elitea-web/src/entities/message/lib/traceSteps.test.ts`
- `apps/elitea-web/src/entities/message/lib/toolActions.test.ts`
- `apps/elitea-web/src/features/chat-messages/lib/persistedMemberThinking.test.ts`
- `apps/elitea-web/src/features/chat-messages/model/useConversationTraceSteps.ts`
- `apps/elitea-web/src/features/chat-messages/model/traceStepDetail.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/ActionView.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/ToolModal.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/ToolModal.test.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/attachments/NormalAttachment.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/sub-agent-section/SubAgentAccordion.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswer.styles.ts`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswerThinking.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ChatMessageList.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/CloudSubAgents.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/PersistedMessageTrace.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswer.test.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswerThinking.test.tsx`
- `apps/elitea-web/src/pages/pipelines/ui/PipelineTestChatCodeDebug.test.tsx`
- `apps/elitea-web/e2e/streaming/chat.tail-trace-steps.spec.ts`
- `apps/elitea-web/e2e/streaming/chat.tail-artifacts-read-file.spec.ts`
- `apps/elitea-web/e2e/streaming/chat.toolkit.spec.ts`
- `apps/elitea-web/src/shared/i18n/en.json`

### Added Files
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
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/TranscriptViewerPane.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/RunsStatusPill.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/TranscriptWorkbenchShell.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/CalmTranscripts.test.tsx`
- `services/elitea-worker-rust/docs/source-mapping/calm-transcripts-subagents-ui-20261204.md` (this doc)
- `services/elitea-worker-rust/docs/source-mapping/README.md`

---

## 3. §1 Enforced Properties (Performance / Durability / Resilience / Security)

| Property | Mechanism (`path:line`) | Proving Test | Measured Result |
| --- | --- | --- | --- |
| **Performance** | `ToolModal` remains lazy-mounted (`ActionView.tsx:22,249`) so zero `CodeMirror`/modal trees serialize closed tool payloads; `ThoughtBurstRow.tsx:73` only invokes `useTraceStepDetail` when `expanded && inlineText === ''`; `useTranscriptViewer` splits memo deps (`transcriptViewerContext.tsx:87`) within `hook-deps <= 8` budget; `check-budgets.mjs` enforces file length `<= 400`, hook deps `<= 8`, component props `<= 12`, slice public API `<= 20`. | `ActionView.test.tsx:82`; `CalmTranscripts.test.tsx` (`hydrates reloaded coordinator Thought for Ns lazily`); `node scripts/check-budgets.mjs`. | `7961` files pass all §3.5 budgets; 50 closed tool rows cause `0` `toJSON` serializations and `0` trace fetches until clicked. |
| **Durability** | Coordinator `thinking_step` reload retention & `trace_step_id` deduplication (`traceSteps.ts:104,131,159`; `useConversationTraceSteps.ts:29`); real terminal/error status retention (`toolActions.ts:295`); `Worked for` / `Thought for` reload hydration via `GET /elitea_core/message_trace/{id}` (`traceStepDetail.tsx:64`). | `traceSteps.test.ts`; `toolActions.test.ts`; `persistedMemberThinking.test.ts`; `CalmTranscripts.test.tsx` (lazy loader check `(901, 44)`). | Reloaded coordinator reasoning and failed/cancelled steps retain identity, real status, and lazy detail hydration without duplicating streamed rows. |
| **Resilience** | HTML preview hard-capped at `MAX_HTML_PREVIEW_BYTES = 2 * 1024 * 1024` (`htmlPreview.helpers.ts:5,75,111`; `HtmlPreviewModal.tsx:44`) with download-only fallback; artifact chip extraction bounded to 16 refs (`toolArtifactRefs.ts:93`); `> 16` fan-outs degrade cleanly to status buckets (`ApplicationAnswerThinking.tsx`); Phase-2 `Steer` control omitted when `onSteerRun` undefined (`TranscriptViewerPane.tsx:180`). | `IsolatedHtmlPreview.test.tsx`; `ApplicationAnswerThinking.grouping.test.tsx`; `CalmTranscripts.test.tsx` (`gates Phase-2 Steer`). | Oversized HTML (`> 2 MiB`) renders `html-preview-fallback` download card without mounting `iframe`; >16 same-name sub-agents collapse to 4 status accordions; zero dead `Steer` form rendered in Phase 1. |
| **Security (§3a)** | Null-origin `<iframe sandbox="allow-scripts" referrerPolicy="no-referrer">` strictly omitting `allow-same-origin`/`allow-forms`/`allow-popups`/`allow-top-navigation`/`allow-modals` (`htmlPreview.helpers.ts:12`; `IsolatedHtmlPreview.tsx:82`); `srcDoc` prefixed with strict meta CSP (`default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; connect-src 'none'; form-action 'none'; frame-ancestors 'none';`, `htmlPreview.helpers.ts:19,79`); artifact paths reject `..`, `%2F`, and `__undefined__` bucket (`toolArtifactRefs.ts`); untrusted model/subagent/trace text rendered strictly via React text interpolation (zero `dangerouslySetInnerHTML`, zero inline `style=` or event handlers). | `IsolatedHtmlPreview.test.tsx`; `ToolModal.test.tsx`; `CalmTranscripts.test.tsx`; `npm run theme-gate -- --base`. | `sandbox === 'allow-scripts'`, strict CSP meta injected ahead of HTML, traversal artifact refs dropped, `<script>`/`<img onerror style=...>` payloads escaped as plain text nodes (`querySelector('script/img/[onerror]/[style]') === null`). |

---

## 4. §2 Recovery Guarantees (Phase × Component)

All touched paths are pure client UI (`Web/browser`) reading durable `Main` / `PostgreSQL` checkpoints and trace projections; zero `L` (Lost) rows introduced:

| Component × Phase | Class | Code (`path:line`) | Proving Evidence |
| --- | --- | --- | --- |
| `Web/browser` × model call (reasoning burst reload) | **R — Resume** | `useConversationTraceSteps.ts:29`, `traceSteps.ts:159`, `ThoughtBurstRow.tsx:73` | `traceSteps.test.ts`, `persistedMemberThinking.test.ts`, `CalmTranscripts.test.tsx` (reload hydrates coordinator `thinking_step` via `GET /elitea_core/message_trace/{id}`). |
| `Web/browser` × tool call / HITL pause / fan-out reload | **R — Resume** | `toolActions.ts:295`, `transcriptRuns.ts:149,257`, `ApplicationAnswerThinking.tsx` | `toolActions.test.ts`, `ApplicationAnswerThinking.grouping.test.tsx`, `CalmTranscripts.test.tsx`. |
| `Web/browser` × output delivery / HTML artifact preview | **I — Idempotent / F — Typed failure** | `IsolatedHtmlPreview.tsx:53`, `HtmlPreviewModal.tsx:44` | `IsolatedHtmlPreview.test.tsx` (2 MiB limit falls back deterministically to download card). |

---

## 5. Verification Results (Observed)

All checks run inside `apps/elitea-web/` with Node `v24.19.0` (`PATH="/opt/homebrew/opt/node@24/bin:$PATH"`):

- `npm run typecheck`: **0 errors** (exit `0`).
- `npm run lint -- --deny-warnings`: **0 warnings, 0 errors** across `7056` files (`212` rules, exit `0`).
- `node scripts/check-budgets.mjs`: **OK** (`7961` files within §3.5 budgets).
- `node scripts/check-testid-namespace.mjs`: **OK** (`3506` statically resolved test IDs in one namespace across `7955` files).
- `node scripts/i18n-backfill.mjs --check`: **OK** (`8451` keys in `en.json`, `0` drift / `0` missing literals).
- `node scripts/check-stale-disclosure.mjs`: **OK** (`10` claims, `10` probes).
- `node scripts/check-layer-cycle.mjs`: **OK** (`6380` modules, `28272` dependencies, `0` errors/warnings).
- `node scripts/check-dead-code.mjs`: **OK** (Knip `0` unused exports/files across `8080` project files).
- `node scripts/style-ratchet-base.mjs --out /tmp/w3a-ratchet-base --base 58cc6329e && npm run theme-gate -- --base /tmp/w3a-ratchet-base`: **OK** (`style-ratchet` + `7-brand-pack`: `5/5` tests passed).
- `npx vitest run src/features/chat-messages src/entities/message src/widgets/chat-box src/pages/pipelines/ui/PipelineTestChatCodeDebug.test.tsx`: **169 test files passed (169)**, **1703 passed | 2 expected fail (1705)** (`0` unexpected failures, `0` skipped tests).
- `npm audit --omit=dev`: reported **4 pre-existing high advisories** (`dompurify <=3.4.18` × 2, `ws 8.0.0 - 8.22.2` / `engine.io-client` / `socket.io-client` × 2); `0` new dependencies added (`package.json` and `package-lock.json` unmodified).
- Secret scan (`git diff | grep -iE ...`): **`SECRET_SCAN_CLEAN`**.

### Fixtures & Live Browser Rehearsal Status
- **Vitest / MSW fixtures**: Created programmatically in unit/component tests (synthetic `ChatMessage`, `MessageTraceStep`, `TraceStepDetail`, and `Blob`/data-URL HTML fixtures).
- **Live `w3a-rehearse` Real-Browser Evidence (Pending Coordinator Run)**: No Docker/`kind` stack was launched inside this pure-Web PR branch; live browser verification against a real-model `w3a-rehearse` stack (verifying real reload of coordinator `thinking_step`, saved agent/pipeline `T1`–`T6` execution tree + transcript pane, split `ToolModal`, and null-origin HTML mockup preview) will be recorded by the coordinator in follow-up acceptance.

---

## 6. Follow-Ups
1. Execute live `w3a-rehearse` browser walkthrough & Playwright E2E against the updated `Worked for` / transcript viewer selectors and append deployed image SHA + browser evidence IDs above.
2. Phase 2 backend follow-up: wire real `onSteerRun` endpoint into `ChatMessageList` / `TranscriptWorkbenchShell` when Go Main + Rust Worker steering channel lands.
