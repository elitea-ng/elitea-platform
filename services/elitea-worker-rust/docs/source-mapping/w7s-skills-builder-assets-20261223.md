# Wave 7S — Internal MCP Multi-File Skills Authoring (2026-12-23)

Status: `ported` (Go Main MCP/builder/skills/repos unit + race + authz + wiring tests green; security review findings F1–F7 resolved; live disposable-stack browser/E2E verification runs in the next phase).

## Business Behavior & Deliberate Deviations

- **Current platform reference:** Skills package authoring (`SKILL.md` plus `references/`, `assets/`, `scripts/`), versioned draft-only file writes, object-store deduplication (`STORAGE_GUID_COPIES`), and `elitea_core/builder` / `elitea_core/skills` internal MCP categories.
- **What Wave 7S adds:**
  1. Reuses `RouterConfig.SkillsRepo` (already wired in `cmd/elitea-main/main.go:4003` via `dbrepos.NewSkillsRepo(pool).WithObjectStore(objectStore)`, no `main.go` edit required) inside `mountMCPServerRoutes` (`internal/api/router.go:1782,1804,2873`) via `v2mcp.WithInternalSkillsRepo` (`internal/api/v2/mcp/handler.go:354`), keeping REST and MCP skill storage identical (including `STORAGE_GUID_COPIES=copy`).
  2. Fixes `readBuilderState` for `"skill"` (`internal/api/v2/mcp/builder_execute.go:960`) to read `version_details` (plus top-level `instructions`/`tags`/`version_id`/`default_version_id` fallbacks), parse string version IDs via `parsePositiveIDArg` (`internal/api/v2/mcp/internal_skills_files.go:868`), include `meta`, `run_settings`, `manifest_sha256`, and `files` metadata via `internalListSkillFiles`, fail loudly on non-200 `internalListSkillFiles` (never masking `503` with stale `verMap["files"]`), and keep `revision` sensitive to file manifest changes.
  3. Exposes all 5 skill package file operations in `elitea_core/skills` (`get_elitea_core_skill_files`, `get_elitea_core_skill_file`, `put_elitea_core_skill_file`, `patch_elitea_core_skill_file`, `delete_elitea_core_skill_file`):
     - `OBOOpRead`: `get_elitea_core_skill_files`, `get_elitea_core_skill_file`.
     - `OBOOpBuild`: `put_elitea_core_skill_file`, `patch_elitea_core_skill_file`.
     - **Destructive gate (F1):** `delete_elitea_core_skill_file` is intentionally **excluded** from `endpointOperations` (`internal/api/v2/mcp/internal_obo.go:643-654`) and rejected for `auth.CredentialKindRun` / `InternalOBOClaimsFromContext` in `callInternalSkillTool` (`internal/api/v2/mcp/server.go:429`). Automated/agent runs must delete skill files via `builder_propose(delete_files=...)` + user confirmation (`ConfirmChangeset`); only direct human callers holding `models.applications.skills.update` may call `delete_elitea_core_skill_file` directly.
  4. Adds multi-file authoring to `elitea_core/builder` (`builder_read` optional `file_path`, plus `builder_propose` / `builder_apply` declarative `files`, `rename_files`, and `delete_files` alongside `instructions`/`SKILL.md`), rejecting `"file_upserts"` and unknown keys on `skill` `create`, failing fast with `503` when `skillFileStorageAvailable()` is false, marking `delete_files` changesets `destructive: true`, and emitting `builderAudit.Record` with `IsError: true` and `ReasonCode` on `partial_failure` (`builder_execute.go:1677-1695`).
  5. Enforces stricter Rust-runtime write compatibility rules on top of `skills.NormalizeSkillFilePath` (`<= 256`-byte path, no dotfiles or trailing-dot segments, encoded-separator refusal, `^scripts/[A-Za-z0-9_./-]+\.py$` for `.py` scripts with non-`.py` guidance preserving `scripts/requirements.txt`, `renameFile` legacy guard refusing binary / `> 512 KiB` / secret-bearing files renamed to `scripts/*.py`, `<= 256` files and `<= 16 MiB` total hydrated bytes enforced **atomically inside `FOR UPDATE OF sv`** via `BoundedPackageFileWriter.PutVersionFileWithLimits` returning committed `manifest_sha256`, `<= 512 KiB` per text file, `<= 32` items / `<= 2 MiB` per changeset), draft-only `409 Conflict` refusal (`published`/`embedded`), `max_bytes` range `4..65536`, and `CREDENTIALS_VIA_FORM` (`403`) secret scanning.
  6. Adds natural LLM authoring guidance in `builderRefDocs["skill"]`, `builder_read`/`builder_propose`/`delete_elitea_core_skill_file` descriptions, and `builderAskNotice` (`internal/application/agentexecution/builder_notice.go:41`).
- **Deliberately not ported / exceptions & caveats:**
  - `mcpwire.MaxRequestBytes` remains `1 << 20` (`1 MiB`) unchanged: a single HTTP JSON-RPC `builder_propose` call is capped at `1 MiB` on the wire even though `parseBuilderSkillFileOps` enforces `2 MiB` per changeset (`internal_skills_files.go:29`).
  - **Redaction coverage limits (`redact.go`):** `ContainsCredentialMaterial` and `RedactCredentialString` cover structured secret key names plus known raw credential prefixes/patterns (PEM private keys, URL userinfo, `Authorization`/Bearer/Basic headers, and listed vendor/platform token prefixes). They are heuristic pattern checks, not a DLP guarantee for arbitrary unlabeled high-entropy secrets. On `get_elitea_core_skill_file` slice reads (`offset_bytes` / `max_bytes`), `RedactCredentialString` operates on the returned slice bytes, so a secret token split exactly across two slice boundaries would not match within a single chunk (mitigated on MCP-authored files by write-time rejection before storage).
  - Zero DB migrations added; existing `skill_version_files`, `skill_file_content_refs`, and `builder_changesets` tables are reused unchanged.
  - `internalUpdateSkill` still does not persist `run_settings` edits directly (pre-existing gap, outside Wave 7S scope).

## Changed Paths

- `services/elitea-main/internal/api/v2/skills/package_files.go` — `BoundedPackageFileWriter` optional interface and `ValidatePackageLimitsWithCaps` (reused by `ValidatePackageLimits`).
- `services/elitea-main/internal/api/v2/skills/package_files_test.go` — unit tests for `ValidatePackageLimitsWithCaps`.
- `services/elitea-main/internal/infra/db/repos/skills_package_files.go` — `SkillsRepo.PutVersionFileWithLimits` / `putVersionFileWithLimits` enforcing caller caps atomically inside `FOR UPDATE OF sv` and returning committed `manifest_sha256` from `recomputeManifestInTx`.
- `services/elitea-main/internal/api/v2/mcp/handler.go` — `WithInternalSkillsRepo` option wiring `skillsapi.Repository` (+ `PackageFileRepository` assertion).
- `services/elitea-main/internal/api/v2/mcp/server.go` — `callInternalSkillTool` rejects `CredentialKindRun` / OBO callers on `delete_elitea_core_skill_file`.
- `services/elitea-main/internal/api/v2/mcp/internal_obo.go` — `endpointOperations` registrations for `get_elitea_core_skill_files`, `get_elitea_core_skill_file`, `put_elitea_core_skill_file`, `patch_elitea_core_skill_file` (`delete_elitea_core_skill_file` deliberately omitted).
- `services/elitea-main/internal/api/v2/mcp/internal_skills_catalog.go` — 5 new `elitea_core/skills` tool schemas (`max_bytes` `4..65536`, human-only delete description) & operation constants.
- `services/elitea-main/internal/api/v2/mcp/internal_skills_execute.go` — `files` field, `newRepositoryInternalSkillExecutor`, switch dispatch.
- `services/elitea-main/internal/api/v2/mcp/internal_skills_files.go` — path/UTF-8/secret validation, `skillFileStorageAvailable`, `listFiles`/`getFile`/`putFile` (via `BoundedPackageFileWriter`)/`renameFile` (with legacy `scripts/*.py` guard + checked `ListVersionFiles`)/`deleteFile` (checked `ListVersionFiles`), builder file-op parser/serializer/diff summarizer, `parsePositiveIDArg`, `partialFailureStatus`.
- `services/elitea-main/internal/api/v2/mcp/builder_catalog.go` — `file_path` on `builder_read`, updated descriptions & `builderRefDocs["skill"]`.
- `services/elitea-main/internal/api/v2/mcp/builder_execute.go` — fixed `"skill"` `readBuilderState` (fails loudly on non-200 `internalListSkillFiles`), `file_path` read support, `skill` `create` allowlist rejecting `file_upserts`/unknown keys, `skillFileStorageAvailable` fail-fast `503` checks, `builder_propose`/`builder_apply` multi-file execution, `destructive: true` on `delete_files`, `partial_failure` reporting + audit event.
- `services/elitea-main/internal/application/agentexecution/builder_notice.go` — concise multi-file skill authoring line in `builderAskNotice`.
- `services/elitea-main/internal/api/router.go` — pass `cfg.SkillsRepo` as final parameter to `mountMCPServerRoutes` into `v2mcp.WithInternalSkillsRepo(skillsRepo)`.
- `services/elitea-main/internal/api/v2/mcp/skills_builder_assets_test.go` — Wave 7S unit/boundary/race/authz/OBO/drift/partial-failure/audit/legacy-rename/fail-fast test suite.
- `services/elitea-main/internal/api/router_skills_mcp_wiring_test.go` — source-level wiring guard test.
- `services/elitea-main/internal/api/v2/mcp/internal_skills_server_test.go`, `internal_skills_version_contract_test.go`, `builder_test.go` — updated tool counts & realistic `internalGetSkill` fixture (`version_details`).
- `services/elitea-worker-rust/docs/source-mapping/w7s-skills-builder-assets-20261223.md`, `services/elitea-worker-rust/docs/source-mapping/README.md` — delivery evidence.

Note: `services/elitea-main/cmd/elitea-main/main.go` required zero changes because `RouterConfig.SkillsRepo` is already wired via `skillsRepository(pool, objectStore)` at line `4003`.

## Verification & Test Counts

Boundary exercised: in-process unit/component tests, race detector, `go vet`, and router source-level wiring guards (Postgres-gated integration tests skipped without a test DB URL).

| Command | Result |
| --- | --- |
| `gofmt -w <changed go files>` | clean |
| `go vet ./internal/api/v2/mcp/... ./internal/api/v2/skills/... ./internal/infra/db/repos/... ./internal/application/agentexecution/... ./internal/api/... ./cmd/elitea-main/...` | pass (0 issues) |
| `go test -race -count=1 ./internal/api/v2/mcp/... ./internal/api/v2/skills/...` | pass (`mcp`: `534` pass / `83` skip / `0` fail; `skills`: `168` pass / `10` skip / `0` fail) |
| `go test -race -count=1 ./internal/infra/db/repos -run 'TestSkill\|TestPackageFile'` | pass (`0` pass / `23` skip / `0` fail — all DB-gated PG tests) |
| `go test -count=1 ./internal/api -run 'Test.*Skill\|TestPlatformMCP\|TestProductionRouter\|TestInternalMCP'` | pass (`187` pass / `0` skip / `0` fail) |
| `govulncheck` | NOT INSTALLED in this environment |

Total observed test actions (latest pass after F1–F7 fixes): **889 passed, 116 skipped** (DB-gated Postgres integration tests across `mcp`, `skills`, `repos`), **0 failed** (`agentexecution` unchanged since `b7fd8219f`, previously `816` pass / `0` skip / `0` fail).

## Performance / Durability / Resilience / Security

| Property | Enforced in code (`path:line`) | Proving test | Measured / observed result |
| --- | --- | --- | --- |
| **Performance** | Named bounds (`internal_skills_files.go:22-29`: path `256B`, file `512 KiB`, read slice `4..65536B`, changeset `32` files / `2 MiB`, package `256` files / `16 MiB`); `getFile` inspects manifest metadata via `ListVersionFiles` before fetching blobs; `PutVersionFileWithLimits` returns committed `manifest_sha256` directly without a second read; `summarizeSkillFileDiff` replaces raw bodies with `{path, size_bytes, sha256}`. | `TestInternalSkillFileOperationsBoundsBinarySecretsAndDraftStatus`, `TestBuilderSkillReadMultiFileRoundtripDriftAndPartialFailure` | Binary read returns `422` without downloading blob bytes; `diff` excludes raw file text; `mcp` suite passes in `10.9s` under `-race`. |
| **Durability** | Reuses `SkillsRepo` object-store backing (`handler.go:354`, `router.go:1804`) and enforces MCP `256`-file / `16 MiB` ceilings **atomically inside `FOR UPDATE OF sv`** (`repos/skills_package_files.go:668-765`, `internal_skills_files.go:386`); `renameFile`/`deleteFile` check `ListVersionFiles` errors loudly (`internal_skills_files.go:403,507`); `builder_read` includes `manifest_sha256` in `state` (failing loudly on `503`); `builder_apply` executes `ClaimApply` -> mutate -> `CompleteApply`, setting `mutated = true` and recording `builderAudit.Record` (`builder_execute.go:1677-1695`) on `partial_failure`. | `TestWithInternalSkillsRepoWiresPackageFileRepository`, `TestInternalSkillFileOperationsBoundsBinarySecretsAndDraftStatus`, `TestBuilderSkillReadMultiFileRoundtripDriftAndPartialFailure`, `TestPackageFileLimits` | Concurrent 255-file & 16 MiB races commit exactly 1 write (`[200 400]`); manifest drift returns `409`; create/update `partial_failure` marks `Applied=true` and emits audit event with `IsError=true`, `ReasonCode="skill_files_partial_failure"`. |
| **Resilience** | `max_bytes` `4..65536` ensures UTF-8 rune-safe pagination always advances past any 4-byte rune; explicit `409` on `published`/`embedded`; `skillFileStorageAvailable()` (`internal_skills_files.go:98`) fails fast with `503` before mutating scalars; `400` on invalid keys (`file_upserts`/unknown) on `skill` `create` and invalid bounds (`0`, `3`, `65537`, `33` files, `512 KiB+1`, `2 MiB+1`, `257` files, `16 MiB+1`); typed `422 partial_failure` (`partialFailureStatus` at `internal_skills_files.go:885`) strips raw 5xx text; `mcpwire.MaxRequestBytes` (`1 MiB`) enforced on HTTP wire. | `TestInternalSkillFileOperationsBoundsBinarySecretsAndDraftStatus`, `TestBuilderSkillReadMultiFileRoundtripDriftAndPartialFailure` | `max_bytes=3` rejected (`400`), `max_bytes=4` advances past 4-byte emoji; `"injected blob store failure"` absent from `partial_failure`; `503` fail-fast verified on `builder_read`, `builder_propose`, and `builder_apply`. |
| **Security** | `validateMCPSkillFilePath` (`internal_skills_files.go:56`) enforces `skills.NormalizeSkillFilePath`, encoded separator refusal, `<= 256B`, no dotfiles/trailing-dot segments, and `^scripts/[A-Za-z0-9_./-]+\.py$`; `renameFile` guards legacy binary / `> 512 KiB` / secret-bearing files renamed to `scripts/*.py`; `validateMCPSkillTextContent` (`internal_skills_files.go:84`) enforces `403 CREDENTIALS_VIA_FORM`; `delete_elitea_core_skill_file` excluded from `internal_obo.go:643-654` and rejected for `CredentialKindRun` / OBO in `server.go:429`; `delete_files` sets `destructive: true` (user confirmation required); `project_id` clamped; `foldervisibility` inherited via `SkillsRepo`; `getFile` redacts slices via `RedactCredentialString` (see caveats above). | `TestInternalSkillFilePathAndScriptValidation`, `TestInternalSkillFileAuthzAndOBOMatrix`, `TestBuilderSkillReadMultiFileRoundtripDriftAndPartialFailure` | OBO `build` & `CredentialKindRun` denied `delete_elitea_core_skill_file` (human owner allowed); builder file authz + RBAC revocation between propose/apply verified; legacy binary/`>512 KiB`/secret renames to `scripts/*.py` refused; raw secrets refused with `403 CREDENTIALS_VIA_FORM`. |

## Recovery Guarantees (§2)

| Component | Phase | Class | Enforcing code (`path:line`) | Proving evidence |
| --- | --- | --- | --- | --- |
| Main (MCP) | List / Read skill files (`get_elitea_core_skill_files`, `get_elitea_core_skill_file`, `builder_read`) | **I** — Idempotent retry | `internal_skills_files.go:195,222`, `builder_execute.go:960` | Pure read over `SkillsRepo` / object store; fails loudly on `503` (never stale fallback). |
| Main (MCP) | Single-file write / rename / delete (`put`/`patch`/`delete_elitea_core_skill_file`) | **I** — Idempotent retry (put) / **F** — Typed failure (frozen/conflict/missing/OBO-delete) | `internal_skills_files.go:337,403,507`, `repos/skills_package_files.go:668`, `server.go:429` | Atomic `FOR UPDATE OF sv` cap enforcement + draft lock + committed `manifest_sha256`; run tokens refused on direct delete. |
| Main (MCP) | Multi-file `builder_apply` (`create` / `update`) | **F** — Typed partial failure (replay-fenced + audited) | `builder_execute.go:1555,1677-1695,1908`, `internal_skills_files.go:885` | If a later file write fails after skill creation or an earlier delete/rename/update commits, `mutated = true` triggers `CompleteApply`, records an error audit event (`partial_failure`), and returns `422 skill_files_partial_failure` without leaking raw 5xx messages. |
| PostgreSQL / Object store | File blob staging, atomic caps & `manifest_sha256` | **I** — Content-addressed staging before DB commit | `handler.go:354`, `router.go:1804`, `repos/skills_package_files.go:142,668-765` | Shared `SkillsRepo` wired with `objectStore` (`STORAGE_GUID_COPIES`); atomic caps enforced under `FOR UPDATE OF sv`. |
| Worker / Sandbox / NATS / LLM Gateway / Web | Not modified in Wave 7S | N/A | — | Existing Worker `read_skill_file` / `run_skill_script` contracts enforced at MCP write time; live stack verification deferred to next phase. |

## Live Browser / E2E Status & Fixtures

- **Not executed in this track:** No disposable stack was started and no browser/E2E tests were run. Live disposable-stack verification (creating a multi-file skill via chat Builder, inspecting files in UI, running `read_skill_file` and `run_skill_script` in a sandbox, reload check, and `STORAGE_GUID_COPIES=copy` persistence) runs in the next phase.
- **Fixtures used:** In-process `memSkillsRepo` fake inside `skills_builder_assets_test.go` (no database or UI fixtures).

## Follow-ups & Open Items

1. Install/run `govulncheck` in CI or a networked toolchain environment (not installed locally).
2. Run Postgres-gated integration tests (`mcp`: 83 skipped, `skills`: 10 skipped, `repos`: 23 skipped) against a live disposable DB to exercise `SkillsRepo.PutVersionFileWithLimits` under real PG `FOR UPDATE OF sv` concurrency, `STORAGE_GUID_COPIES=copy`, `foldervisibility`, and `lockDraftVersionInTx`.
3. Run live disposable-stack chat/browser/sandbox E2E verifying Builder authors `references/`, `assets/`, and `scripts/*.py` and Rust Worker executes them via `read_skill_file` / `run_skill_script`.
4. Pre-existing item noted during reading: `internalUpdateSkill` (`internal_skills_execute.go`) handles `name`, `description`, `instructions`, `tags`, and `meta`, not `run_settings`.
5. `mcpwire.MaxRequestBytes` (`1 MiB`) remains the single-request HTTP transport cap; if single-changeset authoring > `1 MiB` is ever needed, design an explicit chunked/staged upload flow rather than raising the global JSON-RPC body limit.
6. Consider returning committed `manifest_sha256` directly from `RenameVersionFile` / `DeleteVersionFile` in a future repository interface version so post-mutation `ListVersionFiles` calls can be eliminated entirely.
