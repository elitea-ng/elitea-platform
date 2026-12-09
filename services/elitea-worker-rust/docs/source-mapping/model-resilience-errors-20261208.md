# Wave 5A — Model-Change Resilience, Permanently-Broken Chats, Clear Typed Errors & Reasoning Defaults (2026-12-08)

## Scope & Business Behavior Mapping

This change hardens model selection, retired-model fallback, summary-model recovery, reasoning defaults, cross-tenant authorization, and user/operator refusal diagnostics across `apps/elitea-web` and `services/elitea-main` without porting the current platform's silent error swallowing, stuck incompatible settings, or "lost, start over" failure modes:

- **Web (`apps/elitea-web`)**:
  - `src/pages/chat/useChatModelSettings.ts` & `src/pages/chat/index.tsx`: reads the project's model catalog (`useListModelsQuery`), suppresses `DEFAULT_TEMPERATURE` (`0.6`) injection when `supports_reasoning === true` or `reasoning_effort` is present, falls back retired persisted models to the catalog default while emitting explicit `temperature: null` when switching to a reasoning or sampling-restricted model (clearing stuck `temperature`), surfaces HTTP 400 / server errors via `serverErrorMessage` (`error` / `clearError` / `<ErrorToast>` in `ChatPage`), and reconciles local `settings` state back to the previous persisted state rather than silently reverting on next refetch.
  - `src/widgets/llm-model-selector/ui/LLMSettings.tsx`: `computeMissingDefaults` suppresses `DEFAULT_TEMPERATURE` (`0.6`) initialization when `modelSupportsReasoning(model)` is true.
  - `src/widgets/chat-box/ui/hooks/useChatBoxModelSelection.ts` & `src/widgets/chat-box/ui/ChatBox.tsx`: `handleSelectModel` passes `temperature: null` for reasoning models and `reasoning_effort: null` for non-reasoning models; `findSelectedModel` falls back cleanly on retired models while preserving strict project isolation; `resolveEffectiveLlmSettings` replaces retired model names/projects, removes `integration_uid`, and strips incompatible `temperature` / `reasoning_effort` before passing `effectiveLlmSettings` into `ChatBox` / `useChatBoxSend`.
  - `src/widgets/chat-box/ui/hooks/useChatBoxSend.helpers.ts`: `resolveSendModelName` and `resolveSendLlmSettings` guard `availableModels.length === 0`, enforce strict project-ID isolation, fall back retired models to `selectedModel`, and strip `integration_uid` and incompatible sampling/reasoning parameters.
  - **Deliberately not ported**: legacy UI silent swallow of settings `PUT` 400 failures, unconditional `0.6` temperature injection for reasoning models, and blank model pickers on retired models.
- **Go Main (`services/elitea-main`)**:
  - Ad-hoc LLM merging & validation (`internal/application/agentexecution/adhoc.go`): merges `request.LLMSettings` (`override`) onto `target.LLMSettings` (`dummy`) before validation, clears inherited `temperature` / `reasoning_effort` on model switches (`overrideModel != baseModel`) unless explicitly provided by `override`, lets explicit `nil` clear stuck keys, tolerates stale `dummy` fields when `override` sets a valid model, accepts `temperature: 0.0` (`< 0` lower bound), and returns typed `UnsupportedStartRefused(...)`.
  - Task, sub-agent & catalog model authorization & fallback (`internal/application/agentexecution/tools.go`, `subagent_models.go`): gates `selectCurrentAgentModel`, `fallbackTaskCatalogModel`, and `selectableCatalogModels` with `isAuthorizedCatalogModel(item, projectID, publicProjectID)` (requiring `Shared: true` on `publicProjectID`); falls back past stale `catalog.DefaultModelName` via authorized defaults/low-tier items or typed `RefusalModelUnavailable`; clamps `max_tokens` unconditionally to `selected.MaxOutputTokens`; strips caller-supplied `model_fallback` and communicates fallback status out-of-band via `CurrentApplicationVersionFallbackFreezer` (`FreezeCurrentApplicationVersionWithFallback`) so synthetic flags never enter frozen `Application` payloads.
  - Summary model resolution & user defaults (`internal/application/agentexecution/summary_model.go`, `internal/infra/db/repos/agent_context_policy.go`, `internal/domain/contextsettings/userdefaults.go`): validates `model_project_id` positivity prior to empty-`model_name` unset handling (`RefusalInvalidSummarySettings`); checks `social_users.default_summarization` first (if authorized) before `fallbackLowTierSummaryModel`; treats cleared `{"model_name": "", "model_project_id": 1}` as unset while enforcing `RefusalForeignProject`; clamps `max_tokens > limits.MaxOutputTokens` unconditionally; strips `temperature` unconditionally on sampling-restricted models (with delimiter-anchored `o1`/`o3`/`o4` detection that does not false-match `pro1`/`audio3`/`turbo4`) and on reasoning fallbacks, including inside `revalidateSummaryModelSnapshot`.
  - Continuation & Idle Compaction recovery (`internal/application/agentexecution/context_policy.go`, `pipeline_approval.go`, `continue.go`, `continue_static.go`, `continue_static_tools.go`, `idle_compaction.go`, `idle_compaction_admitter.go`, `internal/runtimecomposition/composition.go`): wires `IdleCompactionAdmitter.WithSummaryRevalidation` in `runtimecomposition` so idle compaction admission populates `ModelCatalog`, `PublicProjectID`, and `UserDefaultSummary` and revalidates frozen `SummaryModel` before worker admission; updates `Continue` routes to validate model fallback out-of-band without trusting JSON fields.
  - Typed refusals, SQL diagnosis & structured operator logging (`internal/application/agentexecution/start_refusal.go`, `internal/infra/db/repos/agent_start_diagnose.go`, `internal/infra/db/repos/agent_start.go`, `internal/api/v2/agentexecution/route.go`): registers typed `StartRefusal` codes and sentences; preserves uniform external missing responses (`conversation_missing`, `response_missing`) for non-participants before existence/state checks in `diagnoseCurrentAdhocTurnSQL` and `diagnoseCurrentRegenerationSQL`; guards `project_id::integer` cast with `~ '^[0-9]+$'`; mirrors `support_assistant_context` exemption in `diagnoseCurrentAdhocTurnSQL`; logs safe `refusal_codes` and IDs without prompts, secrets, or raw SQL.
  - Reasoning defaults migration (`migrations/shared/0354_model_reasoning_defaults_gpt6.sql`): idempotent `ON CONFLICT (name_pattern) DO NOTHING` seeds for `(^|[/.])gpt-6-chat` (`fixed_off`, priority 40), `(^|[/.])gpt-6` (`effort`, priority 50), and `(^|[/.])gpt-5\.[1-9]` (`effort`, priority 50).

## Changed Files

- `apps/elitea-web/src/shared/lib/prompt-payload.ts`
- `apps/elitea-web/src/pages/chat/index.tsx`
- `apps/elitea-web/src/pages/chat/index.test.tsx`
- `apps/elitea-web/src/pages/chat/useChatModelSettings.ts`
- `apps/elitea-web/src/pages/chat/useChatModelSettings.test.tsx`
- `apps/elitea-web/src/widgets/chat-box/ui/ChatBox.tsx`
- `apps/elitea-web/src/widgets/chat-box/ui/hooks/__mocks__/useChatBoxModelSelection.mock.ts`
- `apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxModelSelection.ts`
- `apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxModelSelection.test.ts`
- `apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxModelSelection.wire.test.tsx`
- `apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxSend.helpers.ts`
- `apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxSend.test.ts`
- `apps/elitea-web/src/widgets/llm-model-selector/ui/LLMSettings.tsx`
- `apps/elitea-web/src/widgets/llm-model-selector/ui/LLMSettings.test.tsx`
- `services/elitea-main/internal/api/v2/agentexecution/route.go`
- `services/elitea-main/internal/api/v2/agentexecution/route_unsupported_reason_test.go`
- `services/elitea-main/internal/application/agentexecution/adhoc.go`
- `services/elitea-main/internal/application/agentexecution/adhoc_test.go`
- `services/elitea-main/internal/application/agentexecution/context_policy.go`
- `services/elitea-main/internal/application/agentexecution/context_settings_gate_test.go`
- `services/elitea-main/internal/application/agentexecution/continue.go`
- `services/elitea-main/internal/application/agentexecution/continue_static.go`
- `services/elitea-main/internal/application/agentexecution/continue_static_tools.go`
- `services/elitea-main/internal/application/agentexecution/frozen_model_test.go`
- `services/elitea-main/internal/application/agentexecution/idle_compaction.go`
- `services/elitea-main/internal/application/agentexecution/idle_compaction_admitter.go`
- `services/elitea-main/internal/application/agentexecution/idle_compaction_test.go`
- `services/elitea-main/internal/application/agentexecution/pipeline_approval.go`
- `services/elitea-main/internal/application/agentexecution/start_refusal.go`
- `services/elitea-main/internal/application/agentexecution/subagent_models.go`
- `services/elitea-main/internal/application/agentexecution/summary_model.go`
- `services/elitea-main/internal/application/agentexecution/summary_model_test.go`
- `services/elitea-main/internal/application/agentexecution/tools.go`
- `services/elitea-main/internal/application/agentexecution/tools_test.go`
- `services/elitea-main/internal/domain/contextsettings/userdefaults.go`
- `services/elitea-main/internal/infra/db/migrate/manifest_test.go`
- `services/elitea-main/internal/infra/db/repos/agent_context_policy.go`
- `services/elitea-main/internal/infra/db/repos/agent_start.go`
- `services/elitea-main/internal/infra/db/repos/agent_start_diagnose.go`
- `services/elitea-main/internal/infra/db/repos/agent_start_diagnose_test.go`
- `services/elitea-main/internal/infra/db/repos/agent_start_diagnose_postgres_integration_test.go`
- `services/elitea-main/internal/infra/db/repos/model_reasoning_defaults_test.go`
- `services/elitea-main/internal/runtimecomposition/composition.go`
- `services/elitea-main/migrations/shared/0354_model_reasoning_defaults_gpt6.sql`
- `services/elitea-worker-rust/docs/source-mapping/README.md`
- `services/elitea-worker-rust/docs/source-mapping/model-resilience-errors-20261208.md`

## §1 Performance / Durability / Resilience / Security

| Property | Enforced in code (`path:line`) | Proving test | Measured result |
|---|---|---|---|
| Performance | `agent_context_policy.go:42` resolves conversation strategy + `default_summarization` in one query pair; `useChatModelSettings.ts:191` reuses the cached `['models', projectId]` query; `agent_start_diagnose.go:424` runs SQL diagnosis only after `pgx.ErrNoRows` inside a savepoint | `go test -race` across touched packages; `vitest` (`useChatModelSettings.test.tsx`, `useChatBoxModelSelection.wire.test.tsx`) | `1002` Go passes (`repos` + `agentexecution`) / `0` fails; `186/186` Web tests pass; zero extra DB round trips on healthy starts |
| Durability | `context_policy.go:122`, `continue.go:968`, `continue_static.go:305`, `idle_compaction.go:240`, `idle_compaction_admitter.go:78`, `composition.go:1022` revalidate frozen `SummaryModel` against the live catalog before worker admission; `0354_model_reasoning_defaults_gpt6.sql` uses `ON CONFLICT (name_pattern) DO NOTHING` | `TestContinuationRevalidatesRetiredSummaryAndAllowsRetiredAdhocModelFallback`, `TestIdleCompactionInputRevalidatesRetiredSummaryModelAgainstCatalog`, `TestIdleCompactionAdmitterSweepRevalidatesRetiredSummaryModel`, `TestEveryModelReasoningSeedCompiles`, `TestManifest` | Passed under `-race -count=1` |
| Resilience | `adhoc.go:415` merges `override` onto `dummy`, clears inherited `temperature`/`reasoning_effort` on model switches, allows `temperature: 0.0`; `tools.go:796,846` falls back past stale `DefaultModelName` and clamps `max_tokens` unconditionally; `summary_model.go:18,103,192` clamps `max_tokens`, strips `temperature` on sampling-restricted/reasoning fallbacks, and handles cleared `{"model_name":"","model_project_id":1}`; `prompt-payload.ts:50`, `useChatModelSettings.ts:125,155,247`, `index.tsx:344`, `LLMSettings.tsx:76`, `useChatBoxModelSelection.ts:107`, `ChatBox.tsx:184`, `useChatBoxSend.helpers.ts:81,107` | `TestCurrentAdhocSnapshotMergeAndValidationResilience`, `TestResolveCurrentAgentModelFallbackClampingAndTypedRefusals`, `TestSummaryModelResilienceFallbackClampingAndTenantIsolation`, `LLMSettings.test.tsx`, `index.test.tsx`, `useChatModelSettings.test.tsx`, `useChatBoxModelSelection.test.ts`, `useChatBoxModelSelection.wire.test.tsx`, `useChatBoxSend.test.ts` | `1002` Go pass / `0` fail; `186/186` Web vitest pass |
| Security | `tools.go:802,906,994` & `subagent_models.go:82` enforce `isAuthorizedCatalogModel` across direct, fallback, and sub-agent selection, strip any caller-supplied `model_fallback`, and report fallback out-of-band (`CurrentApplicationVersionFallbackFreezer`); `summary_model.go:49,54,124` enforces cross-tenant isolation (`RefusalForeignProject`) and validates `model_project_id` before unset handling; `agent_start_diagnose.go:196,316,367` prevents intra-project non-participant enumeration (`conversation_missing`, `response_missing`) and guards non-numeric `project_id` casts with `::bigint`; `route.go:846` logs safe `refusal_codes` + IDs only; `useChatBoxModelSelection.ts:80` & `useChatBoxSend.helpers.ts:74,81` enforce project isolation and empty-catalog safety | `TestResolveCurrentAgentModelFallbackClampingAndTypedRefusals`, `TestSelectableCatalogModelsMatchesTheScan`, `TestSummaryModelResilienceFallbackClampingAndTenantIsolation`, `TestContinuationModelSelectionRejectsCatalogFallback`, `TestDiagnoseAdhocAndRegenerationSQLInvariants`, `TestDiagnoseNonParticipantProducesUniformRefusal`, `TestWriteStartRequestErrorTypedRefusalsAndStructuredOperatorLogging`, `useChatBoxModelSelection.test.ts`, `useChatBoxSend.test.ts` | `0` fail; `govulncheck ./...` (`0` vulnerabilities in service code, `1` uncalled module advisory); `npm audit --omit=dev` (`4` pre-existing high vulns, `0` added) |

## §2 Recovery Guarantees

| Component × Phase | Class | Enforcing code (`path:line`) | Proving test |
|---|---|---|---|
| Main × admission (ad-hoc / agent / summary model resolution) | **R — Resume** / **I — Idempotent retry** | `adhoc.go:415`, `tools.go:796`, `summary_model.go:18`, `agent_context_policy.go:42` | `TestCurrentAdhocSnapshotMergeAndValidationResilience`, `TestResolveCurrentAgentModelFallbackClampingAndTypedRefusals`, `TestSummaryModelResilienceFallbackClampingAndTenantIsolation` |
| Main × HITL / output-limit / static continuation | **R — Resume** | `context_policy.go:122,175`, `pipeline_approval.go:65`, `continue.go:933,968`, `continue_static.go:305` | `TestContinuationRevalidatesRetiredSummaryAndAllowsRetiredAdhocModelFallback`, `TestContinuationModelSelectionRejectsCatalogFallback` |
| Main × idle compaction admission | **I — Idempotent retry** | `idle_compaction.go:189,240`, `idle_compaction_admitter.go:78`, `composition.go:1022`, `summary_model.go:192` | `TestIdleCompactionInputRevalidatesRetiredSummaryModelAgainstCatalog`, `TestIdleCompactionAdmitterSweepRevalidatesRetiredSummaryModel` |
| Main × refused turn / SQL no-row | **F — Typed failure** | `start_refusal.go:13`, `agent_start_diagnose.go:170,387,407`, `agent_start.go:896,984`, `route.go:840` | `TestDiagnoseAdhocAndRegenerationSQLInvariants`, `TestDiagnoseNonParticipantProducesUniformRefusal`, `TestWriteStartRequestErrorTypedRefusalsAndStructuredOperatorLogging` |
| Web × model selection & settings persistence | **I — Idempotent retry** / **F — Typed failure** | `prompt-payload.ts:50`, `useChatModelSettings.ts:125,155,247`, `index.tsx:344`, `LLMSettings.tsx:76`, `useChatBoxModelSelection.ts:70,107,133`, `ChatBox.tsx:184`, `useChatBoxSend.helpers.ts:81,107` | `LLMSettings.test.tsx`, `index.test.tsx`, `useChatModelSettings.test.tsx`, `useChatBoxModelSelection.test.ts`, `useChatBoxModelSelection.wire.test.tsx`, `useChatBoxSend.test.ts` |

## Verification Counts & Skips

- **Go (`services/elitea-main`)**:
  - Latest run (`go test -v -race -count=1 ./internal/infra/db/repos/... ./internal/application/agentexecution/...`): **2/2 packages ok**, **1002 passed**, **1249 skipped** (PostgreSQL integration tests including `TestPostgresDiagnoseCurrentApplicationTurnNamesTheFailedCondition` and `TestPostgresDiagnoseAdhocAndRegenerationNonEnumeration` skipped without `ELITEA_TEST_DATABASE_URL`), **0 failed**. (Broader 7-package check including `api/v2/agentexecution`, `migrate`, `contextsettings`, `configurations`, `runtimecomposition` also passed **1727 passed / 1278 skipped / 0 failed** alongside `govulncheck ./...` with **0 vulnerabilities** in service code).
- **Web (`apps/elitea-web`)**:
  - `npx vitest run src/pages/chat/ src/widgets/llm-model-selector/ui/ src/widgets/chat-box/ui/hooks/useChatBoxModelSelection src/widgets/chat-box/ui/hooks/useChatBoxSend.test.ts`: **20/20 files passed**, **186/186 tests passed**, **0 skipped**.
  - `npm run typecheck`: **0 errors**.
  - `npm run lint -- --deny-warnings` (`oxlint -c .oxlintrc.json --deny-warnings`): **0 warnings, 0 errors** (7158 files).
  - `node scripts/check-budgets.mjs`: **OK (8120 files within §3.5 budgets)**.
  - `npm run theme-gate`: **PASS (7-brand-pack & gates 1–9)**.
  - `npm run build:app`: **OK (built in 29.27s)**.
  - Prior full static gate pass (`check-layer-cycle.mjs`, `i18n-backfill.mjs --check`, `check-dead-code.mjs`, `check-testid-namespace.mjs`, `npm run check-handlers`, `npm audit --omit=dev`): **all OK** (4 pre-existing high vulns in `dompurify`/`ws`, 0 added).

## Follow-ups & Honest Limitations

- **Fixtures & Unit vs. Live PG / Browser Verification**: Unit/suite tests ran with unit stubs (`currentAgentModelCatalogStub`, `contextPolicyStub`, `stubDiagnoseExecutor`, MSW handlers). Live PostgreSQL verification and live browser verification were subsequently executed against the combined `w5verify` real-model stack (checkout `b942503bf`, `origin/main` `027bc175b` + Wave 5A `dac18b00a` + Wave 5B `a3010e715` + Wave 5C `5f5029764`) restored from `product-real-models-main-027bc175b.dump` (shared migration head `354`; `verify-profile`: `50 passed, 0 failed`):
  - **Images & §3b binary/asset checks**:
    - `ghcr.io/elitea-ng/elitea-main:w5-verify` (`sha256:885b34b5899a6856de9b4c45a78c50f9b7a6063c031448bb0743d385c39328e9`): `runtime.pipeline_trace.v1` count=1, `0354_model_reasoning_defaults_gpt6` count=2.
    - `ghcr.io/elitea-ng/elitea-worker-rust:w5-verify` (`sha256:e128454623d617098fd59c5c7d48299004ea5d6bf74f58c80db75547f3d89256`): `runtime.pipeline_trace.v1` count=1, `code_result_v1` count=1.
    - `ghcr.io/elitea-ng/elitea-web:w5-verify` (`sha256:e76bc305c99e9a1ab35e1594d947763728e1526bfc6bb247634c4a48f96be229`): bundle markers `chat-code-node-row` (`ClearChatButton-GNdldvgt.js`) and `chat-model-settings-error-toast` (`chat-DI_K6ptm.js`).
  - **Live PostgreSQL `TestPostgresDiagnose` run (`w5_pg_test` throwaway DB, dropped on exit)**: `ELITEA_TEST_DATABASE_URL=.../w5_pg_test?sslmode=require go test -v -count=1 ./internal/infra/db/repos -run 'TestPostgresDiagnose'` passed in `1.173s` (`TestPostgresDiagnoseCurrentApplicationTurnNamesTheFailedCondition` 11/11, `TestPostgresDiagnoseFailureLeavesTheTransactionUsable`, and `TestPostgresDiagnoseAdhocAndRegenerationNonEnumeration` 3/3).
  - **Real-browser verification (`http://w5verify.localhost:18520/app/`, zero mocks, live + F5 reload)**:
    - *Fixture honesty:* Chat `/app/chat/891` and Memory settings checks were driven through the Web UI as `admin@centry.user` (on the disposable `w5verify` DB only, `elitea_auth.identity_bindings.issuer` was rebound to `http://oidc.localhost:18528` to match port-base `18520`; the source `.dump` file was untouched).
    - **Scenario 1 (PASS):** Selected `GPT-6-luna`, opened and saved Model Settings (`Reasoning effort` / `Max tokens` / `Steps limit`, no `temperature` control rendered or sent) with `0` HTTP `>= 400` errors; sent a message (`Worked for <1s`, `LLM node: Thinking step` `global.openai.gpt-6-luna`), switched mid-chat to `Sonnet 5.5` and sent a follow-up (`0` HTTP `>= 400` errors), verified both turns survived **F5 reload**, and updated & saved Settings -> Memory (`GPT-6-luna (1)`).
