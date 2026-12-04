# Chat Message View, Thinking Steps Panel, `ask_user` UI, HITL Approval Cards, and Static Pause Card Polish (Track D — 2026-12-02)

Date: 2026-12-02
Branch: `feat/w2-chat-thinking-hitl-ui-polish`
Base: `origin/main` (`d0f9e52ab`)
Scope: Pure `apps/elitea-web` visual and ADR-0062 semantic-token polish across `src/features/chat-messages/ui/`. Leaves `widgets/sidebar/`, `error-trace/FailureReference.tsx`, `lib/{normaliseHitlInterrupts,hitlInterrupts}.ts`, `pages/skills/`, `features/skills/`, `widgets/chat-box/`, `widgets/llm-model-selector/`, `shared/ui/{page-frame,grid-table,status-chip}`, `pages/admin/Email.tsx`, and `features/settings/ui/personal-tokens/` untouched.

---

## 1. Business Behaviour Ported vs Deliberately Not Ported

### Ported / Aligned with `EliteaUI` (`projects/EliteaUI`) and ADR-0062
1. **Chat Message View** (`ApplicationAnswer`, `UserMessage`, `MessageAvatar`, `AnswerContent`, `AnswerMessageItems`, `ApplicationAnswerActions`, `ReplyActionButton`, `MessageMeta`):
   - **AI Answer Card Chrome**: Framed each assistant reply surface (`ApplicationAnswer.styles.ts:36`) with `theme.vars.palette.role.surface`, hairline `role.border`, `boxShadow.aiAnswer`, `radiusMd`, and `paddingX: 2` / `paddingY: 1.5` spacing scale units instead of the plain unframed `conversationBubbleSx(false)` stack, while preserving `width: '100%'` and `swarmChild` root styling (`ApplicationAnswer.styles.ts:6`).
   - **User Message Card & Edit Controls**: Styled `UserMessage` bubbles (`UserMessage.tsx:53`) with `role.selected` (tinted hairline `color-mix` with `role.primary`) for the signed-in reader and `role.surface` / `role.border` for other participants, elevated with `boxShadow.aiAnswer`. Replaced raw MUI `Button` edit controls (`Save and apply`, `Cancel`) with `BaseBtn` (`UserMessage.tsx`).
   - **Prose & Metadata Rhythm**: Unified `AnswerContent` (`AnswerContent.tsx:104`) and `AnswerMessageItems` (`AnswerMessageItems.tsx:162`) prose spacing (`gap: 1.5`, paragraph/list/blockquote/hr spacing), updated `MessageAvatar` (`temporary`/`woke up` pill chip), `ApplicationAnswerActions` (`memoriesUsed` pill badge + `role.elevated` menu paper), `ReplyActionButton`, and `MessageMeta` to use `role.*` semantic tokens and MUI spacing scale integers/halves.
2. **Thinking Steps Panel & Persisted Trace** (`ApplicationAnswerThinking`, `ActionView`, `SubAgentAccordion`, `PersistedMessageTrace`, `CloudSubAgents`):
   - **Thinking Accordion & Timeline Rail**: Framed the `"Thought for <duration>"` toggle as a pill trigger (`thinkingSlotSx`, `ApplicationAnswer.styles.ts:89`, consumed at `ApplicationAnswerThinking.tsx:349`) with a left hairline timeline rail (`2px solid role.border`) on expanded step blocks.
   - **Tool Step Rows & Status Badges**: Refactored `ActionView` (`ActionView.tsx:119`) into bordered step cards (`role.elevated` / `role.selected` / 10% `role.danger` wash via `color-mix` on `role.elevated`) with crisp hover states and a compact sibling status pill (`complete`, `processing`/`running`, `error`) while keeping `{action.name}` as a standalone text node (`role.signal` / `role.danger`) for exact accessibility and selector parity.
   - **Nested Sub-Agents & Persisted Trace / Cloud Sub-Agents**: Removed ad-hoc radius/border overrides in `SubAgentAccordion` (`SubAgentAccordion.tsx:102`) in favour of `radiusPill`, `role.*` colors, and left timeline border; brought `PersistedMessageTrace` (`PersistedMessageTrace.tsx:39`, `:78`, `:224`) onto the exact same outer pill + timeline rail + bordered step cards + `fontFamilyMono` input/output wells + `BaseBtn` Retry button; framed `CloudSubAgents` (`CloudSubAgents.tsx:74`) with elevated containers and monospace tool lines.
3. **`ask_user` Clarifying Prompt & Answer Summary** (`AnswerQuestionsControl`, `QuestionRow`, `AskUserAnswerSummary`):
   - **Prompt Card & Progress Badge**: Wrapped the prompt in `containerSx` (`ChatHitlActions.styles.ts:3`) via `AnswerQuestionsControl` (`AnswerQuestionsControl.tsx:74`) with `hitl-answer-progress` pill badge and `BaseBtn` action controls.
   - **Option Cards & Custom Input**: Rendered each option in `QuestionRow` (`QuestionRow.tsx:33`, `:81`) as an elevated interactive option row with visual radio/checkbox indicator (`BaseCheckbox` indicator + `<Button data-testid="hitl-answer-option-...">` preserving exact `{label}` `textContent` and `MuiButton-contained` picked class), sibling `option.description` text, `subtitle` header eyebrow, and custom-outlined `TextField`.
   - **Completed Summary Card**: Framed `AskUserAnswerSummary` (`AskUserAnswerSummary.tsx:38`) with `role.elevated`, `role.border`, `2px solid role.primary` left accent bar, and `boxShadow.aiAnswer`.
4. **HITL Approval Cards & Continue Panels** (`ChatHitlActions`, `BlockWithCommentControl`, `EditControl`, `AnswerApprovals`, `ChatContinue`):
   - **Sensitive Action & Approval Chrome**: Extracted `ChatHitlActions.styles.ts` (`:25` `sensitiveContainerSx`, `:44` `sensitiveActionBlockSx`, `:77` `paramsWrapperSx`) with `role.warning` left accent bar, inset `role.surface` action summary block, and collapsible monospace parameter inspector (`SensitiveActionParams`), aligned across `ChatHitlActions` (`:277`), `BlockWithCommentControl` (`:35`), `AnswerApprovals` (`:67`), and `ChatContinue` (`:222`).
5. **Static Interrupt & Printer Pause Card** (`StaticPauseCard`):
   - Upgraded `StaticPauseCard` (`StaticPauseCard.tsx:29`, `:68`) with elevated card chrome, `role.signal` left accent bar, inset `chat-static-pause-content` well, hairline-separated `chat-static-pause-guidance` footer, `role.danger` alert text, and `BaseBtn` `✓ Continue` action.

### Deliberately Not Ported (and Preserved Invariants)
- **Legacy MUI palette aliases & raw CSS units**: Legacy `EliteaUI` `.jsx` patterns using hardcoded hex colors, off-scale `rem`/`px` literals (`0.75rem`, `6px`), or un-tokened `text.secondary` / `primary.main` reads were NOT ported; everything maps to ADR-0062 `theme.vars.palette.role.*`, `theme.vars.shape.*`, and the spacing scale `[0, 0.5, 1, 1.5, 2, 3, 4, 6, 8]`.
- **StaticPauseCard semantics & test contract**: Kept `chat-static-pause-content` and `chat-static-pause-guidance` strictly separated and omitted any text input box on `StaticPauseCard` (matching `StaticPauseCard.tsx:5` and track scope boundaries).
- **Unsafe HTML sinks**: Never introduced `dangerouslySetInnerHTML`, unsanitized Markdown, or raw inline `style=` HTML attributes; Markdown rendering continues through `shared/ui/Markdown/Markdown.tsx`.
- **Test selector & DOM contracts**: Preserved all `data-testid` attributes, exact `action.name` text isolation in `ActionView`, and exact option `{label}` `textContent` on `hitl-answer-option-*`.

---

## 2. Changed Paths

### New Style Modules
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswer.styles.ts` (`:6` `answerRootSx`, `:36` `answerSurfaceSx`, `:59` `swarmAgentBadgeSx`, `:71` `swarmAccordionSlotSx`, `:89` `thinkingSlotSx`)
- `apps/elitea-web/src/features/chat-messages/ui/chat-hitl-actions/ChatHitlActions.styles.ts` (`:3` `containerSx`, `:25` `sensitiveContainerSx`, `:44` `sensitiveActionBlockSx`, `:77` `paramsWrapperSx`)

### Modified Chat, Thinking, Trace & Sub-Agent UI Components
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswer.tsx` (`:106`)
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/UserMessage.tsx` (`:190`)
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/MessageAvatar.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/AnswerContent.tsx` (`:104`)
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/AnswerMessageItems.tsx` (`:162`)
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswerActions.tsx` (`:204`)
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ReplyActionButton.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/MessageMeta.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswerThinking.tsx` (`:314`)
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/PersistedMessageTrace.tsx` (`:224`)
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/CloudSubAgents.tsx` (`:74`)
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/StaticPauseCard.tsx` (`:68`)
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/AnswerApprovals.tsx` (`:67`)
- `apps/elitea-web/src/features/chat-messages/ui/ActionView.tsx` (`:119`)
- `apps/elitea-web/src/features/chat-messages/ui/sub-agent-section/SubAgentAccordion.tsx` (`:102`)
- `apps/elitea-web/src/features/chat-messages/ui/chat-hitl-actions/AnswerQuestionsControl.tsx` (`:74`)
- `apps/elitea-web/src/features/chat-messages/ui/chat-hitl-actions/QuestionRow.tsx` (`:81`)
- `apps/elitea-web/src/features/chat-messages/ui/chat-hitl-actions/AskUserAnswerSummary.tsx` (`:38`)
- `apps/elitea-web/src/features/chat-messages/ui/chat-hitl-actions/BlockWithCommentControl.tsx` (`:35`)
- `apps/elitea-web/src/features/chat-messages/ui/chat-hitl-actions/EditControl.tsx` (`:32`)
- `apps/elitea-web/src/features/chat-messages/ui/chat-hitl-actions/ChatHitlActions.tsx` (`:277`)
- `apps/elitea-web/src/features/chat-messages/ui/chat-continue/ChatContinue.tsx` (`:222`)

### Modified Tests & Documentation
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswer.test.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswer.approvals.test.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/ApplicationAnswerThinking.test.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/PersistedMessageTrace.test.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-hitl-actions/ChatHitlActions.answer.test.tsx`
- `apps/elitea-web/src/features/chat-messages/ui/chat-hitl-actions/ChatHitlActions.parity.test.tsx`
- `apps/elitea-web/e2e/snapshots/visual/chat-message-classes.visual.spec.ts-snapshots/chat-message-classes-visual-linux.png`
- `apps/elitea-web/e2e/snapshots/visual/chat-message-classes.visual.spec.ts-snapshots/chat-message-classes-light-visual-linux.png`
- `apps/elitea-web/e2e/snapshots/visual/chat-team-presence.visual.spec.ts-snapshots/chat-live-avatars-visual-linux.png`
- `apps/elitea-web/e2e/snapshots/visual/chat-team-presence.visual.spec.ts-snapshots/chat-local-work-team-readonly-visual-linux.png`
- `services/elitea-worker-rust/docs/source-mapping/web-chat-thinking-hitl-polish-20261202.md` (this file)
- `services/elitea-worker-rust/docs/source-mapping/README.md`

---

## 3. Tests & Gate Verification (Observed After Final Code/Test Edits)

| Check / Command | Scope | Result | Notes |
|---|---|---|---|
| `npx vitest run --config vitest.config.ts --project node src/features/chat-messages/ui/` | All chat-messages UI tests | **49/49 files, 354/354 tests PASS** (`0` skipped) | Run after all UI & test edits |
| `npx vitest run --config vitest.config.ts --project node ...` (9 targeted files: `ApplicationAnswer`, `ApplicationAnswer.approvals`, `ApplicationAnswerThinking`, `ApplicationAnswerThinking.grouping`, `PersistedMessageTrace`, `UserMessage`, `AskUserAnswerSummary`, `ChatHitlActions.answer`, `ChatHitlActions.parity`) | Direct modified components & parity suites | **9/9 files, 96/96 tests PASS** (`0` skipped) | Re-verified in 8.10s |
| `npm run typecheck` | Full `apps/elitea-web` TypeScript | **PASS** (exit 0) | No type errors |
| `npm run lint -- --deny-warnings` (`oxlint -c .oxlintrc.json --deny-warnings`) | Full `apps/elitea-web` lint | **PASS** (0 warnings, 0 errors) | ADR-0062 custom rules enforced |
| `node scripts/check-budgets.mjs` | `§3.5` file/hook/prop budgets across 7,930 files | **PASS** (`check-budgets: OK`) | `ApplicationAnswer.tsx`, `ChatHitlActions.tsx`, `ApplicationAnswerThinking.tsx` kept `< 400` lines via `.styles.ts` splits |
| `node scripts/check-testid-namespace.mjs` | 7,924 source files, 3,459 static test ids | **PASS** (`OK`) | Zero namespace collisions |
| `node scripts/i18n-backfill.mjs --check` | 5,660 files, 10,413 `t()` calls, 8,346 keys | **PASS** (`OK`) | Zero unbacked new i18n keys |
| `node scripts/check-layer-cycle.mjs` | 6,351 modules, 28,068 dependencies | **PASS** (`OK`, 0 errors/warnings) | Preserves FSD layer rules |
| `node scripts/check-dead-code.mjs` | 8,049 project files, 1,772 entry files | **PASS** (`OK`) | No unused style exports |
| `npm run theme-gate -- --base ...` | Checks 1–10 vs merge-base `d0f9e52ab` | **PASS** (`theme-gate: OK`) | **Reduced** ratchet debt globally (`spacing-rem`: 2187 → 2122, `spacing-off-scale`: 204 → 200, `legacy-palette`: 1787 → 1746, `spacing-px`: 70 → 70, `mui-dialog`: 89 → 89, `mui-switch`: 40 → 40) |
| `npm run build && node scripts/check-bundle-budget.mjs && node scripts/check-bundle-secrets.mjs` | Production Vite build + gzip budget + 889 bundle secret scan | **PASS** | `app` initial 282.1 KiB gzip (756 chunks), `admin` initial 417.7 KiB gzip (104 chunks); 0 secret hits |
| `node scripts/check-stale-disclosure.mjs` | Stale disclosure scan (3 files, 10 claims, 10 probes) | **PASS** (`OK`) | — |
| `npm audit --omit=dev` | Production JS dependency audit | **0 new advisories** | 3 pre-existing high (`GHSA-37g9-w4hg-h9qr` in `ws` via `engine.io-client`/`socket.io-client`; `package.json`/`package-lock.json` untouched) |
| Full repo `npm run test:unit` (all ~2,196 files) | Full `apps/elitea-web` unit suite | **PASS in CI (`ci-web`) + targeted locally** | `ci-web` all 93/93 checks green on PR `#3211` |
| Combined disposable real-model stack rehearsal (`w2rehearse`) | Live browser (`http://w2rehearse.localhost:18520/app/`, real OIDC `admin@centry.user`, `global.openai.gpt-5.6-luna`) | **PASS** (then torn down `--volumes`) | See §6a below (`binary-check` OK, reload verified) |

---

## 4. Performance, Durability, Resilience & Security

| Property | Enforcing Mechanism (`path:line`) | Proving Test / Gate | Measured Result |
|---|---|---|---|
| **Performance** | `ApplicationAnswer.styles.ts:6` & `UserMessage.tsx:43` (`fontKerning: 'none'`), `SubAgentAccordion.tsx:125` (`unmountOnExit: true` collapse mounting), `ChatHitlActions.tsx` & `ChatContinue.tsx:197` (`Collapse` lazy reveal for parameters/OAuth metadata), `ApplicationAnswer.styles.ts` shared `sx` objects outside render loops | `npm run build && check-bundle-budget.mjs`; `ApplicationAnswerThinking.test.tsx`; `PersistedMessageTrace.test.tsx` | Initial `app` gzip 282.1 KiB within budget; 0 per-render dynamic `<style>` allocations in message cards |
| **Durability** | Pure presentation layer over persisted message items, trace steps, and HITL interrupt payloads: preserves `AnswerQuestionsControl.tsx:74` id-keyed `answers` submission, `AskUserAnswerSummary.tsx:42` lazy `useTraceStepDetail` reload fetch, `StaticPauseCard.tsx:68` isolated `printerMessage`/`guidanceText` props, and `PersistedMessageTrace.tsx:224` persisted-step Retry flow | `ChatHitlActions.answer.test.tsx` (9/9), `AskUserAnswerSummary.test.tsx`, `PersistedMessageTrace.test.tsx`, `ApplicationAnswer.approvals.test.tsx` (11/11) | 100% pass; reload hydration, `ask_user` summary extraction, and static pause continuation payloads unchanged |
| **Resilience** | `ActionView.tsx:50` (`BaseModal` error boundary around `ToolModal` detail failures), `StaticPauseCard.tsx:92` (`role="alert"` error banner without blocking retry), `QuestionRow.tsx:93` fallback text input when `options.length === 0`, `ChatContinue.tsx:270` graceful missing-details fallback allowing tool skip, bounded wrapping (`overflowWrap: 'anywhere'` in `PersistedMessageTrace.tsx:35` & `wordBreak: 'break-word'` in `UserMessage.tsx:80`) | `ApplicationAnswer.approvals.test.tsx`, `ChatHitlActions.answer.test.tsx`, `ChatHitlActions.parity.test.tsx`, `UserMessage.test.tsx` | 100% pass; empty options, missing OAuth metadata, long tokens, and pause errors render without layout overflow or crashes |
| **Security (§3a Pure-Web UI Pass)** | Pure React JSX rendering (`{text}` children auto-escaped), zero `dangerouslySetInnerHTML`, zero inline `style=` HTML attributes injected from tool/LLM/trace data, markdown delegated to `shared/ui/Markdown/Markdown.tsx`, strict CSP headers unchanged; `theme-gate` checks 1–10 pass with zero external origins or forked assets | `check-bundle-secrets.mjs` (889 bundle files, 0 hits), `git diff` secret scan (clean), `theme-gate` (`PASS`), `npm audit --omit=dev` (0 new advisories), `PersistedMessageTrace.test.tsx`, `ApplicationAnswer.test.tsx` | Zero XSS sinks, zero sensitive credential exposure, zero dependency changes |

### `rules/security.md` Category Applicability (Pure-Web UI PR)
- **Trust boundaries & identity / AuthN / Object-level AuthZ**: N/A — pure UI styling/layout refactor in `apps/elitea-web`; no auth headers, endpoints, RPCs, or token minting modified.
- **Input, parsing & amplification / Injection & XSS**: Applicable to rendering untrusted LLM output, trace `tool_inputs`/`tool_output`, `ask_user` labels/descriptions, and `StaticPauseCard` content — all rendered via React text interpolation (`Typography`) or `shared/ui/Markdown`, with zero `dangerouslySetInnerHTML`, zero raw `style` attributes, and preserved CSP compatibility.
- **Egress & SSRF / Secrets / Supply chain**: Applicable via bundle secret scan (`check-bundle-secrets.mjs`: 0 hits), diff secret scan (clean), and `npm audit --omit=dev` (0 new advisories; zero lockfile edits).
- **Cross-layer differentials / Agentic delegation / TOCTOU / Sandbox / RCE**: N/A — no Main/Worker contracts, parsers, delegation scopes, or sandbox code paths touched.

---

## 5. Recovery Guarantees (§2)

This PR modifies **presentation and styling only** inside `apps/elitea-web/src/features/chat-messages/ui/`. Underlying NATS, PostgreSQL, Go Main, and Rust Worker durability and resume mechanics are untouched; browser-side state rendering after reconnect/reload behaves identically to `origin/main`:

| Component | Phase | Class | Enforcing Code (`path:line`) | Proving Test / Gate |
|---|---|---|---|---|
| Web / Browser | Output delivery & acknowledgement | **R — Resume** | `ApplicationAnswer.tsx:106`, `PersistedMessageTrace.tsx:224`, `AskUserAnswerSummary.tsx:42` | `ApplicationAnswer.test.tsx`, `PersistedMessageTrace.test.tsx`, `AskUserAnswerSummary.test.tsx` |
| Web / Browser | HITL pause and decision (`ask_user`, sensitive tool, toolkit auth) | **R — Resume** | `AnswerQuestionsControl.tsx:74`, `ChatHitlActions.tsx:277`, `ChatContinue.tsx:222` | `ChatHitlActions.answer.test.tsx`, `ChatHitlActions.parity.test.tsx`, `ApplicationAnswer.approvals.test.tsx` |
| Web / Browser | Static pause & Printer interrupt card | **R — Resume** | `StaticPauseCard.tsx:68`, `AnswerApprovals.tsx:67` | `ApplicationAnswer.approvals.test.tsx` |
| Web / Browser | Tool detail error / trace step load failure | **F — Typed failure** | `ActionView.tsx:50`, `PersistedMessageTrace.tsx` (Retry control) | `PersistedMessageTrace.test.tsx` |

---

## 6. Fixtures, Combined Rehearsal Evidence & Honest Follow-ups
- **Fixtures**: Unit/Vitest tests construct mock props/stores/query clients directly (`*.test.tsx`). Live rehearsal restored `product-real-models-main-ce2756fad.dump` and created interactive conversations (`887`, `889`, `890`, `891`) via UI using real model `global.openai.gpt-5.6-luna` (never `E2E-MOCK-MODEL`) plus inspected seeded Project `2` paused HITL thread `880`.
- **Combined Disposable Real-Model Stack Acceptance (`w2rehearse`, torn down after evidence capture):**
  - Stack: `production-profile.pre-defaults-20261019/stack.sh up --name w2rehearse --port-base 18520` merging `#3211`–`#3215` over `origin/main` `6339962a8`; `verify-profile` `50 passed, 0 failed`; migrations at head (`shared=299`, `tenant=256`, `agentstate=17`).
  - Image & binary-check (§3b): `ghcr.io/elitea-ng/elitea-web:w2-rehearse` (`id=ee2f1860514cf8210be983004bf5d9aa1c07adefd11ce666792c6ae154a2e740`, `/usr/share/nginx/html`, `"Orchestrator mode is active"` `count=2`, `"Package files"` `count=2`).
  - Browser (`BROWSER_HOST_FACTS` verified origins `http://w2rehearse.localhost:18520`, `http://oidc.localhost:18528`; no mocks):
    - Framed AI answer cards & expandable timeline Thinking Steps rail verified live on real-model chat `/app/chat/887` (`global.openai.gpt-5.6-luna`) and nested agent `/app/chat/890` (`Full Name Resolver`, ID `9`, version `11`), and verified persistent across full `page.reload()`.
    - Styled HITL `⚠️ Sensitive Action Authorization Required` card (`c1mockmcp20261008.reverse`, `Parameters ▸`, `Authorize`, `Block`, `Block with Comment`) verified live on seeded paused thread `/app/chat/880` (`pm1084 FU226 sensitive node`, `w2rehearse_step_103`).
    - Screenshots archived locally outside repo: `browser_evidence/2d90d553-26e8-4008-8eb4-e72240149b8b/{w2rehearse_step_31_shot_1.png,w2rehearse_step_33_shot_1.png,w2rehearse_step_85_shot_1.png}`, `final_step_103.png`.
    - Stack torn down immediately (`stack.sh down --name w2rehearse --volumes`, zero remaining containers, temporary branch/worktree & `:w2-rehearse` tags removed).
- **Follow-ups**:
  1. **Interactive `ask_user` / live `StaticPauseCard` click-through**: Seeded `Hitl_node` (`ID=6`) had pre-existing legacy node-ID validation errors in the dump and `Gate5 HITL history` (`ID=130`) completed `LLM_1` without pausing at `HITL_1`, so `ask_user` and `StaticPauseCard` rendering remain proven by `354/354` Vitest + Storybook/Playwright visual tests (`ChatHitlActions.answer.test.tsx`, `AskUserAnswerSummary.test.tsx`, `ApplicationAnswer.approvals.test.tsx`), while live browser rehearsal verified the real-model framed answer cards, Thinking Steps rail, and sensitive-tool HITL card.
  2. **Ratchet cleanup**: `apps/elitea-web/src/features/chat-messages/` still holds pre-existing baseline debt in untouched files/lines (`spacing-rem`, `legacy-palette`) that can continue to be burned down in follow-up Web PRs.
