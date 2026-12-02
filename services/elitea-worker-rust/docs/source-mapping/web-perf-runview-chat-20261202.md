# Web Run View Re-render Storm & Chat SSE/Markdown Bottlenecks (2026-12-02)

| Item | Value |
| --- | --- |
| Date | 2026-12-02 |
| Branch | `perf/web-run-view-and-chat-stream` (based on `origin/main` `0647686b5`) |
| Components | Web (`apps/elitea-web`) only. No Rust or Go changes. |

## Business behaviour and comparison to current EliteaUI

In current EliteaUI (`useRunEvent.hooks.js`, `CustomEdge.jsx`, `ActionView.jsx`, `ToolModal.jsx`, `ApplicationThinkView.jsx`, `Markdown.jsx`, `DefaultMarkdown.jsx`), pipeline Run View execution highlighting (`data.isPerforming`), tool-call detail modals, and streaming Markdown answers expose the same user-facing behaviour as `elitea-web`, but with $O(N^2)$ and $O(M^2)$ render/serialization storms during live runs:

- **Run View node & edge highlighting (`useRunEvent`, `CustomEdge`, `DecisionOutputs`, `CustomHandle`):**
  - *Baseline / prior behaviour:* `onRcvAgentEvent` unconditionally called `setFlowNodes(prev => prev.map(...))` on every SSE frame (cloning every node and `node.data` object even when `activeNodeIdRef.current` was unchanged), while `CustomEdge` subscribed to `useNodes()`, `DecisionOutputs` subscribed to `useEdges()` + `useNodes()`, and `CustomHandle` subscribed to `useEdges()`.
  - *Improved behaviour:* `parseRunEvent` returns a boolean indicating whether a run event actually updated state; `useRunEvent` uses `applyPerformingNodeId` to return the exact `prev` array reference when `isPerforming` did not change and clones only the 0–2 transitioning nodes when it does; `CustomEdge` drops the unused `useNodes()` subscription (`@xyflow/system`'s `getBezierPath` ignores `nodes`); `DecisionOutputs` and `CustomHandle` replace broad `useNodes()`/`useEdges()` subscriptions with primitive-slice `useStore` selectors.
- **Tool action cards & modals (`ActionView`, `ToolModal`, `ApplicationAnswerThinking`):**
  - *Baseline / prior behaviour:* Every collapsed `ActionView` row statically imported and mounted `<ToolModal open={isModalOpen} ... />`, eagerly pulling `@codemirror/*` into the chat route chunk and running `toolPayloadText` (`JSON.stringify`) even while closed; `ApplicationAnswerThinking` re-ran `convertJsonToString` across all completed rows on every streaming frame.
  - *Improved behaviour:* `ActionView` lazy-loads `ToolModal` via `React.lazy` + `<Suspense>` inside `ToolModalErrorBoundary` gated behind `{isModalOpen ? ... : null}` (splitting `ToolModal` and `CodeMirrorEditor` into async chunks and degrading gracefully on lazy chunk load errors); `ToolModal` guards `toolPayloadText` via `useMemo` keyed on `open`; `ApplicationAnswerThinking` extracts memoized `ActionRow` (`React.memo` + `useMemo` keyed on raw `toolOutputs` reference) and memoizes `thoughtDuration`.
- **Chat SSE transport & streaming Markdown (`useChatStreamTransport`, `useChatStreamBatch`, `Markdown`, `DefaultMarkdown`):**
  - *Baseline / prior behaviour:* Every SSE delta (`agent_llm_chunk`, etc.) synchronously committed `setChatHistory`, and `Markdown` re-lexed and re-sanitized the full growing document from byte 0 while `DefaultMarkdown` allocated a new `marked.Renderer()` per leaf block.
  - *Improved behaviour:* `useChatStreamBatch` coalesces high-frequency delta frames per `requestAnimationFrame` into a single `setChatHistory` commit while stamping `ownerConversationUuid` at enqueue time and verifying both `ownerRef.current` and `activeConversationRef.current` inside `flush()` (closing the render-to-passive-effect `#328` race), flushing synchronously before any non-delta lifecycle/pause/terminal/failure boundary, and canceling cleanly on `detach` / unmount; `DefaultMarkdown` hoists singleton `marked.Renderer`s (`LINK_RENDERER`, `NO_HTML_RENDERER`) and wraps `DefaultMarkdown` in `React.memo`; `Markdown` uses `splitStreamingMarkdown` to separate frozen completed blocks (`CompletedMarkdownBlocks` + `MemoizedToken`) from the live trailing block (`TrailingMarkdownBlock`) while keeping every HTML output routed through `DefaultMarkdown` -> `sanitizeMarkdownHtml` (DOMPurify).
- **Deliberately not ported / deferred:** Current EliteaUI's per-token eager re-lexing, unconditional `setFlowNodes` cloning, and unbatched `setChatHistory` mutation patterns are deliberately retired. `ChatMessageList` virtualization (`@tanstack/react-virtual`, which requires adding a new dependency), converting the remaining node-level `useEdges()` callers, and tracking open multi-line raw HTML tag depth across blank lines in `splitStreamingMarkdown` (non-security: each split block is still independently sanitized by `sanitizeMarkdownHtml`) are left as follow-ups.

## Changed paths

- [`apps/elitea-web/src/features/pipelines/lib/flow-editor/helpers/parseRunsByEvent.helpers.ts`](../../../../apps/elitea-web/src/features/pipelines/lib/flow-editor/helpers/parseRunsByEvent.helpers.ts): `parseRunEvent` returns `boolean` indicating whether an event updated run state (`89-127`).
- [`apps/elitea-web/src/features/pipelines/lib/flow-editor/hooks/useRunEvent.ts`](../../../../apps/elitea-web/src/features/pipelines/lib/flow-editor/hooks/useRunEvent.ts): `applyPerformingNodeId` (`21-36`), `upsertPipelineRunNode` (`38-47`), `resolveRunIdentity` (`49-53`), and guarded `onRcvAgentEvent` (`151-183`).
- [`apps/elitea-web/src/features/pipelines/ui/nodes/CustomEdge.tsx`](../../../../apps/elitea-web/src/features/pipelines/ui/nodes/CustomEdge.tsx): removes unused `useNodes()` subscription (`43-77`).
- [`apps/elitea-web/src/features/pipelines/ui/nodes/DecisionNode/DecisionNodeShared.tsx`](../../../../apps/elitea-web/src/features/pipelines/ui/nodes/DecisionNode/DecisionNodeShared.tsx): replaces `useEdges()` + `useNodes()` with a targeted primitive `useStore` selector (`88-109`).
- [`apps/elitea-web/src/features/pipelines/ui/nodes/CustomHandle.tsx`](../../../../apps/elitea-web/src/features/pipelines/ui/nodes/CustomHandle.tsx): replaces `useEdges()` with a boolean `isConnectedEdgeSelected` `useStore` selector (`179-185`) and reads `getEdges()` inside `handleClick` (`193-210`).
- [`apps/elitea-web/src/features/chat-messages/ui/ActionView.tsx`](../../../../apps/elitea-web/src/features/chat-messages/ui/ActionView.tsx): `React.lazy` `LazyToolModal` (`22`), `ToolModalErrorBoundary` using `BaseModal` (`32-72`), memoized `formattedOutputs` (`111-114`), and `{isModalOpen ? <ToolModalErrorBoundary ...><Suspense ...><LazyToolModal ... /></Suspense></ToolModalErrorBoundary> : null}` (`203-213`).
- [`apps/elitea-web/src/shared/i18n/en.json`](../../../../apps/elitea-web/src/shared/i18n/en.json): adds `chatMessages.toolModal.loadErrorTitle` and `chatMessages.toolModal.loadErrorMessage`.
- [`apps/elitea-web/src/features/chat-messages/ui/ToolModal.tsx`](../../../../apps/elitea-web/src/features/chat-messages/ui/ToolModal.tsx): `open`-gated `useMemo` around `toolPayloadText` (`112-135`).
- [`apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswerThinking.tsx`](../../../../apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswerThinking.tsx): memoized `ActionRow` (`86-98`) and memoized `duration` (`374`).
- [`apps/elitea-web/src/features/chat-messages/lib/chatStreamBatch.ts`](../../../../apps/elitea-web/src/features/chat-messages/lib/chatStreamBatch.ts): pure delta-frame batching helpers (`isBatchableDeltaFrame`, `applyQueuedChatFrame`, `applyQueuedChatBatch`, `1-72`).
- [`apps/elitea-web/src/features/chat-messages/model/useChatStreamBatch.ts`](../../../../apps/elitea-web/src/features/chat-messages/model/useChatStreamBatch.ts): `requestAnimationFrame` coalescing controller (`enqueue`, `flush`, `cancel`, `24-81`) with owner/active-conversation race guard (`43-58`) and unmount cleanup (`78`).
- [`apps/elitea-web/src/features/chat-messages/model/useChatStreamTransport.ts`](../../../../apps/elitea-web/src/features/chat-messages/model/useChatStreamTransport.ts): wires `useChatStreamBatch` (`96-101`), cancels on `detach` (`126`), batches deltas with `ownerRef.current` and flushes synchronously before non-delta/terminal/pause/failure boundaries (`166-171, 210, 226`).
- [`apps/elitea-web/src/shared/ui/DefaultMarkdown/DefaultMarkdown.tsx`](../../../../apps/elitea-web/src/shared/ui/DefaultMarkdown/DefaultMarkdown.tsx): singleton `LINK_RENDERER` / `NO_HTML_RENDERER` + `PARSE_OPTIONS_*` (`15-37`) and `React.memo` (`89-124`, `sanitizeMarkdownHtml` at `102`).
- [`apps/elitea-web/src/shared/ui/lib/streamingMarkdown.ts`](../../../../apps/elitea-web/src/shared/ui/lib/streamingMarkdown.ts): `splitStreamingMarkdown` fence-aware top-level block splitter (`47-98`; full file `1-98`).
- [`apps/elitea-web/src/shared/ui/Markdown/Markdown.tsx`](../../../../apps/elitea-web/src/shared/ui/Markdown/Markdown.tsx): `CompletedMarkdownBlocks` + `MemoizedToken` + `TrailingMarkdownBlock` (`29-186`).
- Tests updated/added:
  - [`apps/elitea-web/src/features/pipelines/lib/flow-editor/hooks/useRunEvent.test.ts`](../../../../apps/elitea-web/src/features/pipelines/lib/flow-editor/hooks/useRunEvent.test.ts)
  - [`apps/elitea-web/src/features/pipelines/ui/nodes/CustomEdge.test.tsx`](../../../../apps/elitea-web/src/features/pipelines/ui/nodes/CustomEdge.test.tsx)
  - [`apps/elitea-web/src/features/chat-messages/ui/ActionView.test.tsx`](../../../../apps/elitea-web/src/features/chat-messages/ui/ActionView.test.tsx)
  - [`apps/elitea-web/src/features/chat-messages/ui/ToolModal.test.tsx`](../../../../apps/elitea-web/src/features/chat-messages/ui/ToolModal.test.tsx)
  - [`apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswerThinking.test.tsx`](../../../../apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswerThinking.test.tsx)
  - [`apps/elitea-web/src/features/chat-messages/model/useChatStreamTransport.test.tsx`](../../../../apps/elitea-web/src/features/chat-messages/model/useChatStreamTransport.test.tsx)
  - [`apps/elitea-web/src/shared/ui/Markdown/Markdown.test.tsx`](../../../../apps/elitea-web/src/shared/ui/Markdown/Markdown.test.tsx)
- `services/elitea-worker-rust/docs/source-mapping/{web-perf-runview-chat-20261202.md,README.md}`: this mapping.

## Delivery gate properties

### Performance

| Mechanism (`path:line`) | Proving test | Measured result |
| --- | --- | --- |
| `useRunEvent.ts:21-36, 176-180` (`applyPerformingNodeId`) | `useRunEvent.test.ts` (`skips setFlowNodes cloning...`, `does not re-render unrelated memoized node cards...`) | `50` nodes: `0` node clones on unchanged events; `2` node clones (`prev` -> `next`) on transition; `0` extra renders on unrelated memoized cards (`12/12` pass). |
| `CustomEdge.tsx:47-77` (removed unused `useNodes()`) | `CustomEdge.test.tsx` (`does not re-render when unrelated nodes in the ReactFlow store update`) | `CustomEdge` render count remains `1` after node `isPerforming` store mutation (`8/8` pass). |
| `DecisionNodeShared.tsx:88-109` & `CustomHandle.tsx:179-185` (`useStore` primitive selectors) | `DecisionNodeShared.test.tsx`, `CustomHandle.test.tsx` | Primitive string/boolean selectors preserve exact connectivity & selection behaviour (`7/7` and `15/15` pass). |
| `ActionView.tsx:22, 203-213`, `ToolModal.tsx:112-135`, `ApplicationAnswerThinking.tsx:86-98` | `ActionView.test.tsx`, `ToolModal.test.tsx`, `ApplicationAnswerThinking.test.tsx`, `npm run build` | `50` closed `ActionView` rows mount `0` `<Dialog>`/`.cm-content` and run `0` `toJSON()` calls; `CodeMirrorEditor` + `ToolModal` split into async chunks; `app` initial bundle `282.1 KiB` gzip (`<= 512 KiB` ceiling). |
| `useChatStreamBatch.ts:43-76`, `useChatStreamTransport.ts:166-171` (`rAF` coalescing) | `useChatStreamTransport.test.tsx` (`coalesces rapid agent_llm_chunk deltas in one frame...`) | `20` rapid `agent_llm_chunk` frames coalesce into `1` `setChatHistory` commit on `requestAnimationFrame` (`63/63` pass). |
| `DefaultMarkdown.tsx:15-37`, `streamingMarkdown.ts:47-98`, `Markdown.tsx:45-186` | `Markdown.test.tsx` (`does not re-sanitize completed blocks while streaming tokens into the trailing 4KB+ block`) | `12` completed blocks (`~4 KB`) + `8` streaming tokens: `DOMPurify.sanitize` runs `8` times (trailing block only), vs `104` without block memoization. |

### Durability

- Pure client-side React rendering and UI state coalescing optimization; Postgres checkpoints, replay cursors (`cursorRef`), generation fences, and `execution.failed` / recovery bindings are unchanged.
- Buffered SSE delta frames (`useChatStreamBatch.ts:43-58`) are never dropped across terminal or pause transitions because `useChatStreamTransport.ts:170, 210, 226` calls `flushPendingBatch()` synchronously before applying any non-delta lifecycle/pause/terminal/failure frame.

### Resilience

- `useChatStreamBatch.ts:53-56` verifies `batchOwner === ownerRef.current` and `activeConversationRef.current === batchOwner` inside `flush()`, discarding stale conversation-A batches even if `rAF` fires between a conversation-switch render and passive `useEffect` `detach()`, while `useChatStreamTransport.ts:126` and `useChatStreamBatch.ts:78` cancel pending `rAF` callbacks on `detach()` and unmount.
- `ActionView.tsx:32-72, 204-212` wraps `<Suspense><LazyToolModal ... /></Suspense>` in `ToolModalErrorBoundary` (`BaseModal` + `theme.vars.palette.role.text`), isolating lazy modal chunk-fetch/render errors into a dismissible dialog without crashing `ActionView` or `ChatMessageList`.
- `splitStreamingMarkdown` (`streamingMarkdown.ts:47-98`) preserves open fenced code blocks (```` ``` ```` / `~~~`), list/blockquote continuations, setext underlines, and reference link definitions (`LINK_REF_DEF_RE`) without throwing on partial/malformed Markdown chunks.
- `Markdown.test.tsx` (`keeps fenced code blocks with blank lines intact...`) proves multi-paragraph fenced code blocks stay unified.

### Security

- **Markdown/HTML XSS & sanitization preserved (`rules/replatform-delivery-gate.md` §3a):** Every completed and trailing Markdown leaf still renders exclusively through `DefaultMarkdown` -> `sanitizeMarkdownHtml` (`DOMPurify` with `FORBIDDEN_MARKDOWN_HTML_TAGS`, `FORBIDDEN_MARKDOWN_HTML_ATTRS` blocking `style`/`class`/`id`/`name`/`formaction`/`action`/`form`, `ALLOW_DATA_ATTR: false`, and DOMPurify default `on*` + `javascript:` stripping). `LINK_RENDERER` retains `target="_blank" rel="noopener noreferrer"` reverse-tabnabbing hardening.
- **Proving XSS test:** `Markdown.test.tsx` (`strips <script>, style="...", onerror=, and javascript: URLs in both memoized completed blocks and trailing streaming blocks`) proves `<script>`, `style="..."`, `onerror=`, `onclick=`, and `javascript:` payloads are stripped in both frozen completed blocks and live streaming blocks.

| Category (`rules/security.md`) | Status | Mechanism & Proving Test / Justification |
| --- | --- | --- |
| Trust boundaries and identity | N/A | Client rendering/transport scheduling only; auth headers, credentials, and conversation ownership fences untouched. |
| Authorization (object level) | N/A | No API routes or server RPCs changed. |
| Input, parsing and amplification | Applicable | `splitStreamingMarkdown` (`streamingMarkdown.ts:47-98`) is a single linear `O(M)` scan over `source` with no backtracking regexes (`FENCE_OPEN_RE`/`CONTINUATION_LINE_RE` are line-anchored). |
| Injection and construction | Applicable | `DefaultMarkdown.tsx:96-103` passes every completed and streaming block through `sanitizeMarkdownHtml`; proved by `Markdown.test.tsx` XSS test (`<script>`, `style=`, `onerror=`, `onclick=`, `javascript:`). |
| Egress and SSRF | N/A | No outbound HTTP or SSE URL construction changed. |
| Secrets | Applicable | Staged diff secret-scanned with `0` token/credential hits; `check-bundle-secrets.mjs` scanned `893` built bundle files (`0` forbidden patterns). |
| Supply chain and deployment | Applicable | Zero new dependencies (`package.json` and `package-lock.json` untouched); `npm audit --omit=dev` shows only `3` pre-existing high advisories (`ws` -> `engine.io-client` -> `socket.io-client`, `GHSA-37g9-w4hg-h9qr`; `0` new). |
| Cross-layer differentials and version skew | N/A | Wire contracts unchanged. |
| Agentic delegation and untrusted content isolation | Applicable | Untrusted model Markdown/HTML output in both completed and trailing streaming blocks remains confined behind `sanitizeMarkdownHtml` (`DefaultMarkdown.tsx:102`). |
| TOCTOU, concurrency races, and effect replay | Applicable | `useChatStreamBatch.ts:53-56` discards stale conversation batches on `flush()` across the render-to-passive-effect window, and `useChatStreamTransport.ts:126, 170, 210, 226` flushes buffered deltas synchronously before terminal/pause/failure handlers (`useChatStreamTransport.test.tsx` cross-conversation `rAF` race test). |
| Sandbox escape and resource isolation | N/A | No sandbox or runner code touched. |
| AuthN, OAuth, PAT, and cryptographic hygiene | N/A | No auth or crypto code touched. |
| RCE and infrastructure privilege escalation | N/A | Client browser bundle only; no server/container/deserializer path touched. |

## Recovery guarantees (§2)

| Component × Phase | Class | Enforcing code (`path:line`) | Proving test / evidence |
| --- | --- | --- | --- |
| Web/browser × model call (streaming deltas) | **I — Idempotent retry** | `useChatStreamBatch.ts:24-81`, `useChatStreamTransport.ts:166-171` | `useChatStreamTransport.test.tsx` (`coalesces rapid agent_llm_chunk deltas...`, `discards queued conversation-A rAF deltas...`, `resume after a drop (#329)`) — coalesced `rAF` commits replay cleanly from cursor without duplicating or leaking cross-conversation content. |
| Web/browser × output delivery and acknowledgement | **R — Resume** | `useChatStreamTransport.ts:170, 210, 226` (`flushPendingBatch`) | `useChatStreamTransport.test.tsx` (`flushes buffered deltas synchronously on terminal pipeline_finish...`, `flushes buffered deltas synchronously on execution.failed...`) — buffered deltas flush synchronously before terminal/error/pause settlement. |
| Web/browser × HITL pause and decision | **R — Resume** | `useChatStreamTransport.ts:166-171`, `useRunEvent.ts:118-132` | `useChatStreamTransport.test.tsx` (pause/resume tests), `useRunEvent.test.ts:24-44` — non-delta pause frames flush buffered text synchronously and clear `isPerforming` cleanly. |
| Web/browser × tool call (detail inspection) | **I — Idempotent retry** | `ActionView.tsx:22, 32-72, 203-213`, `ToolModal.tsx:112-135` | `ActionView.test.tsx`, `ToolModal.test.tsx` — lazy-mounted `ToolModal` fetches restored trace detail on demand when opened (`open === true`) and degrades gracefully in `ToolModalErrorBoundary` on chunk load failure. |

## Verification, test counts, and skips

Executed post-fix in `apps/elitea-web` (Node `v24.19.0`, npm `11.17.0`):

- **Targeted unit/component suite** (`npx vitest run --config vitest.config.ts --project node src/features/pipelines/lib/flow-editor/hooks/useRunEvent.test.ts src/features/pipelines/ui/nodes/CustomEdge.test.tsx src/features/pipelines/ui/nodes/CustomHandle.test.tsx src/features/pipelines/ui/nodes/DecisionNode/DecisionNodeShared.test.tsx src/features/chat-messages/model/useChatStreamTransport.test.tsx src/shared/ui/Markdown/Markdown.test.tsx src/shared/ui/DefaultMarkdown/DefaultMarkdown.test.tsx src/features/chat-messages/ui/ActionView.test.tsx src/features/chat-messages/ui/ToolModal.test.tsx src/features/chat-messages/ui/chat-box/ApplicationAnswerThinking.test.tsx`): **10/10 files, 160/160 tests PASS** (`0` skipped).
- **Blast-radius Vitest suite (prior commit `d2a518004`):** `488/488` files PASS; `5,134` passed + `3` pre-existing `expected fail` (`it.fails`) = `5,137` total (`0` unexpected failures, `0` skipped).
- **i18n sync gate** (`node scripts/i18n-backfill.mjs --check`): **PASS** (`5,659` files, `10,441` `t()` call sites, `8,342` keys in `en.json`).
- **Theme gate** (`node scripts/style-ratchet-base.mjs --out /tmp/ratchet-3207 && npm run theme-gate -- --base /tmp/ratchet-3207`): **PASS** (`brandPack.contract.test.ts` `5/5`, `theme-gate: OK`).
- **Budgets gate** (`node scripts/check-budgets.mjs`): **PASS** (`7,926` files within §3.5 budgets).
- **Typecheck** (`npm run typecheck` / `tsc --noEmit`): **PASS** (`0` errors).
- **Lint** (`npx oxlint -c .oxlintrc.json --deny-warnings`): **PASS** (`0` warnings, `0` errors across `7,021` files with `212` rules).
- **Dead code & layer cycles** (`node scripts/check-dead-code.mjs` on `95434d73d`: `8,045` knip project files, `0` issues; `node scripts/check-layer-cycle.mjs` on `d2a518004`: `6,352` modules cruised, `28,091` dependencies, `0` errors, `0` warnings).
- **Production build & bundle budgets** (`npm run build && node scripts/check-bundle-budget.mjs && node scripts/check-bundle-secrets.mjs`): **PASS** (`app` initial `282.1 KiB` gzip / `757` route chunks; `admin` initial `420.2 KiB` gzip / `105` route chunks; `893` bundle files scanned for secrets with `0` hits).
- **Dependency advisories** (`npm audit --omit=dev` on `d2a518004`, unchanged deps): `3` pre-existing high advisories (`ws` -> `engine.io-client` -> `socket.io-client`, `GHSA-37g9-w4hg-h9qr`; `0` new).
- **Skipped / deferred checks:** Full 2,196-file `npm run test:unit` and Playwright visual/E2E suites are deferred to CI/stack rehearsal.

## Real-browser evidence

Not executed in this local PR 2B pass (no disposable Docker/Helm stack deployed locally). Functional equivalence, DOM sanitization, `rAF` coalescing and cross-conversation guard, lazy chunk splitting, and zero-re-render isolation are verified in Vitest (`jsdom` + MSW + `TestEventSource`) and Vite production builds; real-browser profiling on a deployed stack remains deferred.

## Fixtures

All tests use in-memory Vitest fixtures, MSW HTTP handlers, `TestEventSource` SSE doubles, and React Testing Library (`0` database seeding, `0` live backend mocks).

## Follow-ups

- Virtualize long threads in `ChatMessageList.tsx` (`@tanstack/react-virtual` if approved as a dependency) in a dedicated follow-up.
- Convert remaining pipeline node components still calling `useEdges()` (`ExtensionNodeShell`, `LLMNode.parts`, `RouterNode`, `SubgraphNode`, `StateModifierNode`, `CodeNode`, `HITLNode.parts`, `AgentNode`, `NormalDecisionNode`, `LegacyDecisionNode.parts`, `ParallelNode`, `PrinterNode`) to targeted `useStore` selectors.
- Optionally track open multi-line raw HTML tag depth across blank lines in `splitStreamingMarkdown` (non-security; every block is already independently sanitized by DOMPurify).
- Record real-browser React Profiler / Long-Task measurements on a deployed stack before release sign-off.
