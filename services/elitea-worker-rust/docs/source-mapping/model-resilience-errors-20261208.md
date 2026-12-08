# Wave 5A — Model-Change Resilience, Permanently-Broken Chats, Clear Typed Errors & Reasoning Defaults (2026-12-08)

## Scope & Business Behavior Mapping

This change hardens model selection, retired-model fallback, summary-model recovery, reasoning defaults, and user/operator refusal diagnostics across `apps/elitea-web` and `services/elitea-main` without porting the current platform's silent error swallowing, stuck incompatible settings, or "lost, start over" failure modes:

- **Web (`apps/elitea-web`)**:
  - `src/pages/chat/useChatModelSettings.ts`: reads the project's model catalog (`useListModelsQuery`), suppresses `DEFAULT_TEMPERATURE` (`0.6`) injection when `supports_reasoning === true` or `reasoning_effort` is present (and strips stale `temperature: null` on reasoning models), falls back retired persisted models to the catalog default while stripping incompatible `temperature`/`reasoning_effort`, and surfaces HTTP 400 / server errors via `serverErrorMessage` (`error` / `clearError` / optional `onError`) while reconciling local `settings` state back to the previous persisted state rather than silently reverting on next refetch.
  - `src/widgets/chat-box/ui/hooks/useChatBoxModelSelection.ts`: `handleSelectModel` passes `temperature: null` when switching to a reasoning model (`supports_reasoning === true`) and `reasoning_effort: null` when switching to a non-reasoning model so `PUT /api/v2/elitea_core/entity_settings/...` succeeds cleanly instead of failing 400; `findSelectedModel` falls back to `selectedModel` / default when `llm.settings.model_name` is retired/absent from `modelsData.items` while preserving strict project isolation when a same-named model exists in another project.
  - `src/widgets/chat-box/ui/hooks/useChatBoxSend.helpers.ts`: `resolveSendModelName` and `resolveSendLlmSettings` support optional `availableModels` catalog fallback to `selectedModel` and strip incompatible `temperature` / `reasoning_effort` parameters when sending on existing chats.
  - **Deliberately not ported**: legacy UI silent swallow of settings `PUT` 400 failures, unconditional `0.6` temperature injection for reasoning models, and blank model pickers on retired models.
- **Go Main (`services/elitea-main`)**:
  - Ad-hoc LLM merging & validation (`internal/application/agentexecution/adhoc.go`): merges `request.LLMSettings` (`override`) onto `target.LLMSettings` (`dummy`) before validation so explicit `nil` clears conflicting `temperature` / `reasoning_effort` stuck on `dummy` and stale legacy `dummy` fields do not block turns where `override` selects a valid model; fixes `temperature` floor to `< 0` (`0.0` is valid, matching `summary_model.go`).
  - Task & catalog model fallback (`internal/application/agentexecution/tools.go`): `resolveCurrentAgentModel` falls back even when `catalog.DefaultModelName` is stale/missing from `catalog.Items` (preferring shared/project defaults, low-tier, then authorized catalog items), clamps stored `max_tokens` to `selected.MaxOutputTokens` on fallback, emits typed `StartRefusal` codes (`RefusalInvalidLLMSettings`, `RefusalModelUnavailable`), and marks authorized server-side fallback (`version["model_fallback"]`, stripped prior to resolution so callers cannot forge it).
  - Summary model resolution & user defaults (`internal/application/agentexecution/summary_model.go`, `internal/infra/db/repos/agent_context_policy.go`, `internal/domain/contextsettings/userdefaults.go`): when a conversation's snapshotted `summary_llm_settings.model_name` is retired/absent, checks the actor's current `social_users.default_summarization` model FIRST (if configured & authorized) before `fallbackLowTierSummaryModel`; treats cleared `{"model_name": "", "model_project_id": 1}` as unset/fallback instead of 422 while still enforcing cross-tenant isolation (`RefusalForeignProject`); clamps `max_tokens > limits.MaxOutputTokens` on both fallback and non-fallback models; strips inherited `temperature` when falling back to reasoning or sampling-restricted models (`gpt-6`, `gpt-5`, `o1`/`o3`/`o4`, `sonnet-5`, `opus-5`, `opus-4.7`/`4.8`, `fable-5`, `mythos-5`/`preview`).
  - Continuation & Idle Compaction recovery (`internal/application/agentexecution/context_policy.go`, `continue.go`, `continue_static.go`, `continue_static_tools.go`, `idle_compaction.go`): revalidates frozen `SummaryModel` against the current catalog on `Continue` (normal + static + static tools) and `IdleCompactionInput` (when `ModelCatalog` is provided) via shared `revalidateSummaryModelSnapshot`; allows safe authorized catalog-default fallback (`model_fallback: true`) in `validateContinuationModelSelection` for paused ad-hoc turns whose original model was retired, while refusing unauthorized/explicit mismatches with typed `RefusalContinuationMismatch`.
  - Typed refusals, SQL diagnosis & structured operator logging (`internal/application/agentexecution/start_refusal.go`, `internal/infra/db/repos/agent_start_diagnose.go`, `internal/infra/db/repos/agent_start.go`, `internal/api/v2/agentexecution/route.go`): registers typed `StartRefusal` codes and sentences (`RefusalInvalidLLMSettings`, `RefusalInvalidSummarySettings`, `RefusalInvalidContextPolicy`, `RefusalDummyParticipantMissing`, `RefusalResponseMissing`, `RefusalQuestionMissing`, `RefusalRegenerationActor`, `RefusalRegenerationItems`, `RefusalContinuationMismatch`, `RefusalToolkitInvalid`, `RefusalNestedAgentInvalid`); adds savepoint-protected `diagnoseAdhocNoRow` and `diagnoseRegenerationNoRow` preserving non-enumerating 404/missing responses; logs `slog.WarnContext` with `refusal_codes` and safe entity/conversation IDs (zero prompts, secrets, or raw SQL).
  - Reasoning defaults migration (`migrations/shared/0354_model_reasoning_defaults_gpt6.sql`): idempotent `ON CONFLICT (name_pattern) DO NOTHING` seeds for `(^|[/.])gpt-6-chat` (`fixed_off`, priority 40), `(^|[/.])gpt-6` (`effort`, priority 50), and `(^|[/.])gpt-5\.[1-9]` (`effort`, priority 50).

## Changed Files

- `apps/elitea-web/src/pages/chat/useChatModelSettings.ts`
- `apps/elitea-web/src/pages/chat/useChatModelSettings.test.tsx`
- `apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxModelSelection.ts`
- `apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxModelSelection.test.ts`
- `apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxModelSelection.wire.test.tsx`
- `apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxSend.helpers.ts`
- `apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxSend.test.ts`
- `services/elitea-main/internal/application/agentexecution/adhoc.go`
- `services/elitea-main/internal/application/agentexecution/adhoc_test.go`
- `services/elitea-main/internal/application/agentexecution/tools.go`
- `services/elitea-main/internal/application/agentexecution/tools_test.go`
- `services/elitea-main/internal/application/agentexecution/summary_model.go`
- `services/elitea-main/internal/application/agentexecution/summary_model_test.go`
- `services/elitea-main/internal/application/agentexecution/context_policy.go`
- `services/elitea-main/internal/application/agentexecution/context_settings_gate_test.go`
- `services/elitea-main/internal/application/agentexecution/continue.go`
- `services/elitea-main/internal/application/agentexecution/continue_static.go`
- `services/elitea-main/internal/application/agentexecution/continue_static_tools.go`
- `services/elitea-main/internal/application/agentexecution/idle_compaction.go`
- `services/elitea-main/internal/application/agentexecution/idle_compaction_test.go`
- `services/elitea-main/internal/application/agentexecution/start_refusal.go`
- `services/elitea-main/internal/domain/contextsettings/userdefaults.go`
- `services/elitea-main/internal/infra/db/repos/agent_context_policy.go`
- `services/elitea-main/internal/infra/db/repos/agent_start_diagnose.go`
- `services/elitea-main/internal/infra/db/repos/agent_start.go`
- `services/elitea-main/internal/infra/db/repos/model_reasoning_defaults_test.go`
- `services/elitea-main/internal/infra/db/migrate/manifest_test.go`
- `services/elitea-main/internal/api/v2/agentexecution/route.go`
- `services/elitea-main/internal/api/v2/agentexecution/route_unsupported_reason_test.go`
- `services/elitea-main/migrations/shared/0354_model_reasoning_defaults_gpt6.sql`

## §1 Performance / Durability / Resilience / Security

| Property | Enforced in code (`path:line`) | Proving test | Measured result |
|---|---|---|---|
| Performance | `agent_context_policy.go:42` (`ContextStrategyWithUserSummary`) resolves both conversation strategy and `social_users.default_summarization` in one query pair with zero extra round trips; `useChatModelSettings.ts:192` reuses the deduplicated `['models', projectId]` React Query entry; `agent_start_diagnose.go:403` runs SQL diagnosis only after `pgx.ErrNoRows` inside a savepoint | `go test -race` across `agentexecution`, `repos`, `contextsettings`; `vitest` (`useChatModelSettings.test.tsx`, `useChatBoxModelSelection.wire.test.tsx`) | All unit suites pass; zero added DB round trips on healthy starts |
| Durability | `context_policy.go:122`, `continue.go:968`, `continue_static.go:305`, `idle_compaction.go:240` revalidate frozen `SummaryModel` against the current catalog before worker admission; `0354_model_reasoning_defaults_gpt6.sql` uses `ON CONFLICT (name_pattern) DO NOTHING` to preserve operator edits | `TestContinuationRevalidatesRetiredSummaryAndAllowsRetiredAdhocModelFallback`, `TestIdleCompactionInputRevalidatesRetiredSummaryModelAgainstCatalog`, `TestEveryModelReasoningSeedCompiles`, `TestManifest` | Passed under `-race -count=1` |
| Resilience | `adhoc.go:415` merges `override` over `dummy` before validating (explicit `nil` clears conflicts, `temperature: 0.0` allowed); `tools.go:780,813` falls back past stale `DefaultModelName` and clamps `max_tokens`; `summary_model.go:53,89,151` clamps `max_tokens`, strips `temperature` on reasoning/sampling-restricted fallbacks, and handles cleared `{"model_name":"","model_project_id":1}`; `useChatModelSettings.ts:229`, `useChatBoxModelSelection.ts:70,128`, `useChatBoxSend.helpers.ts:85,115` | `TestCurrentAdhocSnapshotMergeAndValidationResilience`, `TestResolveCurrentAgentModelFallbackClampingAndTypedRefusals`, `TestSummaryModelResilienceFallbackClampingAndTenantIsolation`, `useChatModelSettings.test.tsx`, `useChatBoxModelSelection.test.ts`, `useChatBoxSend.test.ts` | Passed (`1411` Go pass / `0` fail; `173/173` Web vitest pass) |
| Security | `tools.go:767` strips any caller-forged `version["model_fallback"]`; `summary_model.go:61,122` enforces tenant isolation (`RefusalForeignProject`) on both conversation and user `default_summarization` `model_project_id`; `agent_start_diagnose.go:200,287` preserves 404/missing non-enumeration (`conversation_missing`, `response_missing`); `route.go:846` logs only safe `refusal_codes` + IDs (never prompts, secrets, or SQL) | `TestSummaryModelResilienceFallbackClampingAndTenantIsolation`, `TestContinuationModelSelectionRejectsCatalogFallback`, `TestWriteStartRequestErrorTypedRefusalsAndStructuredOperatorLogging`, `useChatBoxModelSelection.test.ts` | `0` fail; `govulncheck ./...` (`0` vulnerabilities); `npm audit --omit=dev` (4 pre-existing high vulns, 0 added) |

## §2 Recovery Guarantees

| Component × Phase | Class | Enforcing code (`path:line`) | Proving test |
|---|---|---|---|
| Main × admission (ad-hoc / agent / summary model resolution) | **R — Resume** / **I — Idempotent retry** | `adhoc.go:415`, `tools.go:761`, `summary_model.go:15`, `agent_context_policy.go:42` | `TestCurrentAdhocSnapshotMergeAndValidationResilience`, `TestResolveCurrentAgentModelFallbackClampingAndTypedRefusals`, `TestSummaryModelResilienceFallbackClampingAndTenantIsolation` |
| Main × HITL / output-limit / static continuation | **R — Resume** | `context_policy.go:122,175`, `continue.go:968`, `continue_static.go:305` | `TestContinuationRevalidatesRetiredSummaryAndAllowsRetiredAdhocModelFallback`, `TestContinuationModelSelectionRejectsCatalogFallback` |
| Main × idle compaction admission | **I — Idempotent retry** | `idle_compaction.go:189,240`, `summary_model.go:175` | `TestIdleCompactionInputRevalidatesRetiredSummaryModelAgainstCatalog` |
| Main × refused turn / SQL no-row | **F — Typed failure** | `start_refusal.go:13`, `agent_start_diagnose.go:170,366,386`, `agent_start.go:896,983`, `route.go:840` | `TestWriteStartRequestErrorTypedRefusalsAndStructuredOperatorLogging` |
| Web × model selection & settings persistence | **I — Idempotent retry** / **F — Typed failure** | `useChatModelSettings.ts:141,229`, `useChatBoxModelSelection.ts:70,128`, `useChatBoxSend.helpers.ts:85,115` | `useChatModelSettings.test.tsx`, `useChatBoxModelSelection.test.ts`, `useChatBoxModelSelection.wire.test.tsx`, `useChatBoxSend.test.ts` |

## Verification Counts & Skips

- **Go (`services/elitea-main`)**:
  - `go test -v -race -count=1 ./internal/application/agentexecution/... ./internal/api/v2/agentexecution/... ./internal/infra/db/repos/... ./internal/infra/db/migrate/... ./internal/domain/contextsettings/... ./internal/application/configurations/...`: **6/6 packages ok**, **1411 passed**, **1261 skipped** (PostgreSQL integration tests skipped because no local test PostgreSQL instance was configured in this worktree session), **0 failed**.
  - `govulncheck ./...`: **0 vulnerabilities** affecting service code (1 uncalled stdlib/dependency module advisory reported by govulncheck).
- **Web (`apps/elitea-web`)**:
  - `npx vitest run src/pages/chat/ src/widgets/chat-box/ui/hooks/useChatBoxModelSelection src/widgets/chat-box/ui/hooks/useChatBoxSend.test.ts`: **17/17 files passed**, **173/173 tests passed**, **0 skipped**.
  - `npm run typecheck`: **0 errors**.
  - `npx oxlint -c .oxlintrc.json --deny-warnings`: **0 warnings, 0 errors**.
  - `node scripts/check-budgets.mjs`: **OK (8119 files within §3.5 budgets)**.
  - `npm run theme-gate`: **PASS (7-brand-pack, 5/5 tests)**.
  - `node scripts/check-layer-cycle.mjs`: **OK (6517 modules, 0 errors)**.
  - `node scripts/i18n-backfill.mjs --check`: **OK (5811 files, 10635 call sites, 8560 keys)**.
  - `node scripts/check-dead-code.mjs`: **OK (8242 files, Knip found no issues)**.
  - `node scripts/check-testid-namespace.mjs`: **OK (3567 test ids)**.
  - `npm run check-handlers`: **OK (5 handler files)**.
  - `npm run build:app`: **OK (built in 27.74s)**.
  - `npm audit --omit=dev`: **4 pre-existing high vulnerabilities (`dompurify`, `ws`)**, 0 dependency changes.

## Follow-ups & Honest Limitations

- **Fixtures & Browser Evidence**: All automated tests ran with unit stubs (`currentAgentModelCatalogStub`, `contextPolicyStub`, MSW handlers). Live PostgreSQL integration tests in `repos`/`migrate` were skipped without a live PG instance, and no disposable full-stack browser verification (`stack.sh`) was spun up in this scoped Wave 5A worktree.
- **Unowned Call-Site Wiring**:
  - `useChatModelSettings.ts` now returns `{ settings, onSetSettings, error, clearError }` (and supports optional `onError`), and `useChatBoxSend.helpers.ts` accepts optional `availableModels` for catalog retirement fallback. Wiring `error` to an `<ErrorToast>` in `pages/chat/index.tsx` and passing `availableModels` in `useChatBoxSend.ts` (if desired beyond `useChatModelSettings`'s proactive fallback) remain follow-ups outside Wave 5A's file ownership.
  - `IdleCompactionInput` (`idle_compaction.go`) revalidates `SummaryModel` when `IdleCompactionTarget.ModelCatalog` is supplied; populating `ModelCatalog` in `ClaimIdleCompactions` / `IdleCompactionAdmitter` (`agent_idle_compactions.go` / `idle_compaction_admitter.go` / `composition.go`) is outside Wave 5A's file ownership.
