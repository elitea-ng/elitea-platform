# Wave 7S — Internal MCP Multi-File Skills Authoring (2026-12-23)

Status: `ported` (Go Main MCP/builder unit + race + authz + wiring tests green; live disposable-stack browser/E2E verification runs in the next phase).

## Business Behavior & Deliberate Deviations

- **Current platform reference:** Skills package authoring (`SKILL.md` plus `references/`, `assets/`, `scripts/`), versioned draft-only file writes, object-store deduplication (`STORAGE_GUID_COPIES`), and `elitea_core/builder` / `elitea_core/skills` internal MCP categories.
- **What Wave 7S adds:**
  1. Reuses `RouterConfig.SkillsRepo` (already wired in `cmd/elitea-main/main.go:4003` via `dbrepos.NewSkillsRepo(pool).WithObjectStore(objectStore)`, no `main.go` edit required) inside `mountMCPServerRoutes` (`internal/api/router.go:1782,1804,2873`) via `v2mcp.WithInternalSkillsRepo` (`internal/api/v2/mcp/handler.go:354`), keeping REST and MCP skill storage identical (including `STORAGE_GUID_COPIES=copy`).
  2. Fixes `readBuilderState` for `"skill"` (`internal/api/v2/mcp/builder_execute.go:960`) to read `version_details` (plus top-level `instructions`/`tags`/`version_id`/`default_version_id` fallbacks), parse string version IDs via `parsePositiveIDArg` (`internal/api/v2/mcp/internal_skills_files.go:824`), include `meta`, `run_settings`, `manifest_sha256`, and `files` metadata via `internalListSkillFiles`, and keep `revision` sensitive to file manifest changes.
  3. Exposes all 5 skill package file operations in `elitea_core/skills` (`get_elitea_core_skill_files`, `get_elitea_core_skill_file`, `put_elitea_core_skill_file`, `patch_elitea_core_skill_file`, `delete_elitea_core_skill_file`) with strict OBO classification (`internal/api/v2/mcp/internal_obo.go:647-654`: `OBOOpRead` for list/read, `OBOOpBuild` for put/rename/delete).
  4. Adds multi-file authoring to `elitea_core/builder` (`builder_read` optional `file_path`, plus `builder_propose` / `builder_apply` declarative `files`, `rename_files`, and `delete_files` alongside `instructions`/`SKILL.md`), with `delete_files` marking changesets `destructive: true` (requiring explicit user confirmation via `ConfirmChangeset`).
  5. Enforces stricter Rust-runtime write compatibility rules on top of `skills.NormalizeSkillFilePath` (`<= 256`-byte path, no dotfiles or trailing-dot segments, encoded-separator refusal, `^scripts/[A-Za-z0-9_./-]+\.py$` for `.py` scripts with non-`.py` guidance preserving `scripts/requirements.txt`, `<= 256` files, `<= 16 MiB` total hydrated package bytes, `<= 512 KiB` per text file, `<= 32` files / `<= 2 MiB` per changeset), draft-only `409 Conflict` refusal (`published`/`embedded`), and `CREDENTIALS_VIA_FORM` (`403`) secret scanning.
  6. Adds natural LLM authoring guidance in `builderRefDocs["skill"]`, `builder_read`/`builder_propose` tool descriptions, and `builderAskNotice` (`internal/application/agentexecution/builder_notice.go:41`).
- **Deliberately not ported / exceptions:**
  - `mcpwire.MaxRequestBytes` remains `1 << 20` (`1 MiB`) unchanged: a single HTTP JSON-RPC `builder_propose` call is capped at `1 MiB` on the wire even though `parseBuilderSkillFileOps` enforces `2 MiB` per changeset (`internal_skills_files.go:28`). Larger packages can be authored across multiple `put_elitea_core_skill_file` calls or follow-up `builder_propose` calls without weakening the global JSON-RPC body DoS guard.
  - Zero DB migrations added; existing `skill_version_files`, `skill_file_content_refs`, and `builder_changesets` tables are reused unchanged.
  - `internalUpdateSkill` still does not persist `run_settings` edits directly (pre-existing gap, outside Wave 7S scope).

## Changed Paths

- `services/elitea-main/internal/api/v2/mcp/handler.go` — `WithInternalSkillsRepo` option wiring `skillsapi.Repository` (+ `PackageFileRepository` assertion).
- `services/elitea-main/internal/api/v2/mcp/internal_obo.go` — `endpointOperations` registrations for all 5 new skill file tools.
- `services/elitea-main/internal/api/v2/mcp/internal_skills_catalog.go` — 5 new `elitea_core/skills` tool schemas & operation constants.
- `services/elitea-main/internal/api/v2/mcp/internal_skills_execute.go` — `files` field, `newRepositoryInternalSkillExecutor`, switch dispatch.
- `services/elitea-main/internal/api/v2/mcp/internal_skills_files.go` — path/UTF-8/secret/budget validation, simulator, `listFiles`/`getFile`/`putFile`/`renameFile`/`deleteFile`, builder file-op parser/serializer/diff summarizer, `parsePositiveIDArg`, `partialFailureStatus`.
- `services/elitea-main/internal/api/v2/mcp/builder_catalog.go` — `file_path` on `builder_read`, updated descriptions & `builderRefDocs["skill"]`.
- `services/elitea-main/internal/api/v2/mcp/builder_execute.go` — fixed `"skill"` `readBuilderState` (`version_details`, string ID parsing, `manifest_sha256`, `files`), `file_path` read support, `builder_propose`/`builder_apply` multi-file validation/staging/re-validation/execution, `destructive: true` on `delete_files`, `partial_failure` reporting.
- `services/elitea-main/internal/application/agentexecution/builder_notice.go` — concise multi-file skill authoring line in `builderAskNotice`.
- `services/elitea-main/internal/api/router.go` — pass `cfg.SkillsRepo` as final parameter to `mountMCPServerRoutes` into `v2mcp.WithInternalSkillsRepo(skillsRepo)` (preserving existing arg order for catalogue tests).
- `services/elitea-main/internal/api/v2/mcp/skills_builder_assets_test.go` — Wave 7S unit/boundary/authz/OBO/drift/partial-failure test suite.
- `services/elitea-main/internal/api/router_skills_mcp_wiring_test.go` — source-level wiring guard test.
- `services/elitea-main/internal/api/v2/mcp/internal_skills_server_test.go`, `internal_skills_version_contract_test.go`, `builder_test.go` — updated tool counts & realistic `internalGetSkill` fixture (`version_details`).
- `services/elitea-worker-rust/docs/source-mapping/w7s-skills-builder-assets-20261223.md`, `services/elitea-worker-rust/docs/source-mapping/README.md` — delivery evidence.

Note: `services/elitea-main/cmd/elitea-main/main.go` required zero changes because `RouterConfig.SkillsRepo` is already wired via `skillsRepository(pool, objectStore)` at line `4003`.

## Verification & Test Counts

Boundary exercised: in-process unit/component tests, race detector, `go vet`, and router source-level wiring guards (Postgres-gated integration tests skipped without a test DB URL).

| Command | Result |
| --- | --- |
| `gofmt -w <changed go files>` | clean |
| `go vet ./internal/api/v2/mcp/... ./internal/api/v2/skills/... ./internal/application/agentexecution/... ./internal/api/... ./cmd/elitea-main/...` | pass (0 issues) |
| `go test -race -count=1 ./internal/api/v2/mcp/... ./internal/api/v2/skills/... ./internal/application/agentexecution/...` | pass (`mcp`: `534` pass / `83` skip / `0` fail; `skills`: `168` pass / `10` skip / `0` fail; `agentexecution`: `816` pass / `0` skip / `0` fail) |
| `go test -count=1 ./internal/api -run 'Test.*Skill\|TestPlatformMCP\|TestProductionRouter\|TestInternalMCP'` | pass (`187` pass / `0` skip / `0` fail) |
| `govulncheck` | NOT INSTALLED in this environment |

Total observed test actions: **1,705 passed, 93 skipped** (DB-gated Postgres integration tests), **0 failed**.

## Performance / Durability / Resilience / Security

| Property | Enforced in code (`path:line`) | Proving test | Measured / observed result |
| --- | --- | --- | --- |
| **Performance** | Named bounds (`internal_skills_files.go:22-28`: path `256B`, file `512 KiB`, read slice `65536B`, changeset `32` files / `2 MiB`, package `256` files / `16 MiB`); `getFile` inspects manifest metadata via `ListVersionFiles` before fetching blobs so binary files never stream large objects; `summarizeSkillFileDiff` replaces raw bodies with `{path, size_bytes, sha256}` in `builder_propose` replies. | `TestInternalSkillFileOperationsBoundsBinarySecretsAndDraftStatus`, `TestBuilderSkillReadMultiFileRoundtripDriftAndPartialFailure` | Binary read returns `422` without downloading blob bytes; `diff` excludes raw file text; `mcp` suite passes in `9.8s` under `-race`. |
| **Durability** | Reuses `SkillsRepo` object-store backing (`handler.go:354`, `router.go:1804`) which stages blobs before DB commit under advisory locks and recomputes `manifest_sha256`. `builder_read` includes `manifest_sha256` in `state` so `revision` detects concurrent file edits; `builder_apply` executes `ClaimApply` -> mutate -> `CompleteApply`, setting `mutated = true` on `partial_failure` so replay cannot create duplicate skills. | `TestWithInternalSkillsRepoWiresPackageFileRepository`, `TestBuilderSkillReadMultiFileRoundtripDriftAndPartialFailure` | Concurrent file edit produces `409 conflict`; replayed `partial_failure` changeset is refused without calling `Create` a second time. |
| **Resilience** | Strict UTF-8 / rune-aligned slice boundaries (`getFile`), explicit `409` on `published`/`embedded`, `400` on invalid bounds (`0`, `65537`, `33` files, `512 KiB + 1`, `2 MiB + 1`, `257` files, `16 MiB + 1`), typed `422 partial_failure` (`partialFailureStatus` at `internal_skills_files.go:840`) preserving `skill_id`, `version_id`, `succeeded_files`, and `failed_file` without weakening 5xx redaction, and `mcpwire.MaxRequestBytes` (`1 MiB`) enforced at transport boundary. | `TestInternalSkillFileOperationsBoundsBinarySecretsAndDraftStatus`, `TestBuilderSkillReadMultiFileRoundtripDriftAndPartialFailure` | Exact limit passes; `limit+1` fails cleanly; 5xx downstream file write returns typed `422 skill_files_partial_failure` without leaking raw error text. |
| **Security** | `validateMCPSkillFilePath` (`internal_skills_files.go:55`) enforces `skills.NormalizeSkillFilePath`, encoded separator refusal (`%2f`/`%5c`/`%00`), `<= 256B`, no dotfiles/trailing-dot segments, and `^scripts/[A-Za-z0-9_./-]+\.py$`; `validateMCPSkillTextContent` (`internal_skills_files.go:83`) runs `ContainsCredentialMaterial` (`403 CREDENTIALS_VIA_FORM`) in `putFile`, `builder_propose`, and `builder_apply`; all 5 tools registered in `internal_obo.go:647-654`; `project_id` clamped to endpoint URL; `delete_files` sets `destructive: true`; `foldervisibility` inherited via `SkillsRepo`; `getFile` redacts returned text via `RedactCredentialString`. | `TestInternalSkillFilePathAndScriptValidation`, `TestInternalSkillFileAuthzAndOBOMatrix`, `TestBuilderSkillReadMultiFileRoundtripDriftAndPartialFailure` | Full authz matrix (unauth, viewer, owner, foreign project, mismatched `project_id`, OBO read vs build, unknown tool) passes; raw secrets refused with `403 CREDENTIALS_VIA_FORM`; vault refs `{{secret.NAME}}` and `os.environ` allowed. |

## Recovery Guarantees (§2)

| Component | Phase | Class | Enforcing code (`path:line`) | Proving evidence |
| --- | --- | --- | --- | --- |
| Main (MCP) | List / Read skill files (`get_elitea_core_skill_files`, `get_elitea_core_skill_file`, `builder_read`) | **I** — Idempotent retry | `internal_skills_files.go:207,232`, `builder_execute.go:791` | Pure read over `SkillsRepo` / object store; `TestInternalSkillFileOperationsBoundsBinarySecretsAndDraftStatus`, `TestBuilderSkillReadMultiFileRoundtripDriftAndPartialFailure`. |
| Main (MCP) | Single-file write / rename / delete (`put`/`patch`/`delete_elitea_core_skill_file`) | **I** — Idempotent retry (put) / **F** — Typed failure (frozen/conflict/missing) | `internal_skills_files.go:344,413,465`, `repos/skills_package_files.go:631` | Draft-locked `lockDraftVersionInTx` prevents frozen mutation (`409`); `put` upserts by `(version_id, path_lower)` with pre-staged content-addressed blobs. |
| Main (MCP) | Multi-file `builder_apply` (`create` / `update`) | **F** — Typed partial failure (replay-fenced) | `builder_execute.go:1388-1405` (`ClaimApply` + `manifest_sha256` lock), `internal_skills_files.go:840` (`partialFailureStatus`), `applySkillChangeset` | If a later file write fails after skill creation or an earlier mutation commits, `mutated = true` triggers `CompleteApply` (preventing duplicate skill creation on replay) and returns `skill_files_partial_failure` naming `succeeded_files` and `failed_file`. |
| PostgreSQL / Object store | File blob staging & `manifest_sha256` | **I** — Content-addressed staging before DB commit | `handler.go:354`, `router.go:1804`, `repos/skills_package_files.go:662` | Shared `SkillsRepo` wired with `objectStore` (`STORAGE_GUID_COPIES`); no DB row commits pointing to an absent blob. |
| Worker / Sandbox / NATS / LLM Gateway / Web | Not modified in Wave 7S | N/A | — | Existing Worker `read_skill_file` / `run_skill_script` contracts enforced at MCP write time; live stack verification deferred to next phase. |

## Live Browser / E2E Status & Fixtures

- **Not executed in this track:** No disposable stack was started and no browser/E2E tests were run. Live disposable-stack verification (creating a multi-file skill via chat Builder, inspecting files in UI, running `read_skill_file` and `run_skill_script` in a sandbox, reload check, and `STORAGE_GUID_COPIES=copy` persistence) runs in the next phase.
- **Fixtures used:** In-process `memSkillsRepo` fake inside `skills_builder_assets_test.go` (no database or UI fixtures).

## Follow-ups & Open Items

1. Install/run `govulncheck` in CI or a networked toolchain environment (not installed locally).
2. Run Postgres-gated integration tests (`mcp`: 83 skipped, `skills`: 10 skipped) against a live disposable DB to exercise `SkillsRepo` + `STORAGE_GUID_COPIES=copy` + `foldervisibility` + `lockDraftVersionInTx` end-to-end.
3. Run live disposable-stack chat/browser/sandbox E2E verifying Builder authors `references/`, `assets/`, and `scripts/*.py` and Rust Worker executes them via `read_skill_file` / `run_skill_script`.
4. Pre-existing item noted during reading: `internalUpdateSkill` (`internal_skills_execute.go`) handles `name`, `description`, `instructions`, `tags`, and `meta`, not `run_settings`.
5. `mcpwire.MaxRequestBytes` (`1 MiB`) remains the single-request HTTP transport cap; if single-changeset authoring > `1 MiB` is ever needed, design an explicit chunked/staged upload flow rather than raising the global JSON-RPC body limit.
