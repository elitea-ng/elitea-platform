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
  - *Improved behaviour:* `ActionView` lazy-loads `ToolModal` via `React.lazy` + `<Suspense>` gated behind `{isModalOpen ? ... : null}` (splitting `ToolModal` and `CodeMirrorEditor` into async chunks); `ToolModal` guards `toolPayloadText` via `useMemo` keyed on `open`; `ApplicationAnswerThinking` extracts memoized `ActionRow` (`React.memo` + `useMemo` keyed on raw `toolOutputs` reference) and memoizes `thoughtDuration`.
- **Chat SSE transport & streaming Markdown (`useChatStreamTransport`, `useChatStreamBatch`, `Markdown`, `DefaultMarkdown`):**
  - *Baseline / prior behaviour:* Every SSE delta (`agent_llm_chunk`, etc.) synchronously committed `setChatHistory`, and `Markdown` re-lexed and re-sanitized the full growing document from byte 0 while `DefaultMarkdown` allocated a new `marked.Renderer()` per leaf block.
  - *Improved behaviour:* `useChatStreamBatch` coalesces high-frequency delta frames per `requestAnimationFrame` into a single `setChatHistory` commit while flushing synchronously before any non-delta lifecycle/pause/terminal/failure boundary and canceling cleanly on `detach` / conversation switch (`#328`); `DefaultMarkdown` hoists singleton `marked.Renderer`s (`LINK_RENDERER`, `NO_HTML_RENDERER`) and wraps `DefaultMarkdown` in `React.memo`; `Markdown` uses `splitStreamingMarkdown` to separate frozen completed blocks (`CompletedMarkdownBlocks` + `MemoizedToken`) from the live trailing block (`TrailingMarkdownBlock`) while keeping every HTML output routed through `DefaultMarkdown` -> `sanitizeMarkdownHtml` (DOMPurify).
- **Deliberately not ported / deferred:** Current EliteaUI's per-token eager re-lexing, unconditional `setFlowNodes` cloning, and unbatched `setChatHistory` mutation patterns are deliberately retired. `ChatMessageList` virtualization (`@tanstack/react-virtual`, which requires adding a new dependency) and converting the remaining node-level `useEdges()` callers are left as follow-ups.

## Changed paths

- [`apps/elitea-web/src/features/pipelines/lib/flow-editor/helpers/parseRunsByEvent.helpers.ts`](../../../../apps/elitea-web/src/features/pipelines/lib/flow-editor/helpers/parseRunsByEvent.helpers.ts): `parseRunEvent` returns `boolean` indicating whether an event updated run state (`89-128`).
- [`apps/elitea-web/src/features/pipelines/lib/flow-editor/hooks/useRunEvent.ts`](../../../../apps/elitea-web/src/features/pipelines/lib/flow-editor/hooks/useRunEvent.ts): `applyPerformingNodeId` (`21-36`), `upsertPipelineRunNode` (`38-47`), `resolveRunIdentity` (`49-53`), and guarded `onRcvAgentEvent` (`151-183`).
- [`apps/elitea-web/src/features/pipelines/ui/nodes/CustomEdge.tsx`](../../../../apps/elitea-web/src/features/pipelines/ui/nodes/CustomEdge.tsx): removes unused `useNodes()` subscription (`43-77`).
- [`apps/elitea-web/src/features/pipelines/ui/nodes/DecisionNode/DecisionNodeShared.tsx`](../../../../apps/elitea-web/src/features/pipelines/ui/nodes/DecisionNode/DecisionNodeShared.tsx): replaces `useEdges()` + `useNodes()` with a targeted primitive `useStore` selector (`88-108`).
- [`apps/elitea-web/src/features/pipelines/ui/nodes/CustomHandle.tsx`](../../../../apps/elitea-web/src/features/pipelines/ui/nodes/CustomHandle.tsx): replaces `useEdges()` with a boolean `isConnectedEdgeSelected` `useStore` selector (`177-182`) and reads `getEdges()` inside `handleClick` (`191-208`).
- [`apps/elitea-web/src/features/chat-messages/ui/ActionView.tsx`](../../../../apps/elitea-web/src/features/chat-messages/ui/ActionView.tsx): `React.lazy` `LazyToolModal` (`21`), memoized `formattedOutputs` (`60-63`), and `{isModalOpen ? <Suspense ...><LazyToolModal ... /></Suspense> : null}` (`152-160`).
- [`apps/elitea-web/src/features/chat-messages/ui/ToolModal.tsx`](../../../../apps/elitea-web/src/features/chat-messages/ui/ToolModal.tsx): `open`-gated `useMemo` around `toolPayloadText` (`112-135`).
- [`apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswerThinking.tsx`](../../../../apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswerThinking.tsx): memoized `ActionRow` (`86-98`) and memoized `duration` (`374`).
- [`apps/elitea-web/src/features/chat-messages/lib/chatStreamBatch.ts`](../../../../apps/elitea-web/src/features/chat-messages/lib/chatStreamBatch.ts): pure delta-frame batching helpers (`isBatchableDeltaFrame`, `applyQueuedChatFrame`, `applyQueuedChatBatch`).
- [`apps/elitea-web/src/features/chat-messages/model/useChatStreamBatch.ts`](../../../../apps/elitea-web/src/features/chat-messages/model/useChatStreamBatch.ts): `requestAnimationFrame` coalescing controller (`enqueue`, `flush`, `cancel`) with unmount cleanup.
- [`apps/elitea-web/src/features/chat-messages/model/useChatStreamTransport.ts`](../../../../apps/elitea-web/src/features/chat-messages/model/useChatStreamTransport.ts): wires `useChatStreamBatch` (`96`), cancels on `detach` (`121`), batches deltas with synchronous flush before non-delta/terminal/pause/failure boundaries (`161-166, 205, 221`).
- [`apps/elitea-web/src/shared/ui/DefaultMarkdown/DefaultMarkdown.tsx`](../../../../apps/elitea-web/src/shared/ui/DefaultMarkdown/DefaultMarkdown.tsx): singleton `LINK_RENDERER` / `NO_HTML_RENDERER` + `PARSE_OPTIONS_*` (`15-36`) and `React.memo` (`83-120`).
- [`apps/elitea-web/src/shared/ui/lib/streamingMarkdown.ts`](../../../../apps/elitea-web/src/shared/ui/lib/streamingMarkdown.ts): `splitStreamingMarkdown` fence-aware top-level block splitter (`1-80`).
- [`apps/elitea-web/src/shared/ui/Markdown/Markdown.tsx`](../../../../apps/elitea-web/src/shared/ui/Markdown/Markdown.tsx): `CompletedMarkdownBlocks` + `MemoizedToken` + `TrailingMarkdownBlock` (`29-185`).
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
| `DecisionNodeShared.tsx:88-108` & `CustomHandle.tsx:177-182` (`useStore` primitive selectors) | `DecisionNodeShared.test.tsx`, `CustomHandle.test.tsx` | Primitive string/boolean selectors preserve exact connectivity & selection behaviour (`7/7` and `15/15` pass). |
| `ActionView.tsx:21, 152-160`, `ToolModal.tsx:112-135`, `ApplicationAnswerThinking.tsx:86-98` | `ActionView.test.tsx`, `ToolModal.test.tsx`, `ApplicationAnswerThinking.test.tsx`, `npm run build` | `50` closed `ActionView` rows mount `0` `<Dialog>`/`.cm-content` and run `0` `toJSON()` calls; `CodeMirrorEditor` (`402K` raw) + `ToolModal` (`7.6K` raw) split into async chunks; `app` initial bundle `282.0 KiB` gzip (`<= 512 KiB` ceiling). |
| `useChatStreamBatch.ts:20-52`, `useChatStreamTransport.ts:161-166` (`rAF` coalescing) | `useChatStreamTransport.test.tsx` (`coalesces rapid agent_llm_chunk deltas in one frame...`) | `20` rapid `agent_llm_chunk` frames coalesce into `1` `setChatHistory` commit on `requestAnimationFrame` (`62/62` pass). |
| `DefaultMarkdown.tsx:15-36`, `streamingMarkdown.ts:43-80`, `Markdown.tsx:45-185` | `Markdown.test.tsx` (`does not re-sanitize completed blocks while streaming tokens into the trailing 4KB+ block`) | `12` completed blocks (`~4 KB`) + `8` streaming tokens: `DOMPurify.sanitize` runs `8` times (trailing block only), vs `104` without block memoization. |

### Durability

- Pure client-side React rendering and UI state coalescing optimization; Postgres checkpoints, replay cursors (`cursorRef`), generation fences, and `execution.failed` / recovery bindings are unchanged.
- Buffered SSE delta frames (`useChatStreamBatch.ts:32-41`) are never dropped across terminal or pause transitions because `useChatStreamTransport.ts:165, 205, 221` calls `flushPendingBatch()` synchronously before applying any non-delta lifecycle/pause/terminal/failure frame.

### Resilience

- `useChatStreamTransport.ts:121` and `useChatStreamBatch.ts:54` cancel pending `requestAnimationFrame` callbacks and discard queued frames on `detach()` (including `#328` conversation switch and hook unmount), preventing cross-conversation delta leaks or post-unmount state updates.
- `splitStreamingMarkdown` (`streamingMarkdown.ts:43-80`) preserves open fenced code blocks (```` ``` ```` / `~~~`), list/blockquote continuations, setext underlines, and reference link definitions (`LINK_REF_DEF_RE`) without throwing on partial/malformed Markdown chunks.
- `Markdown.test.tsx` (`keeps fenced code blocks with blank lines intact...`) proves multi-paragraph fenced code blocks stay unified.

### Security

- **Markdown/HTML XSS & sanitization preserved (`rules/replatform-delivery-gate.md` §3a):** Every completed and trailing Markdown leaf still renders exclusively through `DefaultMarkdown` -> `sanitizeMarkdownHtml` (`DOMPurify` with `FORBIDDEN_MARKDOWN_HTML_TAGS`, `FORBIDDEN_MARKDOWN_HTML_ATTRS` blocking `style`/`class`/`id`/`name`/`formaction`/`action`/`form`, `ALLOW_DATA_ATTR: false`, and DOMPurify default `on*` + `javascript:` stripping). `LINK_RENDERER` retains `target="_blank" rel="noopener noreferrer"` reverse-tabnabbing hardening.
- **Proving XSS test:** `Markdown.test.tsx` (`strips <script>, style="...", onerror=, and javascript: URLs in both memoized completed blocks and trailing streaming blocks`) proves `<script>`, `style="..."`, `onerror=`, `onclick=`, and `javascript:` payloads are stripped in both frozen completed blocks and live streaming blocks.

| Category (`rules/security.md`) | Status | Mechanism & Proving Test / Justification |
| --- | --- | --- |
| Trust boundaries and identity | N/A | Client rendering/transport scheduling only; auth headers, credentials, and conversation ownership fences untouched. |
| Authorization (object level) | N/A | No API routes or server RPCs changed. |
| Input, parsing and amplification | Applicable | `splitStreamingMarkdown` (`streamingMarkdown.ts:43-80`) is a single linear `O(M)` scan over `source` with no backtracking regexes (`FENCE_OPEN_RE`/`CONTINUATION_LINE_RE` are line-anchored). |
| Injection and construction | Applicable | `DefaultMarkdown.tsx:90-94` passes every completed and streaming block through `sanitizeMarkdownHtml`; proved by `Markdown.test.tsx` XSS test (`<script>`, `style=`, `onerror=`, `onclick=`, `javascript:`). |
| Egress and SSRF | N/A | No outbound HTTP or SSE URL construction changed. |
| Secrets | Applicable | Staged diff secret-scanned with `0` token/credential hits; `check-bundle-secrets.mjs` scanned `891` built bundle files (`0` forbidden patterns). |
| Supply chain and deployment | Applicable | Zero new dependencies (`package.json` and `package-lock.json` untouched); `npm audit --omit=dev` shows only `3` pre-existing high advisories (`ws` -> `engine.io-client` -> `socket.io-client`, `GHSA-37g9-w4hg-h9qr`; `0` new). |
| Cross-layer differentials and version skew | N/A | Wire contracts unchanged. |
| Agentic delegation and untrusted content isolation | Applicable | Untrusted model Markdown/HTML output in both completed and trailing streaming blocks remains confined behind `sanitizeMarkdownHtml` (`DefaultMarkdown.tsx:94`). |
| TOCTOU, concurrency races, and effect replay | Applicable | `useChatStreamTransport.ts:121, 165, 205, 221` flushes buffered deltas synchronously before terminal/pause/failure handlers and cancels pending `rAF` on conversation switch (`#328`) and unmount. |
| Sandbox escape and resource isolation | N/A | No sandbox or runner code touched. |
| AuthN, OAuth, PAT, and cryptographic hygiene | N/A | No auth or crypto code touched. |
| RCE and infrastructure privilege escalation | N/A | Client browser bundle only; no server/container/deserializer path touched. |

## Recovery guarantees (§2)

| Component × Phase | Class | Enforcing code (`path:line`) | Proving test / evidence |
| --- | --- | --- | --- |
| Web/browser × model call (streaming deltas) | **I — Idempotent retry** | `useChatStreamBatch.ts:20-54`, `useChatStreamTransport.ts:161-166` | `useChatStreamTransport.test.tsx` (`coalesces rapid agent_llm_chunk deltas...`, `resume after a drop (#329)`) — coalesced `rAF` commits replay cleanly from cursor without duplicating content. |
| Web/browser × output delivery and acknowledgement | **R — Resume** | `useChatStreamTransport.ts:165, 205, 221` (`flushPendingBatch`) | `useChatStreamTransport.test.tsx` (`flushes buffered deltas synchronously on terminal pipeline_finish...`, `flushes buffered deltas synchronously on execution.failed...`) — buffered deltas flush synchronously before terminal/error/pause settlement. |
| Web/browser × HITL pause and decision | **R — Resume** | `useChatStreamTransport.ts:161-166`, `useRunEvent.ts:118-132` | `useChatStreamTransport.test.tsx` (pause/resume tests), `useRunEvent.test.ts:24-44` — non-delta pause frames flush buffered text synchronously and clear `isPerforming` cleanly. |
| Web/browser × tool call (detail inspection) | **I — Idempotent retry** | `ActionView.tsx:21, 152-160`, `ToolModal.tsx:112-135` | `ActionView.test.tsx`, `ToolModal.test.tsx` — lazy-mounted `ToolModal` fetches restored trace detail on demand when opened (`open === true`). |

## Verification, test counts, and skips

Executed in `apps/elitea-web` (Node `v24.19.0`, npm `11.17.0`):

- **Targeted unit/component suite** (`npx vitest run --config vitest.config.ts --project node src/features/pipelines/lib/flow-editor/hooks/useRunEvent.test.ts src/features/pipelines/ui/nodes/CustomEdge.test.tsx src/features/pipelines/ui/nodes/CustomHandle.test.tsx src/features/pipelines/ui/nodes/DecisionNode/DecisionNodeShared.test.tsx src/features/chat-messages/model/useChatStreamTransport.test.tsx src/shared/ui/Markdown/Markdown.test.tsx src/shared/ui/DefaultMarkdown/DefaultMarkdown.test.tsx src/features/chat-messages/ui/ActionView.test.tsx src/features/chat-messages/ui/ToolModal.test.tsx src/features/chat-messages/ui/chat-box/ApplicationAnswerThinking.test.tsx`): **10/10 files, 158/158 tests PASS** (`0` skipped).
- **Blast-radius Vitest suite** (`npx vitest run --config vitest.config.ts --project node src/features/pipelines src/features/chat-messages src/widgets/chat-box src/shared/ui/Markdown src/shared/ui/DefaultMarkdown src/shared/ui/Token src/shared/ui/TooltipMarkdownContent src/shared/ui/lib src/pages/pipelines`): **488/488 files PASS; 5,134 passed + 3 pre-existing `expected fail` (`it.fails`) = 5,137 total** (`0` unexpected failures, `0` skipped).
- **Budgets gate** (`node scripts/check-budgets.mjs`): **PASS** (`7,926` files within §3.5 budgets).
- **Typecheck** (`npm run typecheck` / `tsc --noEmit`): **PASS** (`0` errors).
- **Lint** (`npx oxlint -c .oxlintrc.json --deny-warnings`): **PASS** (`0` warnings, `0` errors across `7,021` files with `212` rules).
- **Dead code & layer cycles** (`node scripts/check-dead-code.mjs && node scripts/check-layer-cycle.mjs`): **PASS** (`8,045` knip project files, `0` issues; `6,352` modules cruised, `28,091` dependencies, `0` errors, `0` warnings).
- **Production build & bundle budgets** (`npm run build && node scripts/check-bundle-budget.mjs && node scripts/check-bundle-secrets.mjs`): **PASS** (`app` initial `282.0 KiB` gzip / `757` route chunks; `admin` initial `419.6 KiB` gzip / `105` route chunks; `ToolModal-CmHZ4x9T.js` `7.6K` and `CodeMirrorEditor-9vPMtdZh.js` `402K` split out as lazy chunks; `891` bundle files scanned for secrets with `0` hits).
- **Dependency advisories** (`npm audit --omit=dev`): `3` pre-existing high advisories (`ws` -> `engine.io-client` -> `socket.io-client`, `GHSA-37g9-w4hg-h9qr`; `0` new).
- **Skipped / deferred checks:** Full 2,196-file `npm run test:unit` (partial run reached 250/2,196 files, 5,888 passed, 0 failures before canceling in favour of the 488-file full blast-radius suite) and Playwright visual/E2E suites are deferred to CI/stack rehearsal.

## Real-browser evidence

Not executed in this local PR 2B pass (no disposable Docker/Helm stack deployed locally). Functional equivalence, DOM sanitization, `rAF` coalescing, lazy chunk splitting, and zero-re-render isolation are verified in Vitest (`jsdom` + MSW + `TestEventSource`) and Vite production builds; real-browser profiling on a deployed stack remains deferred.

## Fixtures

All tests use in-memory Vitest fixtures, MSW HTTP handlers, `TestEventSource` SSE doubles, and React Testing Library (`0` database seeding, `0` live backend mocks).

## Follow-ups

- Virtualize long threads in `ChatMessageList.tsx` (`@tanstack/react-virtual` if approved as a dependency) in a dedicated follow-up.
- Convert remaining pipeline node components still calling `useEdges()` (`ExtensionNodeShell`, `LLMNode.parts`, `RouterNode`, `SubgraphNode`, `StateModifierNode`, `CodeNode`, `HITLNode.parts`, `AgentNode`, `NormalDecisionNode`, `LegacyDecisionNode.parts`, `ParallelNode`, `PrinterNode`) to targeted `useStore` selectors.
- Record real-browser React Profiler / Long-Task measurements on a deployed stack before release sign-off.
