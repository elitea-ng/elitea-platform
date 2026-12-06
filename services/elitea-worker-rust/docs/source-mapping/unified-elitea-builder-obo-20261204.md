# Unified `elitea_core/builder` Internal MCP, Internal OBO Run Token, and Chat Trace Inspection (`PR 3-B` / RFC PR 4: `#7383`, `#7214`, `#612`)

Date: 2026-12-04  
Branch: `feat/w3a-elitea-builder-obo` (base `58cc6329e`)

## 1. Business Behaviour & Deliberate Exclusions

- **From Centry reference (`pylon_main/plugins/elitea_core/utils/internal_obo.py` & `utils/builder/{catalog,changeset,limits,prompts,service,store}.py`):**
  - **Unified `elitea_core/builder` category (`mcp_elitea_internal_builder`):** exposes 5 strict-schema (`additionalProperties: false`, validated at runtime with `jsonschema/v6`) tools — `builder_find`, `builder_read`, `builder_propose`, `builder_apply`, and `builder_ref` — covering `agent`, `pipeline`, `skill`, `project_context`, `toolkit`, `model`, `configuration`, and `operation`.
  - **Propose / Confirm / Two-Phase Leased Apply:** validates limits, `pipelinelimits`, composition cycles, and supported `(entity_type, op)` upfront at propose time; checks optimistic concurrency (`base_revision` SHA-256 across all mutable entities including `project_context`); deduplicates identical pending proposals by SHA-256 fingerprint (`30m` TTL, indexed by partial pending index `WHERE NOT applied`); exposes interactive user-only `POST /api/v2/elitea_core/builder/changesets/{projectID}/{changesetID}/confirm` (`eio1.` and `CredentialKindRun` refused `403`); uses leased two-phase `ClaimApply -> CompleteApply / ReleaseClaim` (`60s` lease) so transient pre-mutation errors never permanently brick pending changesets, creates automatic backup versions before mutating `agent`/`pipeline` versions, and emits `audit.Event` (`audit.EventTypeAPI`) on apply.
  - **Credential safety (`#7228`):** refuses raw secrets / secret-named fields / credential prefixes (including fail-closed depth capping and multi-pattern RE2 matching) in `builder_propose` & `builder_apply` and hard-blocks `material_in` / `material_out` secret write/raw-read endpoints (`post_secrets_secrets`, `put_secrets_secret`, `/secrets/` mutators) with `CREDENTIALS_VIA_FORM`, while preserving `{{secret.*}}` vault references.
  - **Internal OBO Run Token (`eio1.`):** minted in `GetEliteaClientToken` (`EliteaClientTokenService`, gated by `accept_fields` `"internal-run-token"` and capped at `ResolveClaimLeaseExpiry`), propagated into `ClaimScopedEliteaContext` and `InternalOboMcpConnector` exclusively for internally served MCP connections; `InternalOBOVerifier` binds signed tokens to `(ctx, actor_user_id, project_id, target_projects <= 16, allowed_operations ∈ {read, build, credentials, run}, epoch, exp <= execution lease)`, validates `AuthType: "internal_obo"` + `CredentialKindRun` through `authsvc.PrincipalValidator` and `legacyrbac.PostgresResolver`, enforces live context & epoch (`VERDICT_TTL_S <= 5s`), strict `ENDPOINT_OPERATIONS` allowlist, HTTP `/app/{projectID}/mcp/*` isolation (`403` on all non-MCP routes), and gRPC `InternalToolService` checks across `ListTools`, `CallTool`, `InvokeToolkit`, `SearchCapabilities`, `DescribeCapability`, and `AdmitDelegatedLaunch` (preserving verified actor/claim bearer on downstream HTTP routes).
  - **Chat trace inspection (`#612`):** `get_chat_trace_steps` under `elitea_core/chat` enforces `models.chat.conversation.details` + `projectID` + conversation visibility (uniform `404` on missing/foreign/private), strict `kind` allowlist (`tool_call` | `thinking_step`), bounded `<= 50` steps and `<= 32 KiB`, UTF-8 rune-safe field truncation (`<= 4 KiB`), and fail-closed deep secret redaction.
- **Deliberately NOT ported from Centry & Hardening Additions (`W3A-OBO-01`..`W3A-OBO-03`):**
  - `W3A-OBO-01` (Principal & gRPC hardening): `ValidateOBO` issues `AuthType: "internal_obo"` (`CredentialKindRun`) verified directly through `authsvc.PrincipalValidator` / `legacyrbac.PostgresResolver`; `InternalToolService` rejects conflicting/duplicate `x-elitea-internal-obo` headers or bearer mismatches, enforces OBO across orchestrator/capability RPCs, preserves actor bearers on `InvokeToolkit`, and startup fails closed in OIDC/SAML/auth-config/production/SaaS/runtime-enabled modes when signing keys are absent.
  - `W3A-OBO-02` (Fail-closed redaction & scrubbing): `redact.go` fails closed past `maxSecretScanDepth` and scrubs inline PEM keys, URL userinfo, auth headers, and token prefixes across all string leaves; Rust `mcp_internal.rs` scrubs `TextResourceContents.text`, `uri`, and `structured_content` recursively.
  - `W3A-OBO-03` (Apply lifecycle, TOCTOU & E2E minting): Two-phase `ClaimApply -> CompleteApply / ReleaseClaim` prevents permanent loss on pre-mutation failure while fencing concurrent applies; entity-specific RBAC & `application.update` and `project_context` optimistic revision checks run inside `builder_apply` alongside user-only `ConfirmChangeset` REST route; `EliteaClientTokenService` -> `runtime_context.rs` -> `ordinary.rs` & `pipeline.rs` (`InternalOboMcpConnector`) and `internal_mcp.go` (`elitea_builder` deduplicating legacy `skill_builder`/`project_context_builder`) wire real `eio1.` issuance and execution.
  - `W3A-OBO-04` (Prose credential matcher, Web client sync & governed internal-builder admission): `redact.go` distinguishes explicit `Authorization:`/`Proxy-Authorization:` headers and plausible token/base64 payloads from ordinary `"Basic"`/`"Bearer"` prose; `apps/elitea-web/src/shared/api/generated` is regenerated in sync with `api/openapi/v2.yaml` (`confirmBuilderChangeset`); `libs/rust/agent-runtime/src/toolkits/mcp/governed.rs` materializes `mcp_elitea_internal_*` entries on `INTERNAL_TOOLS_ORIGIN` directly through `InternalOboMcpConnector` on governed runs (while keeping spoofed external/self-credentialed MCP entries refused as `toolkit_not_governable`), and `ordinary.rs`/`pipeline.rs` propagate `InternalOboMcpConnector` to nested agent and saved-pipeline toolsets.

## 2. Changed Paths

- Migrations, Schema & OpenAPI:
  - `services/elitea-main/migrations/tenant/0257_builder_changesets.sql` (new)
  - `services/elitea-main/internal/infra/db/migrations/001_initial.sql` (tenant schema convergence)
  - `services/elitea-main/internal/infra/db/migrate/manifest_test.go` (tenant head `257`)
  - `services/elitea-main/api/openapi/v2.yaml` + `services/elitea-main/internal/api/generated/api.gen.go` (`oapi-codegen@v2.7.2`)
  - `apps/elitea-web/src/shared/api/generated/{applications/applications.ts,applications/applications.msw.ts,model/confirmBuilderChangeset200.zod.ts,model/index.ts}` (Orval sync)
- Go Main — Internal OBO, Auth, Storage, gRPC & Startup:
  - `services/elitea-main/internal/api/v2/mcp/internal_obo.go` (new) & `internal_obo_test.go` (new)
  - `services/elitea-main/internal/api/middleware/internal_obo.go` (new) & `auth.go`
  - `services/elitea-main/internal/infra/authsvc/internal_obo_principal_test.go` (new)
  - `services/elitea-main/internal/infra/legacyrbac/internal_obo_resolver_test.go` (new)
  - `services/elitea-main/internal/infra/storage/{index_runtime_context.go,postgres_index_runtime_context.go,runtime_workspace_context.go,content_server.go,internal_obo_runtime_context_test.go}`
  - `services/elitea-main/internal/runtimecomposition/composition.go`
  - `services/elitea-main/internal/mcpregistry/internal_builders.go`
  - `services/elitea-main/internal/application/agentexecution/{internal_mcp.go,internal_mcp_test.go}`
  - `services/elitea-main/internal/api/{router.go,production_router_test.go}`
  - `services/elitea-main/internal/transport/internaltoolgrpc/{server.go,obo_test.go}`
  - `services/elitea-main/cmd/elitea-main/{internal_obo.go,internal_obo_test.go,main.go,platform_listener.go,signing_secret_guard.go,surface_router_fields_test.go}`
- Go Main — Unified Builder, Redactor & Chat Trace Inspection:
  - `services/elitea-main/internal/api/v2/mcp/{redact.go,builder_changesets.go,builder_catalog.go,builder_execute.go,builder_test.go,builder_postgres_integration_test.go}`
  - `services/elitea-main/internal/api/v2/mcp/{internal_chat_catalog.go,internal_chat_trace.go,internal_chat_execute.go,internal_chat_test.go,internal_chat_trace_test.go}`
  - `services/elitea-main/internal/api/v2/mcp/{scope.go,catalog.go,handler.go,server.go}`
- Rust Platform RPC, Agent Runtime & Worker:
  - `libs/rust/platform-rpc/src/{lib.rs,internal_tools.rs}`
  - `libs/rust/agent-runtime/src/toolkits/{mcp.rs,mcp/governed.rs,mcp_governed_tests.rs,mcp_internal.rs,mod.rs,snapshot.rs}`
  - `services/elitea-worker-rust/src/agents/{internal_tools.rs,ordinary.rs,pipeline.rs}`
  - `services/elitea-worker-rust/src/transport/{runtime_context.rs,runtime_context_tests.rs,runtime_context_workspace_tests.rs}`

## 3. Enforced Properties & §3a Proving Tests

### Performance
| Mechanism | Location | Proving Test | Observed Result |
| --- | --- | --- | --- |
| Bounded `CachedContextChecker` (`VERDICT_TTL_S <= 5s`, max `4096` entries) | `services/elitea-main/internal/api/v2/mcp/internal_obo.go:349-410` | `TestInternalOBOEpochRevocationAndVerdictTTL` | 1 backend check per cache window (`calls == 1`); clamps `30s` request to `<= 5s` |
| Bounded `builder_find` (`limit <= 10`) & one-time session playbook | `services/elitea-main/internal/api/v2/mcp/builder_execute.go:340-415` | `TestBuilderUpdateOptimisticLockPlaybookAndOBO` | Playbook returned once per `Mcp-Session-Id`, omitted on repeat |
| Bounded `get_chat_trace_steps` (`<= 50` steps, `<= 32 KiB`, `<= 4 KiB` rune-safe field) | `services/elitea-main/internal/api/v2/mcp/internal_chat_trace.go:261-345` | `TestGetChatTraceStepsRedactsSecretsAndEnforcesBounds` | 60-step & 50×1.5 KiB payloads capped `<= 32768` bytes with `truncated=true`, valid UTF-8 truncation |
| Bounded TTL sweep (`LIMIT <= 256` per sweep) + partial index `WHERE NOT applied` | `services/elitea-main/migrations/tenant/0257_builder_changesets.sql`, `builder_changesets.go:530-560` | `TestPostgresBuilderChangesetsAtomicClaimAndTTLSweep` | PG integration test (skipped without `ELITEA_TEST_DATABASE_URL`) |

### Durability
| Mechanism | Location | Proving Test | Observed Result |
| --- | --- | --- | --- |
| Tenant table `builder_changesets` (`applying_at`, `applying_lease_id`, `applied_at`, partial pending index) | `services/elitea-main/migrations/tenant/0257_builder_changesets.sql` | `go test -race -count=1 ./internal/infra/db/migrate ./internal/infra/db/migrations` | Full migration & `001_initial.sql` convergence passed |
| Two-phase leased `ClaimApply` -> `CompleteApply` / `ReleaseClaim` (`60s` lease) | `services/elitea-main/internal/api/v2/mcp/builder_changesets.go:485-535`, `builder_execute.go:1185-1260` | `TestBuilderApplyConcurrentDoubleClaimAndAuthzMatrix`, `TestBuilderTwoPhaseLeaseConfirmSkillUpdateAndProjectContextLock` | 16 goroutines: `successes=1`, `failures=15`, `createCount=1`; transient pre-mutation `503` releases lease and succeeds cleanly on retry |
| Optimistic revision lock (`base_revision` SHA-256 across all mutable entities incl. `project_context`) & backup versions | `services/elitea-main/internal/api/v2/mcp/builder_execute.go:1145-1184` | `TestBuilderUpdateOptimisticLockPlaybookAndOBO`, `TestBuilderTwoPhaseLeaseConfirmSkillUpdateAndProjectContextLock` | Stale revisions (agent and external `project_context` edit) return `409 conflict`; matched apply returns `backup_version_id` |

### Resilience
| Mechanism | Location | Proving Test | Observed Result |
| --- | --- | --- | --- |
| Strict `jsonschema/v6` argument validation, upfront `(entity_type, op)` check, `pipelinelimits.Check`, & cycle refusal | `services/elitea-main/internal/api/v2/mcp/builder_execute.go:187-245, 920-950, 1045-1095` | `TestUnifiedBuilderSchemasAndCatalog`, `TestBuilderProposeRefusesRawSecretsAndCyclesAndPreservesVaultRefs`, `TestBuilderTwoPhaseLeaseConfirmSkillUpdateAndProjectContextLock` | Unknown fields, unsupported `(toolkit, update)`, and `LoopPipe` cycles refused upfront before changeset staging |
| Bounded token (`<= 4096` B), `target_projects <= 16` unique, lease-capped `exp`, no caching of revoked verdicts | `services/elitea-main/internal/api/v2/mcp/internal_obo.go:121-155, 200-290` | `TestInternalOBOTokenMintVerifyAndConstraints`, `TestInternalOBOEpochRevocationAndVerdictTTL` | >16 / duplicate targets & expired lease refused; `Alive=false` triggers uncached re-checks |
| Rolling-compatible `accept_fields` `"internal-run-token"` + per-execution `InternalOboMcpConnector` + `"elitea_builder"` | `storage/content_server.go:590-605`, `runtime_context.rs:162`, `mcp.rs:640-690`, `internal_mcp.go:52-60` | `TestResolveAcceptingMintsInternalOBORunTokenOnlyWhenAccepted`, `attaches_internal_run_token_only_to_internally_served_mcp_connections`, `TestCurrentInternalMCPSelectionBecomesExecutableReferences` | Unaccepted omits key; accepted mints claim-bound `eio1.`; `eio1.` attaches solely to internal MCP connections |

### Security (§3a Coverage)
| Requirement | Enforced Mechanism | Proving Test |
| --- | --- | --- |
| **Authorization matrix** (entity-specific RBAC + `application.update`, `ConfirmChangeset` session-only REST route, principal validator & legacy RBAC) | `builder_execute.go:187-335, 1829-1905`; `internal_obo.go:559-575`; `internal_chat_trace.go:203-220` | `TestBuilderApplyConcurrentDoubleClaimAndAuthzMatrix`, `TestBuilderTwoPhaseLeaseConfirmSkillUpdateAndProjectContextLock`, `TestPrincipalValidatorInternalOBOUsesActiveUserLookupAndPreservesCredentialKindRun`, `TestPostgresResolverInternalOBOResolvesProjectAndEmptyAdmin` |
| **Uniform 404 visibility** on missing/foreign/private conversations & foreign changesets | `internal_chat_trace.go:205-220`; `builder_execute.go:1866-1872` | `TestGetChatTraceStepsAuthorizationMatrixAndUniform404`, `TestBuilderTwoPhaseLeaseConfirmSkillUpdateAndProjectContextLock` |
| **Route & gRPC isolation** (`eio1.` rejected `403` outside `/app/{projectID}/mcp/*`, duplicate/mismatch metadata refused, OBO enforced across all `InternalToolService` RPCs with actor bearer preserved on `InvokeToolkit`) | `internal/api/middleware/internal_obo.go:38-80`; `internal/transport/internaltoolgrpc/server.go:235-275, 340-460, 495-535` | `TestInternalOBORouteIsolationInAuthMiddleware`, `TestInternalToolServiceEnforcesOBOTokenAndKeepsBearerCompat` |
| **`CREDENTIALS_VIA_FORM` (`#7228`)** raw secret refusal & `material_in`/`material_out` hard block | `redact.go:235-295`; `internal_obo.go:715-765`; `builder_execute.go:880-915` | `TestBuilderProposeRefusesRawSecretsAndCyclesAndPreservesVaultRefs`, `TestInternalOBOEndpointAllowlistAndMaterialRefusal` |
| **Fail-closed redaction & scrubbing** (`maxSecretScanDepth` fail-closed, PEM/userinfo/Bearer/prefix RE2 masks across all string leaves, Rust `TextResourceContents`/`uri`/`structured_content`) | `redact.go:166-260`; `libs/rust/platform-rpc/src/lib.rs:110-166`; `libs/rust/agent-runtime/src/toolkits/mcp_internal.rs:305-395` | `TestGetChatTraceStepsRedactsSecretsAndEnforcesBounds`, `internal_run_token_is_redacted_and_scrubbed`, `scrubs_eio1_tokens_across_resources_and_structured_content` |
| **Fail-closed startup** when OBO signing key missing/weak or ephemeral opt-out used in OIDC/SAML/production/SaaS/runtime-enabled profiles | `cmd/elitea-main/internal_obo.go:35-120`; `cmd/elitea-main/main.go:1107-1114` | `TestInternalOBOKeyFromEnvFailClosedInNonDevProfile`, `TestInternalOBOAtBootSignerWiresIntoEliteaClientTokenService` |

## 4. Recovery Guarantees (§2 Matrix — Zero `L`)

| Component × Phase | Class | Enforcing Code (`path:line`) | Proving Test |
| --- | --- | --- | --- |
| Main × `builder_propose` (crash/retry) | **I — Idempotent retry** | `services/elitea-main/internal/api/v2/mcp/builder_changesets.go:340-415`, `builder_execute.go:1010-1055` | `TestBuilderProposeRefusesRawSecretsAndCyclesAndPreservesVaultRefs` |
| Main × `builder_apply` (pre-mutation failure / concurrent / crash takeover) | **I — Idempotent retry** | `services/elitea-main/internal/api/v2/mcp/builder_changesets.go:485-555`, `builder_execute.go:1185-1260` | `TestBuilderApplyConcurrentDoubleClaimAndAuthzMatrix`, `TestBuilderTwoPhaseLeaseConfirmSkillUpdateAndProjectContextLock` |
| Main / PG × `builder_apply` (stale revision, missing confirmation, revoked OBO epoch, missing startup key) | **F — Typed failure** | `services/elitea-main/internal/api/v2/mcp/builder_execute.go:1130-1184`, `internal_obo.go:520-555`, `cmd/elitea-main/internal_obo.go:99-115` | `TestBuilderUpdateOptimisticLockPlaybookAndOBO`, `TestInternalOBOEpochRevocationAndVerdictTTL`, `TestInternalOBOKeyFromEnvFailClosedInNonDevProfile` |
| Worker / gRPC × `InternalToolService` OBO call (crash / scrub) | **I — Idempotent retry / F — Typed failure** | `libs/rust/platform-rpc/src/internal_tools.rs:208-297`, `libs/rust/agent-runtime/src/toolkits/mcp_internal.rs:128-395` | `obo_token_attaches_only_in_sensitive_grpc_metadata`, `internal_run_token_is_redacted_and_scrubbed`, `scrubs_eio1_tokens_across_resources_and_structured_content` |

## 5. Verification Results, Skips & Honest Fixture Statement

- **Test & Audit Execution (post-final-edit):**
  - `go test -race -count=1 ./internal/api/v2/mcp/... ./internal/infra/db/migrate ./internal/infra/db/migrations ./internal/infra/authsvc/... ./internal/infra/legacyrbac/... ./internal/infra/storage/... ./internal/transport/internaltoolgrpc/... ./cmd/elitea-main/... ./internal/api/middleware/... ./internal/application/agentexecution ./internal/mcpregistry/... ./internal/runtimecomposition/... ./internal/api/oapiserver`: **PASS** across all 17 tested packages (`authtest` has `[no test files]`, 0 failures).
  - `node scripts/check-generated-client.mjs` & `npm run typecheck` (`apps/elitea-web`): **PASS** (`1401 files compared`, `tsc --noEmit` exit `0`).
  - `~/go/bin/govulncheck ./...` (`services/elitea-main`): **PASS** (`0` vulnerabilities in called/imported symbols; 1 uncalled module advisory pre-existing).
  - `cargo clippy --offline --locked --lib --tests -- -D warnings` (`libs/rust` and `services/elitea-worker-rust`): **PASS** (exit 0).
  - `cargo test --offline --locked -p elitea-platform-rpc -p elitea-agent-runtime --lib`: **PASS** (`elitea-agent-runtime`: **1,964 passed, 0 failed, 1 ignored** in `14.68s`, including `internal_builder_is_materialized_with_internal_obo_on_governed_runs`; `elitea-platform-rpc`: **6 passed, 0 failed** in `0.00s`).
  - `cargo test --offline --locked --lib -- agents::internal_tools transport::runtime_context agents::governed_nested agents::ordinary agents::pipeline` (`services/elitea-worker-rust`): **PASS** (**489 passed, 0 failed, 4 ignored**, `2,968` filtered out in `1.17s`).
  - `cargo deny --offline --all-features check advisories` (`libs/rust` and `services/elitea-worker-rust`): **PASS** (`advisories ok`).
- **Skipped / Environment Boundaries:**
  - PostgreSQL-gated integration tests skipped cleanly (`ELITEA_TEST_DATABASE_URL` unset): `TestPostgresBuilderChangesetsAtomicClaimAndTTLSweep`.
  - Unrelated package `internal/api/v2/eliteacore`: pre-existing failure in `TestBlueprintsImportRoundTrip` (`the blueprints hold 0 agents; at least one is required` — missing blueprints directory).
  - Narrow create-crash boundary: if `builder_apply` performs an entity `create` and the process crashes between the remote create commit and `CompleteApply`, lease expiry allows re-claim without a remote-side creation idempotency key.
- **Fixtures & Live `w3arehearse` Browser + MCP Acceptance (`2026-12-06`)**:
  - Unit/race tests in this PR use deterministic in-memory stores/probes (`MemoryBuilderChangesetStore`, `rolePermissionResolver`, `fakeContextChecker`, `stubBuilderAppExecutor`).
  - **Live Rehearsal Stack (`w3arehearse`, `verify-profile: 50 passed, 0 failed`, torn down cleanly after checks)**:
    - Verified images & §3b artifacts: `elitea-main:w3a-rehearse` (`sha256:ed38e571e3bea642cb98b4c74f8760cb5163639c68e1a39ac6d4013b3f406671`, `/elitea-main` sha256 `4bd78843f31b0816bb3a30f812ec4c60854c558cada283d8aa0dae9441a9db22`), `elitea-web:w3a-rehearse` (`sha256:7edeb3d27c52c7703e4ec3999d5d83a3eef2d31fc9b9a097f368932257c4354c`, `LEGACY_TOGGLE_MATCHES=0`), `elitea-worker-rust:w3a-rehearse` (`sha256:2284d7b65329a44d492279389e4918c82d9341b9bf6f78e4203e76d2bba73ed2`).
    - **Scenario D (Chat `30` `ab4a0594-a082-466f-ab8e-b526c2d9fc21`, `global.openai.gpt-5.6-luna`, natural-language prompt without `builder_*` tool names):** Single `Elitea MCP Tools` toggle ON (zero `Skills Builder` / `Project Context Builder` toggles); executed `builder_find` -> `builder_ref` -> `builder_propose` -> `builder_apply` (`57ms`, `p_1.builder_changesets` `id=f2ac633065e3cb3c5fc42f16e4c5a764`, `entity_type=skill`, `op=create`, `destructive=f`, `applied=t`), creating `p_1.skills` `id=2` (`w3a-builder-live-check`, `"Wave 3A Builder Live Check"`), verified after hard reload and in Workshop -> Skills (`/app/skills/all/2`).
    - **Scenario D Exact `gateway.llm_request_logs` Token Usage (`2026-12-06 12:42:04..09 UTC`, `exec_id=a53d91c08514e0f392d902fb66e06c83`)**:
      - `global.openai.gpt-5.6-luna` (5 calls): `14,460` prompt, `281` completion, `10,914` cache_read tokens (`5,224` ms).
      - `eu.anthropic.claude-haiku-4-5-20251001-v1:0` (2 calls: `run_brief` + `goal_check`): `1,781` prompt, `561` completion tokens (`3,629` ms).
      - Combined Scenario D total: `16,241` prompt, `842` completion (`10,914` cached), `8,853` ms wall-sum across 7 calls.
    - **Authenticated `curl` `get_chat_trace_steps` (`POST /app/1/mcp/elitea_core/chat`)**:
      - Positive (`conversation_id: 13, limit: 5`): HTTP `200` returning bounded trace rows (`"conversation_id":13,"count":5`).
      - Negative (`conversation_id: 999999999, limit: 5`): HTTP `200` JSON-RPC error `{"error":"conversation not found"}` (`isError: true`).

## 6. Follow-Ups

1. Run `go test -race ./internal/api/v2/mcp/... -run Postgres` with `ELITEA_TEST_DATABASE_URL` against PostgreSQL 18 to exercise `TestPostgresBuilderChangesetsAtomicClaimAndTTLSweep` and `PostgresContextChecker` live.
2. PR 3-D will register pipeline node reference docs via `mcp.RegisterBuilderRefDoc(...)` and wire synchronized drift-test lists (`internalTools.ts`, `agent_chat.sql`, `start.go`, `capabilities_handler.go`).
