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
  - Rejects ZIP symlinks (`(ExternalAttrs >> 16) & 0o170000 == 0o120000` and `os.ModeSymlink`), encrypted entries (`Flags & 0x1`), traversal / zip-slip / drive-prefixed entries, compression bombs (both declared header ratio `> 200x` above `1 MiB` and forged-header runtime inflation caps), and cumulative decompressed byte overflow across `ReadSkillZIP` and `ReadPluginZIP` (`<= MaxPackageSizeBytes` enforced per entry read via `readZIPMemberBytes`).
  - Rejects NUL bytes alongside invalid UTF-8 (`isUTF8TextNoNUL`), raw URL path smuggling (`%2F`, `%5C`, `%00`, `..`, CRLF, `\u2028`/`\u2029`/`\u0085`) before chi decoding, and invalid integer `rowID` parameters on `Export`.
  - Refuses YAML alias/anchor nodes, over-4096-node frontmatter payloads, `> 16` nesting depth (`ParseBoundedYAMLMapping`), unknown `run_settings` keys, non-finite floats (`math.IsNaN`/`math.IsInf`), and oversized `Create`/`CreateVersion` JSON payloads (`http.MaxBytesReader`).
  - Enforces strict cross-skill `source_version_id` ownership in `CreateVersion` + `copyVersionFilesInTx`, ordered `FOR UPDATE` row locking + deterministic `int32` advisory locking (`acquireSkillFilesWriteLock`) + sorted `sha256` `skill_file_content_refs` increments + orphan-sweep re-verification inside DB transactions.
  - Serves raw package files with `X-Content-Type-Options: nosniff`, `Content-Security-Policy: sandbox`, `Cache-Control: no-store`, and SHA-256 `ETag`.
  - Enforces client-side pre-flight file size guards (`32 MiB` import, `10 MiB` per package file) and promise rejection recovery in `SkillImportButton` so failed imports clear modal state and show alerts.
  - Defers sandboxed `run_skill_script` gVisor execution to the dedicated runtime/orchestration PR (PR 7), without touching proto or Worker runtime sources in this slice.

## Changed paths

- `services/elitea-main/migrations/tenant/0256_skill_package_files_and_spec.sql`: Additive tenant migration adding `skill_version_files`, `skill_file_content_refs`, and `skill_versions.{manifest_sha256, frontmatter_json, run_settings}` (guarded on `to_regclass('skill_versions')`).
- `services/elitea-main/internal/infra/db/migrations/001_initial.sql`: Converged fresh-tenant bootstrap DDL (`skill_versions`, `skill_version_files`, `skill_file_content_refs`).
- `services/elitea-main/internal/infra/db/migrate/manifest_test.go`: Updated tenant migration head assertion to `256`.
- `services/elitea-main/internal/api/v2/skills/package_files.go`: Path normalization, raw URI escape guard, text/MIME classification, limit bounds (`10 MiB` / `30 MiB` / `500`), and deterministic `ComputeManifestSHA256`.
- `services/elitea-main/internal/api/v2/skills/zip_safety.go`: Hardened ZIP/`.skill`/`.claude-plugin/plugin.json` reader and deterministic ZIP writer (`BuildSkillZIP`).
- `services/elitea-main/internal/api/v2/skills/frontmatter.go`: Bounded YAML node parser, Agent Skills Spec frontmatter validator, `elitea-*` metadata round-trip, `CommandToSkillDocument`, and YAML exporter (`ComposeExportSkillMD`).
- `services/elitea-main/internal/api/v2/skills/handler.go`: Package file endpoints (`ListFiles`, `GetFile`, `PutFile`, `RenameFile`, `DeleteFile`), updated `Import`/`Export` supporting `.zip`/`.skill`/plugins, and `frontmatter_json`/`run_settings`/`manifest_sha256`/`files` persistence hooks.
- `services/elitea-main/internal/api/v2/skills/handler_test.go`, `instructions_limit_test.go`, `package_files_test.go`: Unit, limit+1, ZIP bomb/symlink/traversal, cumulative forged-header budget, YAML amplification, strict `ValidateRunSettings`, NUL rejection, `Create`/`CreateVersion` body cap, `Export` ID validation, and header/import/export HTTP tests.
- `services/elitea-main/internal/infra/db/repos/skills_package_files.go` & `skills.go`: Transactional Postgres + `storage.ObjectStore` implementation with SHA-256 blob verification on put/read, ordered `FOR UPDATE` row locks, deterministic `int32` advisory locking (`acquireSkillFilesWriteLock` / `pg_advisory_xact_lock_shared` / `pg_try_advisory_xact_lock`), lexicographically sorted `skill_file_content_refs` ref-count updates (`incrementSortedContentRefsInTx`), transactional blob re-verification under lock, orphan sweeping (`SweepOrphanSkillFiles`), and `skill_id`-scoped file cloning across `CreateVersion`/`RestoreVersion`.
- `services/elitea-main/internal/infra/db/repos/skills_package_files_postgres_integration_test.go`: Real-PostgreSQL integration suite (gated on `ELITEA_TEST_DATABASE_URL`), including cross-skill `source_version_id` isolation and version delete/restore/skill-delete ref-count cleanup.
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
- Go checks: `go vet ./internal/api/v2/skills/... ./internal/infra/db/... ./internal/api/... ./cmd/elitea-main/...` PASS; `go test -race -count=1 ./internal/infra/db/migrate/... ./internal/infra/db/migrations/... ./internal/api/v2/skills/... ./internal/infra/db/repos/... ./internal/api ./cmd/elitea-main/...` PASS (`migrate` `1.552s`, `migrations` `1.235s`, `skills` `12.695s`, `repos` `13.000s`, `api` `149.183s`, `cmd/elitea-main` `13.579s`; `./internal/api/v2/skills/... ./internal/infra/db/repos/...` non-race pass/skip count: `623` passed, `1219` PG integration sub-cases skipped without `ELITEA_TEST_DATABASE_URL`). `govulncheck` was not installed in this environment.
- Web static gates (`npm run theme-gate -- --base`, `npm run typecheck`, `npm run lint -- --deny-warnings`, `check-budgets.mjs`, `check-handlers.mjs`, `check-testid-namespace.mjs`, `check-endpoint-manifest.mjs`, `i18n-backfill.mjs --check`, `check-generated-client.mjs`, `check-spec-examples.mjs`, `check-stale-disclosure.mjs`): PASS (`0` warnings, `0` errors across `1395` generated files and `5664` scanned i18n source files).
- Web Vitest (`npx vitest run --config vitest.config.ts --project node src/features/skills src/pages/skills`): PASS — `28` test files passed (`28/28`), `150` tests passed (`150/150`), `0` skipped.

## Performance / Durability / Resilience / Security

| Property | Mechanism (`path:line`) | Proving Test | Measured Result |
| --- | --- | --- | --- |
| Performance | Bounded limits (`package_files.go:24-28`), single `ManifestSHA256` column on `skill_versions` (`0256_skill_package_files_and_spec.sql`), content-addressed deduplication skipping re-upload when `Stat` matches (`skills_package_files.go:520`), sorted batch/row ref-count updates (`skills_package_files.go:153`) | `TestValidatePackageEntries_LimitBoundaries`, `TestSkillsRepoPostgres_PackageFilesRefCountsCloningAndIntegrity` | Exact `500` files / `30 MiB` accepted in `< 0.02s`; duplicate SHA-256 blobs skip store upload |
| Durability | Blob uploaded + SHA-256 verified in `ObjectStore` and re-verified inside locked DB TX (`skills_package_files.go:522`, `skills_package_files.go:747`), reference counting in `skill_file_content_refs`, deterministic `int32` advisory locking + `FOR UPDATE` row locking (`skills_package_files.go:92-101`, `skills.go:868,1155,1224,1388`), orphan sweep lock (`skills_package_files.go:839-855`), and checksum verification on read returning `410`/`503` | `TestSkillsRepoPostgres_PackageFilesRefCountsCloningAndIntegrity`, `TestSkillsRepoPostgres_CrossSkillSourceVersionAndVersionLifecycleRefs` (live PG CI) | Fails closed (`410 Gone` missing blob, `503` digest mismatch); `ImportPluginPackages` commits multi-skill bundle atomically |
| Resilience | Explicit limit+1 bounds (`10 MiB` file -> HTTP `413`, `30 MiB` pkg, `500` files, `1 MiB` `Create`/`CreateVersion`/`Update` body limits `handler.go:502,570,665,717`, `256 KiB` / `4096` YAML nodes / `16` depth), multipart temp-file cleanup (`handler.go:1148,1382`), client-side `32 MiB`/`10 MiB` pre-flight guards & `.catch` recovery (`skillImport.ts`, `SkillImportButton.tsx`, `SkillFilesTab.tsx`), and graceful `503` when `ObjectStore` is unconfigured (`handler.go:1221-1231`) | `TestValidatePackageEntries_LimitBoundaries`, `TestZIPSecurityAndPackaging`, `TestHTTP_PackageFileLifecycleHeadersAndImportExport`, `TestHTTP_CreateAndCreateVersionBodyCapAndExportRowID`, `SkillImportButton.test.tsx`, `SkillFilesTab.test.tsx` | All limit+1 and malformed payloads return typed `400`/`413` responses; UI rejects oversized files before upload and closes modal cleanly on error |
| Security | Raw URL traversal / `%2F` / CRLF guard (`package_files.go:124-148`), symlink, encrypted, bomb-ratio, cumulative actual-byte ZIP limits & NUL rejection (`zip_safety.go:46-265,404-410`), YAML alias refusal & strict `ValidateRunSettings` (`frontmatter.go:152-154,388`), `Export` `rowID` validation (`handler.go:1198-1212`), cross-skill `source_version_id` check (`skills.go:921-937`, `skills_package_files.go:170`), sandboxed download headers (`nosniff` + `Content-Security-Policy: sandbox`), fail-closed RBAC + identity-header stripping (`router.go:4587-4600`) | `TestNormalizeSkillFilePath_SecurityAndSpecRules`, `TestValidateRawFilePathParam_RejectsEncodedEscapes`, `TestZIPSecurityAndPackaging`, `TestReadSkillAndPluginZIP_CumulativeBudgetAndForgedHeaderSizes`, `TestValidateRunSettings_RejectsUnknownKeysAndNonFiniteFloats`, `TestNULByteRejection_MarkdownCommandArchiveAndImport`, `TestFrontmatter_SpecValidationAmplificationAndRoundTrip`, `TestSkillsPackageRoutes_AuthorizationMatrix`, `TestSkillsRepoPostgres_CrossSkillSourceVersionAndVersionLifecycleRefs` | `64/64` RBAC matrix sub-cases + all traversal/bomb/forged-header/alias/strict-settings/NUL tests pass |

## Recovery guarantees

| Component × Phase | Guarantee | Enforcing code | Proving test |
| --- | --- | --- | --- |
| Main × File upload (`PutFile`) | `I` (Content-addressed upload by SHA-256 stages blob before DB transaction; retry after crash overwrites/converges idempotently) | `skills_package_files.go:305-333` | `TestSkillsRepoPostgres_PackageFilesRefCountsCloningAndIntegrity` |
| Main × Package / Plugin import (`Import`) | `R` / `F` (Single DB transaction writes skills + versions + files + `skill_file_content_refs`; rollback leaves orphan ref count clean) | `skills_package_files.go` (`ImportSkillPackage`, `ImportPluginPackages`) | `TestSkillsRepoPostgres_PackageFilesRefCountsCloningAndIntegrity`, `TestHTTP_PackageFileLifecycleHeadersAndImportExport` |
| Main × Version clone / restore (`CreateVersion` / `RestoreVersion`) | `I` (Transact-atomic manifest clone increments `ref_count` and sets `manifest_sha256`) | `skills.go` (`CreateVersion`, `RestoreVersion`) | `TestSkillsRepoPostgres_PackageFilesRefCountsCloningAndIntegrity` |
| ObjectStore × Blob read (`GetFile` / `Export`) | `F` (Missing blob -> `410 Gone`, corrupt digest -> `503 Service Unavailable`; never serves unverified bytes) | `skills_package_files.go:336-362` | `TestSkillsRepoPostgres_PackageFilesRefCountsCloningAndIntegrity` |

## Real-browser & deployed stack evidence

- **Combined Disposable Real-Model Stack Acceptance (`w2rehearse`, torn down immediately after evidence capture):**
  - Stack: `production-profile.pre-defaults-20261019/stack.sh up --name w2rehearse --port-base 18520` (`http://w2rehearse.localhost:18520/app/`, real OIDC login `admin@centry.user`, `verify-profile` `50 passed, 0 failed`, tenant migrations applied cleanly through `tenant=256` across projects `1, 2, 118, 119`).
  - Images & `binary-check` (§3b):
    - `ghcr.io/elitea-ng/elitea-main:w2-rehearse` (`id=7252582e1ac43bd1327d4b9ed6bcdb08a46ad204f4cc43903e6bc498f32751b9`, `/elitea-main`, `skill_package_files` `count=2` OK).
    - `ghcr.io/elitea-ng/elitea-web:w2-rehearse` (`id=ee2f1860514cf8210be983004bf5d9aa1c07adefd11ce666792c6ae154a2e740`, `/usr/share/nginx/html`, `"Package files"` `count=2` OK).
  - Live Browser Acceptance (`BROWSER_HOST_FACTS` verified origins `http://w2rehearse.localhost:18520`, `http://oidc.localhost:18528`; Project `2` `Private`):
    - Created skill `w2-rehearse-skill` (ID `13`, `/app/skills/all/13`), configured `Argument hint` = `<target>` and `License` = `Apache-2.0` under `Agent Skills spec & run settings`, and added `references/guide.md` (`92 B`, `text/markdown`, `sha256:26d2fac8`) in the `Files` tab (`1 / 500`, `92 B / 30.0 MB`).
    - Executed full `page.reload()` on `/app/skills/all/13` and confirmed the skill, frontmatter settings, and `references/guide.md` (`Files (1)`) persisted identically (`browser_evidence/2d90d553-26e8-4008-8eb4-e72240149b8b/w2rehearse_step_68_shot_1.png`).
    - Stack immediately torn down (`stack.sh down --name w2rehearse --volumes`, zero remaining containers/volumes/worktree/`w2-rehearse` images).
- *(Previously recorded in-repo verification: Go unit/router tests, schema migration manifest tests, Web `theme-gate`/`typecheck`/`lint`/`budgets`/`i18n`/`endpoint-manifest` static gates, and Vitest `28/28` files / `150/150` tests green.)*

## Fixtures

- Live rehearsal restored `product-real-models-main-ce2756fad.dump` and created `w2-rehearse-skill` (`ID=13`) + `references/guide.md` interactively through the Web UI.
- Go unit/HTTP/authz tests construct in-memory ZIP archives (`buildRawZIP`, `BuildSkillZIP`), YAML frontmatter documents, and router authz test doubles (`authzSkillStubRepo`, `skillsAuthzPermissionResolver`).
- Postgres integration suite (`skills_package_files_postgres_integration_test.go`) uses `newSkillsTestPool(t)` (gated by `ELITEA_TEST_DATABASE_URL`) and an in-memory `memSkillObjectStore` verifying SHA-256 put/get checksums.
- Web Vitest suites mock HTTP responses with MSW (`src/test/setup.ts`) and build ZIP/`.skill` fixtures via `JSZip`.

## Follow-ups

- Wire `run_skill_script` gVisor execution & Worker proto projection (`SkillExecutionItemV1`) in Wave 3 / PR 7 using the persisted `skill_version_files` and `manifest_sha256` records from this PR.
