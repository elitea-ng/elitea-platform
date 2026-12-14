# Wave 6C — Phase-2 True Mid-Flight Subagent Bidirectional Steering (`Steer`)

**Date:** 2026-12-09 (rebased & browser/DB/409 evidence recorded 2026-12-13)  
**Base (`origin/main`):** `1ec96cb4933bc7e5a283ace085ccd4104c9fd641`  
**Scope:** End-to-end subagent-targeted mid-flight steering across Protobuf/OpenAPI contracts (`libs/proto/`, `services/elitea-main/api/openapi/v2.yaml`), Go Main (`services/elitea-main/`), Rust Worker (`services/elitea-worker-rust/`), shared stream client (`libs/ts/client-core/`), Web UI (`apps/elitea-web/`), and regenerated Mobile client (`apps/elitea-mobile/`).

**Core security invariant:** Pipelines (`agent_type == "pipeline"` / `toolkit_type == "pipeline"` / `is_pipeline == true`) and **all pipeline descendants** NEVER allow steering — fail closed on every layer (Go HTTP/DB/gRPC, Rust Worker builder/task-locals/lease, and Web UI run-tree/footer/API).

---

## 1. Behavior Ported & Changed vs. Deliberately Not Changed

| Layer / Area | Previous Behavior | Wave 6C Implementation |
| --- | --- | --- |
| **Protobuf & OpenAPI Contracts** (`libs/proto/`, `v2.yaml`) | `ClaimSteeringMessagesRequestV1`, `SteeringMessageV1`, and HTTP steering schemas lacked `target_call_id`. | Added `target_call_id` to `ClaimSteeringMessagesRequestV1` (field `5`), `SteeringMessageV1` (field `4`), and `v2.yaml` (`SteeringMessageRequest`, `SteeringMessage`, `listChatExecutionSteering` optional query param); regenerated `control.pb.go`, `api.gen.go`, and Orval client. |
| **PostgreSQL Schema & Main Steering Authority** (`0390_execution_steering_target_call.sql`, `agent_steering.go`, `agent_steering_handoff.go`, `steering.go`, `composition.go`) | Steering was root-turn-only; injecting rows always inserted a top-level `chat_message_group` (`execution_steering_messages_injected`). | Migration `0390` adds nullable `target_call_id TEXT` with check constraint (`octet_length BETWEEN 1 AND 128 AND ~ '^[A-Za-z0-9_.:+=-]+$'`), partial claim index (`execution_steering_messages_target_claim_idx`), and updates `execution_steering_messages_injected` (`target_call_id IS NOT NULL OR message_id IS NOT NULL`). `QueueSteering` authorizes actor/project/ownership RBAC inside the write tx, validates active non-pipeline child targets (`chat_message_subagent_lanes` or `chat_message_trace_step`), refuses same-project and cross-project catalogue pipelines (`catalogueProjectID` `application_versions` lookup) + foreign non-catalogue targets + pipeline ancestors (`traceCallHasPipelineAncestor`) fail closed. `ClaimSteering` filters atomically by `target_call_id` (root claims `IS NULL`, child claims exact `target_call_id`), marks child steering `injected` via `injectChildSteeringMessage` without creating a root `chat_message_group`, populates `target_call_id` + hierarchy (`attachSteeringChildHierarchy`) across `QueueSteering`, `EditSteering`, `RemoveSteering`, and `injectChildSteeringMessage`, and excludes child rows from root client/server hand-off, `holdTurnEnded`, and carry-over (`AND target_call_id IS NULL`). |
| **Rust Worker Subagent Mid-Flight Steering** (`protocol/control.rs`, `state/writer_lease.rs`, `execution/agent_lease.rs`, `subagents.rs`, `application_tools.rs`, `model_scope.rs`, `ordinary.rs`, `application_pipeline.rs`) | Only root ordinary agent received `SteeringSource`; ephemeral subagents (`WorkerSubAgents`) and saved child agents (`LazyNestedAgent`) had no child-scoped steering source. | `protocol/control.rs` validates `valid_target_call_id` (`<= 128` ASCII `[A-Za-z0-9_.:+=-]+`) and fails closed on mismatched `SteeringMessageV1.target_call_id`. `ClaimLeaseStateProbe` maintains bounded child ledgers (`MAX_STEERING_CHILD_LEDGERS = 256` with bounded once-per-turn saturation `tracing::warn!`), exposes `SubAgentSteeringSource` (`TurnSteering` + `SteeringSource`) via `StateWriterLease::subagent_steering_source`, and flushes all child acks before settlement. `WorkerSubAgents::configure_builder` (`&child.agent_id`) and `ApplicationAgentTool::invoke_child` (`ctx.function_call_id()`) bind `SubAgentSteeringSource` + `ScopedModelCheckpoint` (`ModelCheckpointWriter`) ONLY when `!in_pipeline_subtree()`, `!pipeline_container`, and `steering_lease.is_some()`. `ApplicationPipelineTool::execute` enforces `with_pipeline_subtree`, and `pipeline.rs` and `orchestrator.rs` (`launch_capability`) never attach `steering_lease`. |
| **Web UI & Client Stream** (`libs/ts/client-core/src/stream/steering.ts`, `steeringApi.ts`, `transcriptRuns.ts`, `transcriptCloudLanes.ts`, `transcriptPipelineRuns.ts`, `ChatMessageList.tsx`, `TranscriptViewerPane.tsx`, `TranscriptSteerFooter.tsx`, `SteeringMessages.tsx`, `ownPendingSteering.ts`, `useChatSteering.ts`) | `ChatMessageList.tsx` prepended `[Guidance for ${safeName}]: ${text}` onto root steering; child items had no `targetCallId` routing or child footer history. | Removed `[Guidance for ...]` prefix workaround; `ExecutionRunNode.targetCallId` propagates for non-pipeline saved agents and ephemeral cloud lanes (`agentId`) and is stripped (`undefined`) on pipelines/pipeline descendants. `ChatMessageList.tsx` fails closed if `tier > 0 && !targetCallId`, omits `target_call_id` for root (`tier === 0`), sends `target_call_id` for `tier >= 1`, and excludes child items from root `own` / `SteeringMessages` / `useOwnPendingSteering` / `useChatSteering` hand-off. `TranscriptViewerPane` hydrates `listSteering(..., targetCallId)` on open (live & post-F5), and `TranscriptSteerFooter` renders scoped `pending` / `injected` child steering cleanly while `PipelineControlStrip` remains locked for all pipelines/descendants. |

Deliberately **not changed**: Root composer steering flow (`useChatSteering`), pipeline zero-steering guarantees, and legacy `NodeEventV1` frame count (`36`).

---

## 2. Changed & Added Paths

### Protobuf & Go Main (`libs/proto/`, `services/elitea-main/`)
- `libs/proto/elitea/runtime/v1/control.proto`, `libs/proto/gen/go/elitea/runtime/v1/control.pb.go`, `libs/proto/gen/python/elitea/runtime/v1/control_pb2.py`, `libs/proto/gen/python/elitea/runtime/v1/control_pb2.pyi` *(regenerated via `scripts/contract/generate_proto.sh`)*
- `services/elitea-main/migrations/shared/0390_execution_steering_target_call.sql` *(added)*
- `services/elitea-main/internal/infra/db/migrate/manifest_test.go`
- `services/elitea-main/api/openapi/v2.yaml`, `services/elitea-main/internal/api/generated/api.gen.go` *(regenerated)*
- `services/elitea-main/internal/application/agentexecution/{steering.go,steering_test.go}`
- `services/elitea-main/internal/api/v2/agentexecution/{steering.go,steering_test.go}`
- `services/elitea-main/internal/infra/db/repos/{agent_steering.go,agent_steering_test.go,agent_steering_handoff.go,agent_steering_postgres_integration_test.go,agent_steering_handoff_postgres_integration_test.go}`
- `services/elitea-main/internal/runtimecomposition/composition.go`
- `services/elitea-main/internal/transport/runtimegrpc/control/{steering.go,steering_test.go}`

### Rust Worker (`services/elitea-worker-rust/`)
- `src/protocol/control.rs` (`MAX_STEERING_TARGET_CALL_ID_BYTES`, `valid_target_call_id`, `steering_request`, `claim_steering`, `parse_claim_steering_response`, `steering_target_tests`)
- `src/state/writer_lease.rs` (`StateWriterLease::subagent_steering_source`)
- `src/execution/{agent_lease.rs,agent_lease_tests.rs}` (`MAX_STEERING_CHILD_LEDGERS`, `SubAgentSteeringSource`, `claim_subagent_steering`, `flush_steering_acknowledgements`, `subagent_steering_ledger_cap_admits_256_and_refuses_257th`)
- `src/agents/{subagents.rs,subagents_tests.rs,ordinary.rs,model_scope.rs,application_tools.rs,application_pipeline.rs}`
- `docs/source-mapping/w6c-subagent-midflight-steering-20261209.md` *(added)*, `docs/source-mapping/README.md`

### Shared Client & Web UI (`libs/ts/client-core/`, `apps/elitea-web/`)
- `libs/ts/client-core/src/stream/{steering.ts,steering.test.ts}`
- `apps/elitea-web/src/shared/api/generated/**` *(regenerated via `orval --config orval.config.ts`)*
- `apps/elitea-mobile/src/api/generated/elitea.gen.ts` *(regenerated via `npm run contract:gen`)*
- `apps/elitea-web/src/entities/conversation/api/{steeringApi.ts,steeringApi.test.ts}`
- `apps/elitea-web/src/features/chat-messages/lib/{transcriptRuns.types.ts,transcriptRuns.ts,transcriptCloudLanes.ts,transcriptPipelineRuns.ts}`
- `apps/elitea-web/src/features/chat-messages/model/{ownPendingSteering.ts,useChatSteering.ts,transcriptViewerContext.tsx}`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/{ChatMessageList.tsx,SteeringMessages.tsx,TranscriptWorkbenchShell.tsx,TranscriptViewerPane.tsx,TranscriptSteerFooter.tsx,CalmTranscripts.test.tsx}`

---

## 3. §1 Performance, Durability, Resilience & Security + §2 Recovery + §3a Security Checklist

| Dimension | Guarantee & Verification |
| --- | --- |
| **Performance & Bounds** | `target_call_id` bounded `1..128` ASCII bytes (`[A-Za-z0-9_.:+=-]+`) in SQL check (`0390`), OpenAPI, Go, and Rust; `MAX_STEERING_CHILD_LEDGERS = 256` per run in `ClaimLeaseStateProbe`; partial Postgres index `execution_steering_messages_target_claim_idx` keeps unclaimed per-child claim scans O(pending-for-child). |
| **Durability & §2 Recovery** | Child steering uses claim-fenced `ClaimSteering` RPC + `SteeringLedger` (`taken` / `persisted` / `acknowledged`) bound into child `ModelCheckpointWriter` (or acknowledged immediately when checkpoint-less) and flushed across all child ledgers in `flush_steering_acknowledgements` before settlement. Crash before ack preserves row for re-claim; crash after ack keeps `injected` without duplicating to root `chat_message_group`. |
| **Isolation (§3a)** | `QueueSteering` authorizes actor + project + object in transaction and rejects `pipeline`, `pipeline`-ancestor trace calls, non-running children, malformed IDs, and foreign actors/projects. `ClaimSteering` atomically separates root (`IS NULL`) vs child (`= target_call_id`). Rust `parse_claim_steering_response` fails closed if server returns mismatched `target_call_id`. `IN_PIPELINE_SUBTREE` + `current_member_tool_pipelines()` + `steering_lease == None` forbid steering for all pipelines & pipeline descendants. |

---

## 4. Verification & Test Results (Observed Post-Rebase onto `origin/main` `1ec96cb49`)

| Component / Gate | Command | Result |
| --- | --- | --- |
| **Protobuf & API Codegen** | `bash scripts/contract/generate_proto.sh`, `oapi-codegen@v2.7.2`, `orval --config orval.config.ts`, `apps/elitea-mobile` `contract:gen && contract:check` | Passed (Go/Python stubs + `1508` Web Orval files + `70` Mobile paths synced, exit `0`) |
| **Go Main Tests, Vet & `govulncheck`** | `go test -race -count=1 ./internal/infra/db/migrate/... ./internal/infra/db/repos/... ./internal/application/agentexecution/... ./internal/api/v2/agentexecution/... ./internal/transport/runtimegrpc/control/... ./internal/runtimecomposition/... ./internal/api/oapiserver/...`, `go vet ./...`, `go run golang.org/x/vuln/cmd/govulncheck@latest ./...` | Passed (`ok` across all `7` packages, `Head(shared)==390`, `govulncheck`: `No vulnerabilities found`, exit `0`) |
| **Rust Format, Clippy, Tests & `cargo deny`** | `cargo fmt --all -- --check`, `cargo clippy --offline --lib --tests -- -D warnings`, targeted `cargo test --offline --lib` (`protocol::control`, `execution::agent_lease`, `agents::subagents`, `agents::ordinary`, `agents::application_tools`, `agents::application_pipeline`, `agents::model_scope`, `steering`), `cargo deny --all-features check advisories` | Passed (`55 + 28 + 10 + 90 + 59 + 57 + 40 + 12 = 351 passed; 0 failed`; `cargo deny`: `advisories ok`, exit `0`) |
| **Client Core & Mobile** | `@elitea/client-core` `npm test && npm run typecheck`; `apps/elitea-mobile` `contract:check && typecheck && lint && test:scripts` | Passed (`330` tests / `69` suites + `tsc`; Mobile `70` paths + `tsc`/`expo lint` `0` + `119/119` script tests, exit `0`) |
| **Web Static Gates & Vitest (`apps/elitea-web`, `npm ci --prefer-offline`)** | `npm run typecheck`, `npm run lint -- --deny-warnings` (`0/0`), `check-generated-client.mjs` (`1508` files), `i18n-backfill.mjs --check` (`5984` files), `check-budgets.mjs` (`8362` files), `check-layer-cycle.mjs` (`6693` modules / `29664` deps), `check-testid-namespace.mjs` (`3750` IDs), `check-legacy-runtime-name.mjs`, `style-ratchet-base.mjs` + `theme-gate -- --base`, targeted `vitest run` (`steeringApi.test.ts`, `CalmTranscripts.test.tsx`), `npm audit --omit=dev`, `npm audit` | Passed (`10/10` `theme-gate` PASS with `0` ratchet growth; `2/2` Vitest files `22/22` passed; `npm audit --omit=dev` `0`, full `18 moderate` pre-existing devDeps; exit `0`) |

---

## 4a. Real-Browser Verification (`w6verify` Production Profile Stack)

Executed on disposable production-profile stack `w6verify` (`http://w6verify.localhost:18560/app/`, **no mocks**, `verify-profile: 50 passed, 0 failed`) running combined Wave 6A+6B+6C images built from the pre-rebase merge branch prior to final rebase onto `origin/main` (`1ec96cb49`):

- **Images & §3b Binary Checks:**
  - `ghcr.io/elitea-ng/elitea-main:w6-verify` (`sha256:1054be9435e6ff34d3dd7c72059db6d53cc24967f58998634b29e90b6efac311`, `target_call_id` count=42)
  - `ghcr.io/elitea-ng/elitea-worker-rust:w6-verify` (`sha256:a49cf896429cc2479cb65afa1c8cd2061cc262f6d98025e58f5fa79cb8d13bf93`, `target_call_id` count=8)
  - `ghcr.io/elitea-ng/elitea-web:w6-verify` (`sha256:f6f4125114d9040eeba0c85057a1e03c5c876803e2e1a67ebad8e34207757f24`, `target_call_id` count=2)
- **True Mid-Flight Subagent Steering (`/app/chat/52`, `w6c-parent-agent` -> `w6c-stepwise-subagent`):**
  - `response_message_id`: `2a3c4465-0257-5726-8440-60c1e8bba98c`, `execution_id`: `43ce825e5c82e7e8ca75b2e6fa09e825`, `target_call_id`: `tooluse_cosprIZPZYjT0kceMY9m8Y`.
  - Opened live running `w6c-stepwise-subagent` viewer (`step_81_shot_1.png`, active `TranscriptSteerFooter`: `"Message this subagent in place..."` + `Steer`) and submitted mid-flight steer (`In Step 6 include W6C-STEER-TOKEN-99 and mention this mid-flight steer in your summary.`): `POST /api/v2/elitea_core/task/prompt_lib/1/2a3c4465-0257-5726-8440-60c1e8bba98c/steering` -> `HTTP 202` with `target_call_id: "tooluse_cosprIZPZYjT0kceMY9m8Y"`, `message_id: null`.
  - Verified live `"Delivered"` pill inside child viewer with zero leakage to root chat (`step_81_shot_2.png`), completion + post-F5 reload (`step_85_shot_1.png`, `GET .../steering?target_call_id=tooluse_cosprIZPZYjT0kceMY9m8Y` -> `HTTP 200`, `injected_at: "2026-12-09T20:54:57.484796Z"`, all 6 `echo` steps Complete), and Step 6 modal post-F5 (`step_90_shot_1.png`: `INPUT: {"text":"STEP-6 W6C-STEER-TOKEN-99"}`, `OUTPUT: {"output":"STEP-6 W6C-STEER-TOKEN-99"}`).
  - Postgres `elitea_runtime.execution_steering_messages`: `1` row (`execution_id=43ce825e5c82e7e8ca75b2e6fa09e825`, `target_call_id=tooluse_cosprIZPZYjT0kceMY9m8Y`, `state=injected`, `message_id IS NULL`, `injected_at=2026-12-09 20:54:57.484796+00`).
- **Zero-Steering Pipeline Negative Enforcement (`/app/chat/57`, `w6a-showcase-pipeline`):**
  - Root pipeline & child drill-down (`w6a-subpipe`, `w6a-responses-mcp-agent`) rendered `"Pipeline execution · steering disabled · Guardrails appear inline"` with `0` Steer inputs (`step_224_shot_1_04b_w6a_child_drilldown_no_steer.png`).
  - Direct API negative check `POST /api/v2/elitea_core/task/prompt_lib/1/e0262538-dab8-5d02-a350-44e15197f7e7/steering` on `chat/57` Turn 1 returned `HTTP 409` (`{"error":"steering_not_supported","message":"This turn cannot take a message while it runs."}`). `0` unexpected HTTP `>= 400` responses during browser flow.

### Control-by-Control Mockup Parity Table (§4a)

| Control | Mockup Expectation | Observed LIVE | Observed Post-F5 | Screenshot |
| --- | --- | --- | --- | --- |
| Running subagent `TranscriptSteerFooter` (`chat/52`) | Placeholder `"Message <name> in place..."` + enabled `Steer` button while subagent runs | Pass (`Message this subagent in place...` + `Steer`) | Transitions cleanly to completed footer while preserving child transcript | `step_81_shot_1.png` |
| Child steering pill & isolation (`chat/52`) | Shows queued -> `Delivered` inside steered child viewer ONLY (zero root composer leak) | Pass (`Delivered` inside child viewer, root chat clean) | Hydrated via `GET .../steering?target_call_id=...` with `injected_at` | `step_81_shot_2.png`, `step_85_shot_1.png` |
| Steered child Step 6 tool modal (`chat/52`) | Step 6 `echo` carries mid-flight steer token `W6C-STEER-TOKEN-99` | Pass (6/6 Complete) | `INPUT`/`OUTPUT` `STEP-6 W6C-STEER-TOKEN-99` preserved after F5 | `step_90_shot_1.png` |
| Pipeline & pipeline-child zero-steering lock (`chat/57`) | Notice `"Pipeline execution · steering disabled · Guardrails appear inline"` + `0` Steer inputs on root & children; API returns `409` | Pass (disabled banner on root + `w6a-subpipe`/`w6a-responses-mcp-agent`; `POST` -> `409`) | Identical after 1st & 2nd F5 reloads | `step_224_shot_1_04b_w6a_child_drilldown_no_steer.png` |

**Fixture Provenance (`w6verify`):** Baseline real-model Postgres dump; `w6c-stepwise-subagent` and `w6c-parent-agent` created in Project `#1` with pending attach delegation grant approved via `POST /api/v2/elitea_core/delegation_grant/prompt_lib/1/{app}/{id}/approve` (`HTTP 200`).

---

## 5. Honest Notes & Follow-Ups

- PostgreSQL integration tests in `services/elitea-main/internal/infra/db/repos/agent_steering_postgres_integration_test.go` require a live `ELITEA_TEST_DATABASE_URL` Postgres instance; in the worktree unit run without a DB container, those DB-gated integration tests skip while Go SQL/unit tests and migration manifest checks (`Head(shared)==390`) pass.
- **Pre-rebase browser stack note:** Live browser, `409` curl, and Postgres acceptance on `w6verify` ran on the combined Wave 6 build prior to final rebase onto `origin/main` `1ec96cb49`; post-rebase static, Go, Rust, `client-core`, Web, and Mobile gates all re-ran and passed.
