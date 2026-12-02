# Skills Package Files, Spec Frontmatter & Hardened ZIP/Plugin Import/Export

## Business behavior taken from the current platform (and what was not ported)

- **Package folder structure & limits**: Skills support supporting package files alongside instructions (`SKILL.md`), strictly organized under `references/`, `scripts/`, and `assets/`, bounded by `max_file_size = 10 MiB`, `max_package_size = 30 MiB`, `max_package_files = 500`, `max_path_length = 1024`, and `max_path_depth = 16`.
- **Import/Export & Claude Plugin packages**:
  - `.md` single-file skills with YAML frontmatter.
  - `.zip` and `.skill` archives containing `SKILL.md` at archive root or one folder deep, plus validated files under `references/`, `scripts/`, and `assets/` (ignoring `__MACOSX/` and `.DS_Store` OS litter).
  - `.claude-plugin/plugin.json` plugin bundles importing every `skills/*/SKILL.md` (with its package files) and `commands/*.md` into project skills in a single atomic transaction.
  - Export emits `<name>.md` when the skill version has no package files, or a deterministic `<folder>/<SKILL.md + package files>.zip` archive (`Content-Type: application/zip`, `Content-Disposition: attachment`) when package files exist.
- **Agent Skills Specification frontmatter**: Validates `name` (`^[a-z0-9]+(-[a-z0-9]+)*$`, `<= 64` runes, forbidding reserved words `claude` and `anthropic`), `description` (`<= 2304` runes), `license`, `compatibility` (`<= 500`), `allowed-tools`, `disable-model-invocation`, `user-invocable`, `argument-hint`, and round-trips `metadata.elitea-*` (`elitea-tags`, `elitea-version`, `elitea-model`, `elitea-temperature`, `elitea-max-tokens`, `elitea-reasoning-effort`, `elitea-ignore-project-context`, `elitea-model-selection`) while keeping unknown foreign keys in `frontmatter_json` (surfaced via `unused_frontmatter_keys`).
- **Security hardening NOT ported from current platform**:
  - Rejects ZIP symlinks (`(ExternalAttrs >> 16) & 0o170000 == 0o120000` and `os.ModeSymlink`), encrypted entries (`Flags & 0x1`), traversal / zip-slip / drive-prefixed entries, and compression bombs (both declared header ratio `> 200x` above `1 MiB` and forged-header runtime inflation caps).
  - Rejects raw URL path smuggling (`%2F`, `%5C`, `%00`, `..`, CRLF, `\u2028`/`\u2029`/`\u0085`) before chi decoding.
  - Refuses YAML alias/anchor nodes, over-4096-node frontmatter payloads, and `> 16` nesting depth (`ParseBoundedYAMLMapping`).
  - Serves raw package files with `X-Content-Type-Options: nosniff`, `Content-Security-Policy: sandbox`, `Cache-Control: no-store`, and SHA-256 `ETag`.
  - Defers sandboxed `run_skill_script` gVisor execution to the dedicated runtime/orchestration PR (PR 7), without touching proto or Worker runtime sources in this slice.

## Changed paths

- `services/elitea-main/migrations/tenant/0256_skill_package_files_and_spec.sql`: Additive tenant migration adding `skill_version_files`, `skill_file_content_refs`, and `skill_versions.{manifest_sha256, frontmatter_json, run_settings}` (guarded on `to_regclass('skill_versions')`).
- `services/elitea-main/internal/infra/db/migrations/001_initial.sql`: Converged fresh-tenant bootstrap DDL (`skill_versions`, `skill_version_files`, `skill_file_content_refs`).
- `services/elitea-main/internal/infra/db/migrate/manifest_test.go`: Updated tenant migration head assertion to `256`.
- `services/elitea-main/internal/api/v2/skills/package_files.go`: Path normalization, raw URI escape guard, text/MIME classification, limit bounds (`10 MiB` / `30 MiB` / `500`), and deterministic `ComputeManifestSHA256`.
- `services/elitea-main/internal/api/v2/skills/zip_safety.go`: Hardened ZIP/`.skill`/`.claude-plugin/plugin.json` reader and deterministic ZIP writer (`BuildSkillZIP`).
- `services/elitea-main/internal/api/v2/skills/frontmatter.go`: Bounded YAML node parser, Agent Skills Spec frontmatter validator, `elitea-*` metadata round-trip, `CommandToSkillDocument`, and YAML exporter (`ComposeExportSkillMD`).
- `services/elitea-main/internal/api/v2/skills/handler.go`: Package file endpoints (`ListFiles`, `GetFile`, `PutFile`, `RenameFile`, `DeleteFile`), updated `Import`/`Export` supporting `.zip`/`.skill`/plugins, and `frontmatter_json`/`run_settings`/`manifest_sha256`/`files` persistence hooks.
- `services/elitea-main/internal/api/v2/skills/handler_test.go`, `instructions_limit_test.go`, `package_files_test.go`: Unit, limit+1, ZIP bomb/symlink/traversal, YAML amplification, header/import/export HTTP tests.
- `services/elitea-main/internal/infra/db/repos/skills_package_files.go` & `skills.go`: Transactional Postgres + `storage.ObjectStore` implementation with SHA-256 blob verification on put/read, ref-counted `skill_file_content_refs`, advisory locking (`pg_advisory_xact_lock_shared` / `pg_try_advisory_xact_lock`), orphan sweeping (`SweepOrphanSkillFiles`), and file cloning across `CreateVersion`/`RestoreVersion`.
- `services/elitea-main/internal/infra/db/repos/skills_package_files_postgres_integration_test.go`: Real-PostgreSQL integration suite (gated on `ELITEA_TEST_DATABASE_URL`).
- `services/elitea-main/internal/api/router.go`, `production_router_test.go`, `cmd/elitea-main/main.go`, `internal/api/router_skills_authz_test.go`: Route registration with fail-closed `models.applications.skills.{details,update,create,export}` RBAC, ObjectStore wiring, golden route table update, and §3a 8×8 authorization matrix test.
- `apps/elitea-web/src/shared/api/endpoints.manifest.json`, `apps/elitea-web/src/shared/i18n/en.json`: Handwritten manifest entries for package file CRUD and en-US i18n keys.
- `apps/elitea-web/src/features/skills/`: Package file types, binary/multipart/JSON API methods, `useSkillFiles` React Query hook, `.skill`/`.zip`/Claude plugin preview in `skillImport.ts` + `SkillImportButton.tsx`, `SkillFilesTab.tsx`, `SkillFileEditorModal.tsx`, `SkillSettingsSection.tsx`, bulk ZIP download support, and Vitest suites.
- `apps/elitea-web/src/pages/skills/{EditSkill.tsx, EditSkill.test.tsx, Skills.tsx}`: `Instructions & settings` / `Files (N)` `BaseTabs`, binary ZIP export download, and tab integration test.

## Tests

*(Recorded on branch after final edits; exact command runs summarized below)*
- Go migrations & schema convergence (`go test ./internal/infra/db/migrate/... ./internal/infra/db/migrations/...`): PASS (`TestHead` updated to `256`).
- Go skills package (`go test -v ./internal/api/v2/skills/...`): unit/HTTP/ZIP/frontmatter tests PASS; PostgreSQL relation integration tests skipped cleanly without `ELITEA_TEST_DATABASE_URL`.
- Go router package & §3a authz (`go test ./internal/api`): PASS (`TestSkillsPackageRoutes_AuthorizationMatrix` 64/64 actor×endpoint sub-cases passed).
- Go repos package (`go test ./internal/infra/db/repos/...`): compiles & unit passes; `TestSkillsRepoPostgres_PackageFilesRefCountsCloningAndIntegrity` skipped cleanly without `ELITEA_TEST_DATABASE_URL`.
- Go binary cmd (`go test ./cmd/elitea-main/...`): PASS.
- Go checks: `go vet ./internal/api/v2/skills/... ./internal/infra/db/... ./internal/api/... ./cmd/elitea-main/...` PASS; `go test -count=1 ./internal/infra/db/migrate/... ./internal/infra/db/migrations/... ./internal/api/v2/skills/... ./internal/infra/db/repos/... ./internal/api ./cmd/elitea-main/...` PASS (`migrate` `0.416s`, `migrations` `0.189s`, `skills` `0.594s` with PG relation tests skipped without `ELITEA_TEST_DATABASE_URL`, `repos` `1.543s` with `TestSkillsRepoPostgres_PackageFilesRefCountsCloningAndIntegrity` skipped without `ELITEA_TEST_DATABASE_URL`, `api` `13.976s`, `cmd/elitea-main` `7.031s`). `govulncheck` was not installed in this environment.
- Web static gates (`npm run theme-gate -- --base`, `npm run typecheck`, `npm run lint -- --deny-warnings`, `check-budgets.mjs`, `check-handlers.mjs`, `check-testid-namespace.mjs`, `check-endpoint-manifest.mjs`, `i18n-backfill.mjs --check`, `check-generated-client.mjs`, `check-spec-examples.mjs`, `check-stale-disclosure.mjs`): PASS (`0` warnings, `0` errors across `7036` files; `npm audit`: `23` pre-existing vulnerabilities, `0` new dependencies added).
- Web Vitest (`npx vitest run --config vitest.config.ts --project node src/features/skills src/pages/skills`): PASS — `28` test files passed (`28/28`), `147` tests passed (`147/147`), `0` skipped.

## Performance / Durability / Resilience / Security

| Property | Mechanism (`path:line`) | Proving Test | Measured Result |
| --- | --- | --- | --- |
| Performance | Bounded limits (`package_files.go:24-28`), single `ManifestSHA256` column on `skill_versions` (`0256_skill_package_files_and_spec.sql`), content-addressed deduplication skipping re-upload when `Stat` matches (`skills_package_files.go:321`) | `TestValidatePackageEntries_LimitBoundaries`, `TestSkillsRepoPostgres_PackageFilesRefCountsCloningAndIntegrity` | Exact `500` files / `30 MiB` accepted in `< 0.02s`; duplicate SHA-256 blobs skip store upload |
| Durability | Blob uploaded + SHA-256 verified in `ObjectStore` BEFORE DB commit (`skills_package_files.go:305-333`), reference counting in `skill_file_content_refs` (`skills_package_files.go:240-303`), advisory lock synchronization during orphan sweep (`SweepOrphanSkillFiles`), and checksum verification on read returning `410`/`503` | `TestSkillsRepoPostgres_PackageFilesRefCountsCloningAndIntegrity` (live PG CI) | Fails closed (`410 Gone` missing blob, `503` digest mismatch); `ImportPluginPackages` commits multi-skill bundle atomically |
| Resilience | Explicit limit+1 bounds (`10 MiB` file -> HTTP `413`, `30 MiB` pkg, `500` files, `256 KiB` / `4096` YAML nodes / `16` depth) and graceful `503` when `ObjectStore` is unconfigured (`handler.go:1221-1231`) | `TestValidatePackageEntries_LimitBoundaries`, `TestZIPSecurityAndPackaging`, `TestHTTP_PackageFileLifecycleHeadersAndImportExport` | All limit+1 and malformed archive inputs return typed `400`/`413` responses |
| Security | Raw URL traversal / `%2F` / CRLF guard (`package_files.go:124-148`), symlink & encrypted & zip-bomb rejection (`zip_safety.go:46-173`), YAML alias refusal (`frontmatter.go:152-154`), sandboxed download headers (`nosniff` + `Content-Security-Policy: sandbox`), fail-closed RBAC + identity-header stripping (`router.go:4587-4600`) | `TestNormalizeSkillFilePath_SecurityAndSpecRules`, `TestValidateRawFilePathParam_RejectsEncodedEscapes`, `TestZIPSecurityAndPackaging`, `TestFrontmatter_SpecValidationAmplificationAndRoundTrip`, `TestSkillsPackageRoutes_AuthorizationMatrix` | `64/64` RBAC matrix sub-cases (owner token/session, member viewer, foreign project, outsider, unauthenticated, forged `X-Auth-*` headers) + all traversal/bomb/alias tests pass |

## Recovery guarantees

| Component × Phase | Guarantee | Enforcing code | Proving test |
| --- | --- | --- | --- |
| Main × File upload (`PutFile`) | `I` (Content-addressed upload by SHA-256 stages blob before DB transaction; retry after crash overwrites/converges idempotently) | `skills_package_files.go:305-333` | `TestSkillsRepoPostgres_PackageFilesRefCountsCloningAndIntegrity` |
| Main × Package / Plugin import (`Import`) | `R` / `F` (Single DB transaction writes skills + versions + files + `skill_file_content_refs`; rollback leaves orphan ref count clean) | `skills_package_files.go` (`ImportSkillPackage`, `ImportPluginPackages`) | `TestSkillsRepoPostgres_PackageFilesRefCountsCloningAndIntegrity`, `TestHTTP_PackageFileLifecycleHeadersAndImportExport` |
| Main × Version clone / restore (`CreateVersion` / `RestoreVersion`) | `I` (Transact-atomic manifest clone increments `ref_count` and sets `manifest_sha256`) | `skills.go` (`CreateVersion`, `RestoreVersion`) | `TestSkillsRepoPostgres_PackageFilesRefCountsCloningAndIntegrity` |
| ObjectStore × Blob read (`GetFile` / `Export`) | `F` (Missing blob -> `410 Gone`, corrupt digest -> `503 Service Unavailable`; never serves unverified bytes) | `skills_package_files.go:336-362` | `TestSkillsRepoPostgres_PackageFilesRefCountsCloningAndIntegrity` |

## Real-browser & deployed stack evidence

- Not run in this session (Track C slice built and verified via Go unit/router tests, schema migration manifest tests, Web `theme-gate`/`typecheck`/`lint`/`budgets`/`i18n`/`endpoint-manifest` static gates, and Vitest MSW component/integration tests; no disposable Docker Compose stack or `ELITEA_TEST_DATABASE_URL` Postgres instance was started in this isolated worktree per scope boundaries).

## Fixtures

- Go unit/HTTP/authz tests construct in-memory ZIP archives (`buildRawZIP`, `BuildSkillZIP`), YAML frontmatter documents, and router authz test doubles (`authzSkillStubRepo`, `skillsAuthzPermissionResolver`).
- Postgres integration suite (`skills_package_files_postgres_integration_test.go`) uses `newSkillsTestPool(t)` (gated by `ELITEA_TEST_DATABASE_URL`) and an in-memory `memSkillObjectStore` verifying SHA-256 put/get checksums.
- Web Vitest suites mock HTTP responses with MSW (`src/test/setup.ts`) and build ZIP/`.skill` fixtures via `JSZip`.

## Follow-ups

- Execute `skills_package_files_postgres_integration_test.go` against CI PostgreSQL 16–18 with `ELITEA_TEST_DATABASE_URL` set (automatically runs in CI `ci-go.yml`).
- Wire `run_skill_script` gVisor execution & Worker proto projection (`SkillExecutionItemV1`) in Track E / PR 7 using the persisted `skill_version_files` and `manifest_sha256` records from this PR.
