# Unified `elitea_core/builder` Internal MCP, Internal OBO Run Token, and Chat Trace Inspection (`PR 3-B` / RFC PR 4: `#7383`, `#7214`, `#612`)

Date: 2026-12-04  
Branch: `feat/w3a-elitea-builder-obo` (base `58cc6329e`)

## 1. Business Behaviour & Deliberate Exclusions

- **From Centry reference (`pylon_main/plugins/elitea_core/utils/internal_obo.py` & `utils/builder/{catalog,changeset,limits,prompts,service,store}.py`):**
  - **Unified `elitea_core/builder` category:** exposes 5 strict-schema (`additionalProperties: false`) tools — `builder_find`, `builder_read`, `builder_propose`, `builder_apply`, and `builder_ref` — covering `agent`, `pipeline`, `skill`, `project_context`, `toolkit`, `model`, `configuration`, and `operation`.
  - **Propose / Apply staging:** validates limits, `pipelinelimits`, and composition cycles at propose time, checks optimistic concurrency (`base_revision` SHA-256), deduplicates identical pending proposals by SHA-256 fingerprint (`30m` TTL), creates automatic backup versions before mutating `agent`/`pipeline` versions, and emits `audit.Event` (`audit.EventTypeAPI`) on apply.
  - **Credential safety (`#7228`):** refuses raw secrets / secret-named fields / credential prefixes in `builder_propose` & `builder_apply` and hard-blocks `material_in` / `material_out` secret write/raw-read endpoints (`post_secrets_secrets`, `put_secrets_secret`, `/secrets/` mutators) with `CREDENTIALS_VIA_FORM`, while preserving `{{secret.*}}` vault references.
  - **Internal OBO Run Token (`eio1.`):** binds signed tokens to `(ctx, actor_user_id, project_id, target_projects <= 16, allowed_operations ∈ {read, build, credentials, run}, epoch, exp <= execution lease)`, enforces live context & epoch verification (`VERDICT_TTL_S <= 5s`), strict `ENDPOINT_OPERATIONS` allowlist, and mTLS `InternalToolService` + `/app/{projectID}/mcp/*` route isolation (`403` on all non-MCP routes).
  - **Chat trace inspection (`#612`):** `get_chat_trace_steps` under `elitea_core/chat` enforces `models.chat.conversation.details` + `projectID` + conversation visibility (uniform `404` on missing/foreign/private), bounded `<= 50` steps and `<= 32 KiB`, and deep secret-key redaction.
- **Deliberately NOT ported from Centry:**
  - Ephemeral process-local dev signing key fallback in non-dev/production deployments (`cmd/elitea-main/internal_obo.go:35` fails closed when missing in OIDC/auth-config/production/SaaS/runtime-enabled modes).
  - Unfenced check-then-act changeset updates (`builder_changesets.go` uses atomic `UPDATE ... WHERE NOT applied AND expires_at > $4 AND (NOT destructive OR confirmed_by = $3) RETURNING ...`).
  - Raw process env/header trust without verified credential + live DB claim/epoch check.

## 2. Changed Paths

- Migrations & Schema:
  - `services/elitea-main/migrations/tenant/0257_builder_changesets.sql` (new)
  - `services/elitea-main/internal/infra/db/migrations/001_initial.sql` (tenant schema convergence)
  - `services/elitea-main/internal/infra/db/migrate/manifest_test.go` (tenant head `257`)
- Go Main — Internal OBO, Auth, gRPC & Startup:
  - `services/elitea-main/internal/api/v2/mcp/internal_obo.go` (new)
  - `services/elitea-main/internal/api/v2/mcp/internal_obo_test.go` (new)
  - `services/elitea-main/internal/api/middleware/internal_obo.go` (new)
  - `services/elitea-main/internal/api/middleware/auth.go`
  - `services/elitea-main/internal/api/router.go`
  - `services/elitea-main/internal/transport/internaltoolgrpc/server.go`
  - `services/elitea-main/internal/transport/internaltoolgrpc/obo_test.go` (new)
  - `services/elitea-main/cmd/elitea-main/internal_obo.go` (new)
  - `services/elitea-main/cmd/elitea-main/internal_obo_test.go` (new)
  - `services/elitea-main/cmd/elitea-main/main.go`
  - `services/elitea-main/cmd/elitea-main/platform_listener.go`
  - `services/elitea-main/cmd/elitea-main/signing_secret_guard.go`
  - `services/elitea-main/cmd/elitea-main/surface_router_fields_test.go`
- Go Main — Unified Builder, Redactor & Chat Trace Inspection:
  - `services/elitea-main/internal/api/v2/mcp/redact.go` (new)
  - `services/elitea-main/internal/api/v2/mcp/builder_changesets.go` (new)
  - `services/elitea-main/internal/api/v2/mcp/builder_catalog.go` (new)
  - `services/elitea-main/internal/api/v2/mcp/builder_execute.go` (new)
  - `services/elitea-main/internal/api/v2/mcp/builder_test.go` (new)
  - `services/elitea-main/internal/api/v2/mcp/builder_postgres_integration_test.go` (new)
  - `services/elitea-main/internal/api/v2/mcp/internal_chat_catalog.go`
  - `services/elitea-main/internal/api/v2/mcp/internal_chat_trace.go` (new)
  - `services/elitea-main/internal/api/v2/mcp/internal_chat_execute.go`
  - `services/elitea-main/internal/api/v2/mcp/internal_chat_test.go`
  - `services/elitea-main/internal/api/v2/mcp/internal_chat_trace_test.go` (new)
  - `services/elitea-main/internal/api/v2/mcp/{scope.go,catalog.go,handler.go,server.go}`
- Rust Platform RPC, Agent Runtime & Worker:
  - `libs/rust/platform-rpc/src/lib.rs`
  - `libs/rust/platform-rpc/src/internal_tools.rs`
  - `libs/rust/agent-runtime/src/toolkits/mcp.rs`
  - `libs/rust/agent-runtime/src/toolkits/mcp_internal.rs`
  - `services/elitea-worker-rust/src/agents/internal_tools.rs`

## 3. Enforced Properties & §3a Proving Tests

### Performance
| Mechanism | Location | Proving Test | Observed Result |
| --- | --- | --- | --- |
| Bounded `CachedContextChecker` (`VERDICT_TTL_S <= 5s`, max `4096` entries) | `services/elitea-main/internal/api/v2/mcp/internal_obo.go:349-410` | `TestInternalOBOEpochRevocationAndVerdictTTL` | 1 backend check per cache window (`calls == 1`); clamps `30s` request to `<= 5s` |
| Bounded `builder_find` (`limit <= 10`) & one-time session playbook | `services/elitea-main/internal/api/v2/mcp/builder_execute.go:196-254` | `TestBuilderUpdateOptimisticLockPlaybookAndOBO` | Playbook returned once per `Mcp-Session-Id`, omitted on repeat |
| Bounded `get_chat_trace_steps` (`<= 50` steps, `<= 32 KiB`, `<= 4 KiB`/field) & light list default | `services/elitea-main/internal/api/v2/mcp/internal_chat_trace.go:261-318` | `TestGetChatTraceStepsRedactsSecretsAndEnforcesBounds` | 60-step & 50×1.5 KiB payloads capped `<= 32768` bytes with `truncated=true` |
| Bounded TTL sweep (`LIMIT <= 256` per sweep) + index on `(expires_at)` | `services/elitea-main/internal/api/v2/mcp/builder_changesets.go:457-478` | `TestPostgresBuilderChangesetsAtomicClaimAndTTLSweep` | PG integration test (skipped without `ELITEA_TEST_DATABASE_URL`) |

### Durability
| Mechanism | Location | Proving Test | Observed Result |
| --- | --- | --- | --- |
| Tenant table `builder_changesets` + partial pending fingerprint index | `services/elitea-main/migrations/tenant/0257_builder_changesets.sql` | `go test -race ./internal/infra/db/migrate ./internal/infra/db/migrations` | Full migration & `001_initial.sql` convergence passed |
| Atomic single-winner `ClaimApply` (`UPDATE ... WHERE NOT applied AND expires_at > $4 AND (NOT destructive OR confirmed_by = $3)`) | `services/elitea-main/internal/api/v2/mcp/builder_changesets.go:210-227, 415-454` | `TestBuilderApplyConcurrentDoubleClaimAndAuthzMatrix` | 16 concurrent goroutines: `successes=1`, `failures=15`, `createCount=1`, 1 `audit.Event` |
| Optimistic revision lock (`base_revision` SHA-256) & automatic backup version on agent/pipeline update | `services/elitea-main/internal/api/v2/mcp/builder_execute.go:865-871, 1089-1114` | `TestBuilderUpdateOptimisticLockPlaybookAndOBO` | Stale `base_revision` rejected (`status=conflict`); matched apply returns `backup_version_id` |

### Resilience
| Mechanism | Location | Proving Test | Observed Result |
| --- | --- | --- | --- |
| Strict schemas (`additionalProperties: false`), `pipelinelimits.Check`, & `applicationcomposition` cycle refusal | `services/elitea-main/internal/api/v2/mcp/builder_catalog.go`, `builder_execute.go:986-1035` | `TestUnifiedBuilderSchemasAndCatalog`, `TestBuilderProposeRefusesRawSecretsAndCyclesAndPreservesVaultRefs` | 5/5 tools strict; recursive `LoopPipe` cycle refused before persistence |
| Bounded token (`<= 4096` B), `target_projects <= 16`, lease-capped `exp`, no caching of revoked/errored verdicts | `services/elitea-main/internal/api/v2/mcp/internal_obo.go:198-286, 379-396` | `TestInternalOBOTokenMintVerifyAndConstraints`, `TestInternalOBOEpochRevocationAndVerdictTTL` | >16 targets & expired lease refused; `Alive=false` triggers uncached re-checks |
| Backward-compatible Rust `"elitea_builder"` + `skills_builder` + `project_context_builder` | `services/elitea-worker-rust/src/agents/internal_tools.rs:33, 195-200` | `the_two_builder_modules_toggle_independently` | 24/24 `agents::internal_tools` tests green; zero catalogue drift in Main |

### Security (§3a Coverage)
| Requirement | Enforced Mechanism | Proving Test |
| --- | --- | --- |
| **Authorization matrix** (owner, member/viewer, foreign project, other user, unauth, revoked epoch) | `builder_execute.go:154-175, 1056-1088`; `internal_chat_trace.go:203-220`; `internal_obo.go:513-539` | `TestBuilderApplyConcurrentDoubleClaimAndAuthzMatrix`, `TestGetChatTraceStepsAuthorizationMatrixAndUniform404`, `TestInternalToolServiceEnforcesOBOTokenAndKeepsBearerCompat` |
| **Uniform 404 visibility** on missing/foreign/private conversations | `internal_chat_trace.go:205-220` | `TestGetChatTraceStepsAuthorizationMatrixAndUniform404` |
| **Route & gRPC isolation** (`eio1.` rejected `403` outside `/app/{projectID}/mcp/*`; verified at `InternalToolService` alongside mTLS) | `internal/api/middleware/internal_obo.go:38-80`; `internal/transport/internaltoolgrpc/server.go:510-531` | `TestInternalOBORouteIsolationInAuthMiddleware`, `TestInternalToolServiceEnforcesOBOTokenAndKeepsBearerCompat` |
| **`CREDENTIALS_VIA_FORM` (`#7228`)** raw secret refusal & `material_in`/`material_out` hard block | `redact.go:225-268`; `internal_obo.go:697-745`; `builder_execute.go:793-812, 1077-1088` | `TestBuilderProposeRefusesRawSecretsAndCyclesAndPreservesVaultRefs`, `TestInternalOBOEndpointAllowlistAndMaterialRefusal` |
| **Deep secret-key redaction & token scrubbing** (`****`, zero `eio1.` leaks in Rust logs/errors/LLM context) | `redact.go:153-222`; `libs/rust/platform-rpc/src/lib.rs:110-166`; `libs/rust/agent-runtime/src/toolkits/mcp_internal.rs`; `internal_tools.rs:654-669` | `TestGetChatTraceStepsRedactsSecretsAndEnforcesBounds`, `internal_run_token_is_redacted_and_scrubbed`, `obo_token_attaches_only_in_sensitive_grpc_metadata` |
| **Fail-closed startup** when OBO signing key missing/weak or ephemeral opt-out used in non-dev/production | `cmd/elitea-main/internal_obo.go:35-115`; `cmd/elitea-main/signing_secret_guard.go:41` | `TestInternalOBOKeyFromEnvFailClosedInNonDevProfile`, `TestInternalOBOKeyFromEnvAcceptsStrongExplicitKeyAndFile` |

## 4. Recovery Guarantees (§2 Matrix — Zero `L`)

| Component × Phase | Class | Enforcing Code (`path:line`) | Proving Test |
| --- | --- | --- | --- |
| Main × `builder_propose` (crash/retry) | **I — Idempotent retry** | `services/elitea-main/internal/api/v2/mcp/builder_changesets.go:322-375`, `builder_execute.go:942-975` | `TestBuilderProposeRefusesRawSecretsAndCyclesAndPreservesVaultRefs` |
| Main × `builder_apply` (concurrent/duplicate retry after crash) | **I — Idempotent retry** | `services/elitea-main/internal/api/v2/mcp/builder_changesets.go:210-227, 415-454` | `TestBuilderApplyConcurrentDoubleClaimAndAuthzMatrix`, `TestPostgresBuilderChangesetsAtomicClaimAndTTLSweep` |
| Main / PG × `builder_apply` (stale revision, missing confirmation, revoked OBO epoch, missing startup key) | **F — Typed failure** | `services/elitea-main/internal/api/v2/mcp/builder_execute.go:1066-1114`, `internal_obo.go:513-539`, `cmd/elitea-main/internal_obo.go:99-106` | `TestBuilderUpdateOptimisticLockPlaybookAndOBO`, `TestInternalOBOEpochRevocationAndVerdictTTL`, `TestInternalOBOKeyFromEnvFailClosedInNonDevProfile` |
| Worker / gRPC × `InternalToolService` OBO call (crash / scrub) | **I — Idempotent retry / F — Typed failure** | `libs/rust/platform-rpc/src/internal_tools.rs:208-297`, `libs/rust/agent-runtime/src/toolkits/mcp_internal.rs:128-285` | `obo_token_attaches_only_in_sensitive_grpc_metadata`, `internal_run_token_is_redacted_and_scrubbed` |

## 5. Verification Results, Skips & Honest Fixture Statement

- **Test execution (post-final-edit):**
  - `go test -race ./internal/api/v2/mcp/... ./internal/infra/db/migrate ./internal/transport/internaltoolgrpc/... ./cmd/elitea-main/... ./internal/api/middleware/...`: **PASS** across all packages (`mcp`: all unit tests including `TestUnifiedBuilderSchemasAndCatalog`, `TestBuilderProposeRefusesRawSecretsAndCyclesAndPreservesVaultRefs`, `TestBuilderApplyConcurrentDoubleClaimAndAuthzMatrix`, `TestBuilderUpdateOptimisticLockPlaybookAndOBO`, `TestGetChatTraceStepsRedactsSecretsAndEnforcesBounds`, `TestGetChatTraceStepsAuthorizationMatrixAndUniform404`, `TestInternalOBOTokenMintVerifyAndConstraints`, `TestInternalOBOEpochRevocationAndVerdictTTL`, `TestInternalOBOEndpointAllowlistAndMaterialRefusal`, `TestInternalOBORouteIsolationInAuthMiddleware`, all `TestInternalChat*`).
  - `go test -race ./internal/infra/db/migrate ./internal/infra/db/migrations ./internal/application/agentexecution ./internal/infra/db/repos ./internal/audit/... ./internal/api/v2/toolkits/...`: **PASS** (including `TestCatalogueInternalToolListMatchesTheSQLGate`, `TestEveryEventTypeIsInTheVocabulary`).
  - **PostgreSQL-gated integration tests SKIPPED** (`ELITEA_TEST_DATABASE_URL` unset in this worktree environment): `TestPostgresBuilderChangesetsAtomicClaimAndTTLSweep` (verified explicitly: `SKIP: set ELITEA_TEST_DATABASE_URL`).
  - `~/go/bin/govulncheck ./...` (`services/elitea-main`): **PASS** (`0 vulnerabilities found` in imported/called symbols; 1 unused std/module note pre-existing).
  - `cargo test --offline --locked --lib -- agents::internal_tools` (`services/elitea-worker-rust`): **24 passed; 0 failed** (`3436 filtered out`).
  - `cargo clippy --offline --locked --lib --tests -- -D warnings` (`services/elitea-worker-rust`): **PASS** (exit 0).
  - `cargo test --offline --lib` (`libs/rust/platform-rpc`): **6 passed; 0 failed**.
  - `cargo deny --offline --all-features check advisories` (`services/elitea-worker-rust`): **PASS** (`advisories ok`).
  - Secret scan across `git diff` + untracked files: `FULL_SECRET_SCAN_CLEAN`.
- **Fixtures & Real-Browser Status:**
  - All unit and race tests in this PR run against deterministic in-memory stores/HTTP probes (`MemoryBuilderChangesetStore`, `rolePermissionResolver`, `fakeContextChecker`, `stubBuilderAppExecutor`). No Docker/Kind stack or browser rehearsal was booted in this PR scope.

## 6. Follow-Ups

1. Run `go test -race ./internal/api/v2/mcp/... -run Postgres` with `ELITEA_TEST_DATABASE_URL` against a migrated PostgreSQL 18 instance to verify `TestPostgresBuilderChangesetsAtomicClaimAndTTLSweep` and `PostgresContextChecker` end-to-end.
2. PR 3-D will register pipeline node reference docs via `mcp.RegisterBuilderRefDoc(...)` and wire the Web UI `elitea_builder` toggle + synchronized drift-test lists (`internalTools.ts`, `agent_chat.sql`, `start.go`, `capabilities_handler.go`).
3. Boot a disposable real-model stack to record live browser + `eio1.` OBO end-to-end evidence.
