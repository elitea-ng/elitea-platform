# Wave 5 Follow-up — Real `Task brief` Parity, Lazy F5 Brief Hydration & Direct Parallel `CodeNode` Member Scoping

**Date:** 2026-12-09  
**Base (`origin/main`):** `3361c65f69e14ad1125278f3ef884a581b6a99a0` (post Wave 5 PRs `#3403`, `#3404`, `#3405`)  
**Scope:** Targeted Rust Worker (`services/elitea-worker-rust/src/agents/`) and Web UI (`apps/elitea-web/src/features/chat-messages/`) fixes plus source-mapping documentation — zero Go service edits and zero SQL migrations.

---

## 1. Business Behaviour Fixed vs. Deliberately Not Changed

| Area | Pre-Fix Symptom | Follow-up Implementation |
| --- | --- | --- |
| **Root pipeline `Task brief`** (`apps/elitea-web`) | `buildRootPipelineNode` synthesized `"${rootName} pipeline"` when no trigger brief existed. | `buildTranscriptRuns` tracks `lastUserPrompt` per turn and passes `triggerPrompt` into `buildRootPipelineNode`; `TranscriptTaskBrief` hides the toggle completely when empty instead of fabricating `<name> pipeline`. |
| **Child run `Task brief` & F5 hydration** (`apps/elitea-web`) | Child runs fell back to `"${block.name} (Tier ${tier})"`; after F5 reload (when `GET /message_traces` omits TOASTed `tool_inputs`), child runs either fell back to the placeholder or risked stealing inner tool inputs. | `resolveChildRunBrief` + `extractBriefFromToolInputs` (`transcriptBrief.ts`) resolve the brief strictly from the child's invocation wrapper row (unwrapping `task`/`prompt`/`input`/`query`/`message`, skipping `fanout_member` envelopes `{}` and inner MCP/toolkit/code steps). When absent post-F5, `TranscriptTaskBrief.tsx` lazily hydrates the wrapper step's `traceStepId` via `useTraceStepDetail`, remaining hidden for direct `CodeNode` branches and empty inputs. |
| **Direct Parallel/Map `CodeNode` member scoping** (`services/elitea-worker-rust`) | Direct `CodeNode` branches inside root `Parallel` / `Map` fan-outs (`parallel_compiler.rs`) emitted lifecycle/result steps without `parent_agent_*` attribution, detaching `Code node: gold_js_calc` onto Root while `T1 gold_js_calc` showed fallback `Toolkit call: gold_js_calc`. Live graph runs also initialize `PIPELINE_NODE_EVENT_SCOPE_STATE_KEY` to `Value::Null` (`Some(Value::Null)`), bypassing `.is_none()` checks. | `node_events.rs` introduces private zero-overhead `PipelineMemberScope::DirectInline(String)` (keeping `PipelineNodeEventSender` at 24 bytes) and `for_direct_fanout_member_branch` -> `for_direct_fanout_member_scope`, checking `matches!(PipelineNodeEventScope::from_state(parent_event_scope), Ok(None))` so both `None` and channel-default `Some(Value::Null)` stamp `FANOUT_INLINE_MEMBER_KEY` while nested (`Some(valid_scope)`) and malformed inputs fail closed. Unscoped `CodeNode` events inside the branch project `parent_agent_name`, `parent_agent_call_id` (`fo1_<sha256>`), and `parent_agent_path` LIVE and in Postgres. |
| **`code_result_v1` 2048B metadata headroom** (`services/elitea-worker-rust`) | Overlaying `parent_agent_name` / `parent_agent_call_id` / `parent_agent_path` onto `code_result_v1` metadata could push long `output_keys` close to Go's `2048`-byte cap (`currentAgentCodeResultMaxBytes`). | `code_result_trace.rs` extracts `wrapped_code_result_meta_len` and trims `output_keys` down under `MAX_CODE_RESULT_PRE_OVERLAY_BYTES = 1536` (`512B` reserved hierarchy headroom). |
| **`Parallel · N concurrent runs` (`SubAgentAccordion`) horizontal & vertical alignment** (`apps/elitea-web`) | `MuiAccordion.ts` sets `defaultProps.slots.heading = 'h2'`, replacing MUI's `all: 'unset'` `AccordionHeading` with a raw HTML `<h2>` carrying browser `margin-block: 0.83em`; meanwhile `delegationPrefix` (`Spawned` / `Called saved`) sat outside `<StyledAccordion>`, causing the pill row to drop ~20px below the prefix label and add dead vertical gap between sibling rows. | `SubAgentAccordion.tsx` resets `'& .MuiAccordion-heading': { all: 'unset', display: 'block', m: 0, width: '100%' }`, removes `pt: 0.5` from `styles.delegationPrefix`, and moves `delegationPrefix` inside `styles.chipGroup` before `pillWrapper` so prefix, pill, and kind badge align cleanly in one centered flex row without changing summary text/click semantics. |

Deliberately **not changed**: Go persistence validators (`MAX_CODE_RESULT_BYTES = 2048`), nested saved child pipelines (handled cleanly by `ParallelEventScope`), or pipeline zero-steering rules.

---

## 2. Changed & Added Paths

### Modified (`services/elitea-worker-rust/`)
- `src/agents/graph/node_events.rs` (`PipelineMemberScope`, `for_direct_fanout_member_branch`, `for_direct_fanout_member_scope`, `direct_fanout_member_scope_stamps_on_none_and_null_only`, `direct_fanout_member_inline_tier_stamps_unscoped_events_only`)
- `src/agents/graph/node_events_parallel.rs` (`member_scope` enum adapter)
- `src/agents/graph/node_events_parallel_tests.rs` (updated test helper for `PipelineMemberScope::Parallel`)
- `src/agents/graph/parallel_compiler.rs` (both recovered & non-recovered `CodeNode` branches call `events.for_direct_fanout_member_branch(execution)`)
- `src/agents/graph/code_result_trace.rs` (`MAX_CODE_RESULT_PRE_OVERLAY_BYTES`, `wrapped_code_result_meta_len`, `emit_code_result_reserves_hierarchy_headroom_within_2048_bytes`)
- `src/agents/events_tests.rs` (`make_inline_code_member_events`, `inline_code_fanout_member_projects_lifecycle_and_result_with_hierarchy_under_2048b`)

### Modified & Added (`apps/elitea-web/` & Docs)
- `src/features/chat-messages/lib/transcriptBrief.ts` *(added)*
- `src/features/chat-messages/ui/chat-box/TranscriptTaskBrief.tsx` *(added)*
- `src/features/chat-messages/ui/chat-box/transcriptBrief.test.tsx` *(added)*
- `src/features/chat-messages/lib/transcriptRuns.types.ts` (`BriefTraceStepRef`, `briefTraceStep`)
- `src/features/chat-messages/lib/transcriptPipelineRuns.ts` (`triggerPrompt`)
- `src/features/chat-messages/lib/transcriptRuns.ts` (`lastUserPrompt`, `resolveChildRunBrief`)
- `src/features/chat-messages/ui/chat-box/TranscriptViewerPane.tsx` (mounts `<TranscriptTaskBrief>`)
- `src/features/chat-messages/ui/sub-agent-section/SubAgentAccordion.tsx` (`.MuiAccordion-heading` reset + `delegationPrefix` inside `chipGroup`)
- `src/features/chat-messages/ui/sub-agent-section/SubAgentAccordion.test.tsx` (DOM flex-parent & zero-margin `h2` regression test)
- `services/elitea-worker-rust/docs/source-mapping/w5-followup-brief-code-parity-20261209.md` *(added)*
- `services/elitea-worker-rust/docs/source-mapping/README.md` (ledger bullet entry)

---

## 3. Verification & Test Results (Observed After Final Code Edit)

| Component / Gate | Command | Result |
| --- | --- | --- |
| **Rust Format** | `cargo fmt --all -- --check` | Passed (exit `0`) |
| **Rust Clippy (lib/tests)** | `cargo clippy --locked --offline --lib --tests -- -D warnings` | Passed (`0` warnings/errors, exit `0`) |
| **Rust Clippy (`sandbox-supervisor`)** | `cargo clippy --locked --offline --all-targets --features sandbox-supervisor -- -D warnings` | Passed (`0` warnings/errors, exit `0`) |
| **Rust Targeted Unit Tests** | `cargo test --locked --offline --lib -- agents::graph::node_events agents::graph::code_result_trace agents::events_tests agents::pipeline_tests` | Passed (`376 passed; 0 failed; 4 ignored; 3237 filtered out`, exit `0`) |
| **Go Main Code Repository Tests** | `go test -count=1 ./internal/infra/db/repos -run "Code"` | Passed (`ok ... 0.528s`, exit `0`) |
| **Web TypeScript** | `npm run typecheck` (`Node v24`) | Passed (`tsc --noEmit`, exit `0`) |
| **Web Oxlint** | `npm run lint -- --deny-warnings` | Passed (`0` warnings, `0` errors across `7190` files, exit `0`) |
| **Web Budgets** | `node scripts/check-budgets.mjs` | Passed (`OK — 8152 files`, exit `0`) |
| **Web Layer Cycles** | `node scripts/check-layer-cycle.mjs` | Passed (`6544` modules, `28974` deps, `0` errors, exit `0`) |
| **Web Dead Code** | `node scripts/check-dead-code.mjs` | Passed (`8275` project / `1853` entry files, Knip clean, exit `0`) |
| **Web i18n Backfill** | `node scripts/i18n-backfill.mjs --check` | Passed (`5838` files / `10698` sites / `8611` keys, exit `0`) |
| **Web TestID Namespace** | `node scripts/check-testid-namespace.mjs` | Passed (exit `0`) |
| **Web Theme Gate & Style Ratchet** | `style-ratchet-base.mjs` + `npm run theme-gate` vs merge-base `3361c65f69` | Passed (`10/10` gates PASS incl. exact `10-style-ratchet` parity and `7-brand-pack` `5/5`, exit `0`) |
| **Web Targeted Vitest Suites** | `npm run test:unit -- --maxWorkers=6 SubAgentAccordion.test.tsx CalmTranscripts.test.tsx v4PipelineTranscripts.test.tsx v4PipelineNodes.test.tsx transcriptBrief.test.tsx ApplicationAnswer.test.tsx ApplicationAnswerThinking.test.tsx ApplicationAnswerThinking.grouping.test.tsx` (+ earlier `v4PipelineStateReload.test.ts`, `traceSteps.test.ts`, `ChatBoxContinuation.test.tsx`) | Passed (`8/8` test files / `88/88` tests passed on final `SubAgentAccordion` edit; earlier `7/7` / `55/55` passed, exit `0`) |
| **Web Production Build** | `npm run build:app` | Passed (`vite build` built cleanly in `27.99s`, exit `0`) |
| **Legacy Runtime Name Check** | `node scripts/ci/check-legacy-runtime-name.mjs` | Passed (`25746` tracked files clean, exit `0`) |
| **Rust & Web Audits** | `cargo deny check advisories` / `npm audit --omit=dev` | Rust `advisories ok`, `bans ok`, `sources ok` (`0` new crates; pre-existing `licenses FAILED`). Web `4` pre-existing high advisories (`dompurify`, `ws` via `socket.io-client`; `0` deps modified/added). |

---

## 4. Performance, Durability, Resilience & Security Evidence (§1)

| Pillar | Enforced Mechanism & Evidence |
| --- | --- |
| **Performance** | `PipelineMemberScope` wraps both variants behind one `Option<Arc<...>>` so `PipelineNodeEventSender` remains 24 bytes (zero stack bloat across `Parallel` / `Map` compilations); `TranscriptTaskBrief` fetches `useTraceStepDetail` lazily ONLY when the user expands/views an active child run whose F5-reloaded wrapper has no inline `toolInputs`, and returns `null` immediately for `CodeNode` / empty branches. |
| **Durability** | Direct `CodeNode` fan-out members emit `code_lifecycle_v1` and `code_result_v1` with `parent_agent_name`, `parent_agent_call_id` (`fo1_<sha256>`), and `parent_agent_path` within `<= 2048` bytes (`MAX_CODE_RESULT_PRE_OVERLAY_BYTES = 1536`), persisting in `p_1.chat_message_trace_step` so F5 reloads restore identical child placement and JSON output without detached root cards. |
| **Resilience** | Root `Value::Null` defaults on `__elitea_pipeline_node_event_scope_v1` match `PipelineNodeEventScope::from_state(...)` (`Ok(None)`) uniformly with `None`, while malformed scope JSON (`Err(_)`) and already-nested saved scopes (`Ok(Some(_))`) fail closed without stamping `DirectInline`; `emit_code_result` deterministically shrinks long `output_keys` to preserve valid JSON metadata under `2048B`. |
| **Security (`rules/security.md`)** | `extractBriefFromToolInputs` renders via MUI text `<Typography>` (never HTML injection; XSS payload verified escaped in `transcriptBrief.test.tsx`); `resolveChildRunBrief` never surfaces inner MCP/toolkit arguments or raw `fanout_member` envelopes as another run's brief; Rust `DirectInline` validates `branch_ordinal < MAX_FANOUT_CHILDREN` and `valid_graph_id(owned_node)` while suppressing root failure hijacking; MCP tool delegation enforces explicit grant approval (`AUTHORIZATION_FAILED` observed when unapproved, `200` JSON-RPC after approval). No secrets, credentials, or local paths in tracked files. |

---

## 5. Recovery Guarantee Matrix (§2)

| Component × Phase | Class | Enforcing Code | Proving Test / Oracle |
| --- | --- | --- | --- |
| **Worker × Direct `CodeNode` Fan-out Member Scoping (`None` / `Value::Null` channel default)** | **R — Resume (hierarchy-preserving)** | `node_events.rs` (`for_direct_fanout_member_branch`, `for_direct_fanout_member_scope`), `parallel_compiler.rs`, `events.rs` | `direct_fanout_member_scope_stamps_on_none_and_null_only`, `inline_code_fanout_member_projects_lifecycle_and_result_with_hierarchy_under_2048b`, Postgres `w5fu` conv `37` rows `273,277,278,281,282` |
| **Worker × `code_result_v1` Post-Overlay Size Cap (`<= 2048B`)** | **I — Idempotent bounded emission** | `code_result_trace.rs` (`MAX_CODE_RESULT_PRE_OVERLAY_BYTES`, `wrapped_code_result_meta_len`) | `emit_code_result_reserves_hierarchy_headroom_within_2048_bytes`, Postgres `meta_bytes` `588..806` |
| **Web × Root & Child `Task brief` + Post-F5 Lazy Wrapper Hydration** | **R — Resume** | `transcriptBrief.ts`, `TranscriptTaskBrief.tsx`, `transcriptPipelineRuns.ts`, `transcriptRuns.ts` | `transcriptBrief.test.tsx`, Chromium LIVE + F5 on `w5fu` (`/app/chat/34`, `35`, `36`, `37`) |
| **Web × Direct `CodeNode` Fan-out Child Rendering (`T1 gold_js_calc`)** | **R — Resume** | `TranscriptViewerPane.tsx`, `pipelineTimelineItems.ts` | Chromium LIVE + F5 `/app/chat/37` (`Code node: gold_js_calc [javascript]` inside `T1 gold_js_calc`, 0 detached root cards, 0 `Task brief` toggle) |

---

## 6. Real-Model Stack (`w5fu`) Verification, Digests (§3b), Postgres & Control Parity Table

### Docker Image Digests & §3b Verification (`verify-profile`: `50 passed, 0 failed`)
- `ghcr.io/elitea-ng/elitea-worker-rust:w5fu`: `sha256:df67ce4147fdadab0a578f2f1c5b083e53134a496ace0d30420c3faed8a71b1d` (`stack.sh binary-check ... for_direct_fanout_member_branch`: `count=2`, OK)
- `ghcr.io/elitea-ng/elitea-web:w5fu`: `sha256:052135ccd934eac84cf6bb0e724968bc9ddd311dcd89818c2ace8e4ae5becdc7` (`stack.sh binary-check ... chat-transcript-task-brief-toggle`: `count=1`, OK)
- `ghcr.io/elitea-ng/elitea-main:w5-verify`: `sha256:3a2b9e4a5c1a3682f5091449289b294749190ac07502365b66b55c31a611323a` (`code result metadata exceeds 2048 bytes`: `count=1`, Go unchanged vs `w5-verify`)

### Postgres (`p_1.chat_message_trace_step`, Conversation `37`) & `mcp-mock` Proof
- `gold_js_calc` (`273` `fanout_member`, `277` `preparation`, `278` `hydration`, `281` `execution`, `282` `result`): ALL 5 rows carry `parent_agent_name = 'gold_js_calc'`, `parent_agent_call_id = 'fo1_76cf362d81ef3cae34dc98fe3d4dcabb4b4e8886c066db39bfcb1518a14f135b'`, `parent_agent_path = [{"name": "gold_js_calc", "call_id": "fo1_76cf362d81ef3cae34dc98fe3d4dcabb4b4e8886c066db39bfcb1518a14f135b", "sibling_ordinal": 1}]`, and `octet_length((attrs->'metadata')::text)` = `588`..`806` bytes (`<= 2048` limit). Row `282` stores `code_result_v1` (`"status": "completed"`, `phase_timings_ms: {"preparation": 1083, "hydration": 608, "execution": 626}`) and `tool_output` JSON (`gold_warehouse_js`).
- `w5fu-mcp-analyst` (`274`) & `echo` (`280`): scoped under `fo1_ef24514b53f1afdfe76c2e8c10c8f0402281b34a7c6c4b2c4357ed9542db1270`; `mcp-mock` container logs confirm live JSON-RPC sequence `initialize` (`200`), `notifications/initialized` (`202`), `tools/list` (`200`), `tools/call` (`200`).

### Control-by-Control Mockup Parity Table (Chromium Real Models, `0` Console Errors, `0` Page Errors, `0` HTTP `>= 400`)

| UI Control / Pipeline Feature | LIVE Status | Post-F5 Reload Status | Evidence Source |
| --- | --- | --- | --- |
| Root Pipeline `Task brief` (Prompt, no `"pipeline"` suffix) | PASS | PASS | Convs `34`, `35`, `36`, `37` |
| Python `Code node: bronze_extract` + `View details` phase modal | PASS | PASS | Conv `36` (`preparation`/`hydration`/`execution` + JSON) |
| `Transforms (3 steps)` (`StateModifier`, `SplitOut`, `Aggregate`) | PASS | PASS | Convs `36`, `37` |
| `Routed: quality_router -> silver_map` | PASS | PASS | Convs `36`, `37` |
| `Map -> Reduce` (`3 / 3`, `Completed (3)`, Reduce footer) | PASS | PASS | Convs `36`, `37` |
| Map Worker (`w5fu-etl-subpipe`) real `Task brief` + inner steps | PASS | PASS (lazy `useTraceStepDetail`) | Conv `36` (`Batch #0: ...`) |
| Parallel Saved Agent (`w5fu-mcp-analyst`) real `Task brief` + MCP `echo` (`GOLD-EMEA-W5FU`) | PASS | PASS (lazy `useTraceStepDetail` + modal) | Convs `36`, `37` |
| Parallel Direct `Code node: gold_js_calc [javascript]` scoped INSIDE `T1 gold_js_calc` | PASS | PASS | Conv `37` (0 detached Root cards, 0 `Task brief` toggle, modal `1.08s`/`609ms`/`626ms`) |
| Standalone `StateModifier: prepare_review` | PASS | PASS | Convs `36`, `37` |
| `Printer: steward_review` (`Paused for reply`) + `"Continue"` resume | PASS | PASS + 2nd F5 | Convs `36`, `37` |
| `LLM node: executive_summary` (`claude-haiku-5-5`, expandable `Thought for Ns`) | PASS | PASS | Convs `36`, `37` (Turn 2) |
| `State (N)` tab & `Execution \| State` switcher | PASS | PASS | Conv `36` (`State (13)`) |
| Boundary `w5fu-pure-json` (`Final Pipeline State JSON (3 keys)`) | PASS | PASS | Conv `34` |
| Boundary `w5fu-failing-code` (`PIPELINE_CODE_FAILED` + failed phase modal) | PASS | PASS | Conv `35` (`failing_py` failed phase timings) |
| Zero steering on Root & all Pipeline descendants | PASS | PASS | `"Pipeline execution · steering disabled · Guardrails appear inline"` |

---

## 7. Fixtures & Honest Limitations / Follow-Ups

- **Disposable stack fixture setup (`w5fu`):** All tests ran against a disposable `w5fu` stack (subsequently torn down cleanly with `--volumes`, leaving `0` `elitea-w5fu` containers and untouched source dumps). On that disposable database, `elitea_auth.identity_bindings.issuer` was rebound to the stack's OIDC port, synthetic MCP (`w5fu_mcp_echo` pointing to internal `mcp-mock`) / agent (`w5fu-mcp-analyst`) / pipeline fixtures (`w5fu-etl-subpipe`, `Wave 5 Followup Full Showcase`, `w5fu-pure-json`, `w5fu-failing-code`) were seeded in Project `1`, and delegation grant `id=1` was explicitly approved after confirming an unapproved run properly failed with `AUTHORIZATION_FAILED`.
- **Pre-existing out-of-scope UI observations (untouched here):**
  1. `State (N)` `writer:` badges show LIVE (`usePipelineStateHydration`) but are omitted on F5 reload because persisted trace hydration fetches `tool_output` JSON without separate writer attribution metadata.
  2. `w5fu-failing-code` `CodeNodeRow` modal shows safe catalog `phase_error: "Code execution failed."` without surfacing raw Python tracebacks in `code_result_v1` metadata (intended safety boundary).
  3. `w5fu-mcp-analyst` emitted two empty `Thought for <1s` (`has_thinking: false`) indicators live, which are filtered out on F5 reload.
