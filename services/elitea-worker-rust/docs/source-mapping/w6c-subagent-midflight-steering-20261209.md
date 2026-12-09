# Wave 6C — Phase-2 True Mid-Flight Subagent Bidirectional Steering (`Steer`)

**Date:** 2026-12-09  
**Base (`origin/main`):** `2aa1eec59`  
**Scope:** End-to-end subagent-targeted mid-flight steering across Protobuf/OpenAPI contracts (`libs/proto/`, `services/elitea-main/api/openapi/v2.yaml`), Go Main (`services/elitea-main/`), Rust Worker (`services/elitea-worker-rust/`), shared stream client (`libs/ts/client-core/`), and Web UI (`apps/elitea-web/`).

**Core security invariant:** Pipelines (`agent_type == "pipeline"` / `toolkit_type == "pipeline"` / `is_pipeline == true`) and **all pipeline descendants** NEVER allow steering — fail closed on every layer (Go HTTP/DB/gRPC, Rust Worker builder/task-locals/lease, and Web UI run-tree/footer/API).

---

## 1. Behavior Ported & Changed vs. Deliberately Not Changed

| Layer / Area | Previous Behavior | Wave 6C Implementation |
| --- | --- | --- |
| **Protobuf & OpenAPI Contracts** (`libs/proto/`, `v2.yaml`) | `ClaimSteeringMessagesRequestV1`, `SteeringMessageV1`, and HTTP steering schemas lacked `target_call_id`. | Added `target_call_id` to `ClaimSteeringMessagesRequestV1` (field `5`), `SteeringMessageV1` (field `4`), and `v2.yaml` (`SteeringMessageRequest`, `SteeringMessage`, `listChatExecutionSteering` optional query param); regenerated `control.pb.go`, `api.gen.go`, and Orval client. |
| **PostgreSQL Schema & Main Steering Authority** (`0362_execution_steering_target_call.sql`, `agent_steering.go`, `agent_steering_handoff.go`, `steering.go`, `composition.go`) | Steering was root-turn-only; injecting rows always inserted a top-level `chat_message_group` (`execution_steering_messages_injected`). | Migration `0362` adds nullable `target_call_id TEXT` with check constraint (`octet_length BETWEEN 1 AND 128 AND ~ '^[A-Za-z0-9_.:+=-]+$'`), partial claim index (`execution_steering_messages_target_claim_idx`), and updates `execution_steering_messages_injected` (`target_call_id IS NOT NULL OR message_id IS NOT NULL`). `QueueSteering` authorizes actor/project/ownership RBAC inside the write tx, validates active non-pipeline child targets (`chat_message_subagent_lanes` or `chat_message_trace_step`), refuses same-project and cross-project catalogue pipelines (`catalogueProjectID` `application_versions` lookup) + foreign non-catalogue targets + pipeline ancestors (`traceCallHasPipelineAncestor`) fail closed. `ClaimSteering` filters atomically by `target_call_id` (root claims `IS NULL`, child claims exact `target_call_id`), marks child steering `injected` via `injectChildSteeringMessage` without creating a root `chat_message_group`, populates `target_call_id` + hierarchy (`attachSteeringChildHierarchy`) across `QueueSteering`, `EditSteering`, `RemoveSteering`, and `injectChildSteeringMessage`, and excludes child rows from root client/server hand-off, `holdTurnEnded`, and carry-over (`AND target_call_id IS NULL`). |
| **Rust Worker Subagent Mid-Flight Steering** (`protocol/control.rs`, `state/writer_lease.rs`, `execution/agent_lease.rs`, `subagents.rs`, `application_tools.rs`, `model_scope.rs`, `ordinary.rs`, `application_pipeline.rs`) | Only root ordinary agent received `SteeringSource`; ephemeral subagents (`WorkerSubAgents`) and saved child agents (`LazyNestedAgent`) had no child-scoped steering source. | `protocol/control.rs` validates `valid_target_call_id` (`<= 128` ASCII `[A-Za-z0-9_.:+=-]+`) and fails closed on mismatched `SteeringMessageV1.target_call_id`. `ClaimLeaseStateProbe` maintains bounded child ledgers (`MAX_STEERING_CHILD_LEDGERS = 256` with bounded once-per-turn saturation `tracing::warn!`), exposes `SubAgentSteeringSource` (`TurnSteering` + `SteeringSource`) via `StateWriterLease::subagent_steering_source`, and flushes all child acks before settlement. `WorkerSubAgents::configure_builder` (`&child.agent_id`) and `ApplicationAgentTool::invoke_child` (`ctx.function_call_id()`) bind `SubAgentSteeringSource` + `ScopedModelCheckpoint` (`ModelCheckpointWriter`) ONLY when `!in_pipeline_subtree()`, `!pipeline_container`, and `steering_lease.is_some()`. `ApplicationPipelineTool::execute` enforces `with_pipeline_subtree`, and `pipeline.rs` and `orchestrator.rs` (`launch_capability`) never attach `steering_lease`. |
| **Web UI & Client Stream** (`libs/ts/client-core/src/stream/steering.ts`, `steeringApi.ts`, `transcriptRuns.ts`, `transcriptCloudLanes.ts`, `transcriptPipelineRuns.ts`, `ChatMessageList.tsx`, `TranscriptViewerPane.tsx`, `TranscriptSteerFooter.tsx`, `SteeringMessages.tsx`, `ownPendingSteering.ts`, `useChatSteering.ts`) | `ChatMessageList.tsx` prepended `[Guidance for ${safeName}]: ${text}` onto root steering; child items had no `targetCallId` routing or child footer history. | Removed `[Guidance for ...]` prefix workaround; `ExecutionRunNode.targetCallId` propagates for non-pipeline saved agents and ephemeral cloud lanes (`agentId`) and is stripped (`undefined`) on pipelines/pipeline descendants. `ChatMessageList.tsx` fails closed if `tier > 0 && !targetCallId`, omits `target_call_id` for root (`tier === 0`), sends `target_call_id` for `tier >= 1`, and excludes child items from root `own` / `SteeringMessages` / `useOwnPendingSteering` / `useChatSteering` hand-off. `TranscriptViewerPane` hydrates `listSteering(..., targetCallId)` on open (live & post-F5), and `TranscriptSteerFooter` renders scoped `pending` / `injected` child steering cleanly while `PipelineControlStrip` remains locked for all pipelines/descendants. |

Deliberately **not changed**: Root composer steering flow (`useChatSteering`), pipeline zero-steering guarantees, and legacy `NodeEventV1` frame count (`36`).

---

## 2. Changed & Added Paths

### Protobuf & Go Main (`libs/proto/`, `services/elitea-main/`)
- `libs/proto/elitea/runtime/v1/control.proto`, `libs/proto/gen/go/elitea/runtime/v1/control.pb.go`, `libs/proto/gen/python/elitea/runtime/v1/control_pb2.py`, `libs/proto/gen/python/elitea/runtime/v1/control_pb2.pyi` *(regenerated via `scripts/contract/generate_proto.sh`)*
- `services/elitea-main/migrations/shared/0362_execution_steering_target_call.sql` *(added)*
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
- `apps/elitea-web/src/shared/api/generated/**` *(regenerated via `check-generated-client.mjs --write` — 1 added, 4 updated)*
- `apps/elitea-web/src/entities/conversation/api/{steeringApi.ts,steeringApi.test.ts}`
- `apps/elitea-web/src/features/chat-messages/lib/{transcriptRuns.types.ts,transcriptRuns.ts,transcriptCloudLanes.ts,transcriptPipelineRuns.ts}`
- `apps/elitea-web/src/features/chat-messages/model/{ownPendingSteering.ts,useChatSteering.ts,transcriptViewerContext.tsx}`
- `apps/elitea-web/src/features/chat-messages/ui/chat-box/{ChatMessageList.tsx,SteeringMessages.tsx,TranscriptWorkbenchShell.tsx,TranscriptViewerPane.tsx,TranscriptSteerFooter.tsx,CalmTranscripts.test.tsx}`

---

## 3. §1 Performance, Durability, Resilience & Security + §2 Recovery + §3a Security Checklist

| Dimension | Guarantee & Verification |
| --- | --- |
| **Performance & Bounds** | `target_call_id` bounded `1..128` ASCII bytes (`[A-Za-z0-9_.:+=-]+`) in SQL check (`0362`), OpenAPI, Go, and Rust; `MAX_STEERING_CHILD_LEDGERS = 256` per run in `ClaimLeaseStateProbe`; partial Postgres index `execution_steering_messages_target_claim_idx` keeps unclaimed per-child claim scans O(pending-for-child). |
| **Durability & §2 Recovery** | Child steering uses claim-fenced `ClaimSteering` RPC + `SteeringLedger` (`taken` / `persisted` / `acknowledged`) bound into child `ModelCheckpointWriter` (or acknowledged immediately when checkpoint-less) and flushed across all child ledgers in `flush_steering_acknowledgements` before settlement. Crash before ack preserves row for re-claim; crash after ack keeps `injected` without duplicating to root `chat_message_group`. |
| **Isolation (§3a)** | `QueueSteering` authorizes actor + project + object in transaction and rejects `pipeline`, `pipeline`-ancestor trace calls, non-running children, malformed IDs, and foreign actors/projects. `ClaimSteering` atomically separates root (`IS NULL`) vs child (`= target_call_id`). Rust `parse_claim_steering_response` fails closed if server returns mismatched `target_call_id`. `IN_PIPELINE_SUBTREE` + `current_member_tool_pipelines()` + `steering_lease == None` forbid steering for all pipelines & pipeline descendants. |

---

## 4. Verification & Test Results (Observed After Final Edits)

| Component / Gate | Command | Result |
| --- | --- | --- |
| **Protobuf** | `bash scripts/contract/generate_proto.sh && buf lint libs/proto && buf build libs/proto` | Passed (exit `0`) |
| **Go Main Tests** | `go test -count=1 -race ./internal/api/v2/agentexecution/... ./internal/application/agentexecution/... ./internal/infra/db/repos/... ./internal/transport/runtimegrpc/control/... ./internal/infra/db/migrate/...`, `./internal/runtimecomposition/... -run NonExistentDummy`, `./internal/api/oapiserver/...`, and post-regen `go test -count=1 ./internal/transport/runtimegrpc/control/...` (`0.313s`) | Passed (`ok` across all 7 packages, exit `0`) |
| **Rust Format & Clippy** | `cargo fmt --all -- --check` & `cargo clippy --locked --offline --lib --tests -- -D warnings` | Passed (`0` warnings/errors in `elitea-worker-rust`, exit `0`) |
| **Rust Targeted Tests** | `cargo test --locked --offline --lib -- protocol::control execution:: agents::subagents agents::application_tools agents::orchestrator_tests agents::events_tests agents::pipeline_tests` | Passed (`798 passed; 0 failed; 4 ignored; 0 measured; 2822 filtered out`, exit `0`) |
| **Client Core** | `npm test` & `npm run typecheck` (`libs/ts/client-core`) | Passed (`328` tests / `69` suites + `tsc`, exit `0`) |
| **Web Static & Build** | `npm run typecheck`, `npm run lint -- --deny-warnings` (`7208` files), `check-budgets` (`8171` files), `check-layer-cycle` (`6557` modules), `check-dead-code`, `i18n-backfill --check` (`5851` files), `check-testid-namespace` (`3621` IDs), `check-generated-client` (`1469` files), `theme-gate -- --base` (10/10 checks, zero ratchet growth), `npm run build:app`, `check-legacy-runtime-name.mjs` (`25770` files) *(full static+build pass verified prior to final JS/TS test-only append; `tsc`, `oxlint --deny-warnings`, and Vitest re-run after final edit)* | Passed (all exit `0`) |
| **Web Vitest Suites** | `npx vitest run src/entities/conversation/api/steeringApi.test.ts src/features/chat-messages/ui/chat-box/CalmTranscripts.test.tsx src/features/chat-messages/model/useChatSteering.test.tsx src/features/chat-messages/model/useChatSteering.offer.test.tsx` | Passed (`4` files, `44/44` tests passed, exit `0`) |

---

## 5. Honest Notes & Follow-Ups

- PostgreSQL integration tests in `services/elitea-main/internal/infra/db/repos/agent_steering_postgres_integration_test.go` require a live `ELITEA_TEST_DATABASE_URL` Postgres instance; in the worktree unit run without a DB container, those DB-gated integration tests skip while Go SQL/unit tests and migration manifest checks pass.
- End-to-end live-model browser verification (Playwright against live Docker stack + SSE replay) is deferred to the combined Wave 6 browser verification pass.
