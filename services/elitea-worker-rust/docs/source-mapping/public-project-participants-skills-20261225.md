# Public Project Participants & Skills RBAC Alignment (Web)

Date: 2026-12-25

## Summary

Two `apps/elitea-web` fixes aligned with ADR-0068 (GUID object identifiers) and backend RBAC enforcement:

1. **Participant details fetch on the Public project (Issue A)**
   - Extracted `getPublicApplicationLatestQueryOptions` from `apps/elitea-web/src/shared/api/publicApplicationLatest.ts` for `GET /elitea_core/public_application/prompt_lib/{applicationID}` with per-segment `encodeURIComponent`, reused by `usePublicApplicationLatest`.
   - Fixed `apps/elitea-web/src/features/chat-participants/lib/hooks/useFetchParticipantDetails.ts`:
     - Removed stale extra `undefined` positional arguments so `{ query: options }` / `{ query: { staleTime: 0 } }` reach `getGetApplicationQueryOptions`, `getGetApplicationVersionDetailQueryOptions`, and `getGetPublicApplicationQueryOptions`.
     - `fetchApplicationOrPipeline` reads `getGetApplicationQueryOptions(projectId, id, ...)` first (serving draft and published entities plus full `versions` for non-public projects and Public-project members). It falls back to `getPublicApplicationLatestQueryOptions(id, ...)` only when `sameId(projectId, publicProjectId)` and `error` is an `EliteaApiError` with `failure.kind === 'http'` and `failure.status === 403`. `404` and non-public `403` errors propagate unchanged, and `undefined` is never passed as `versionName`.
     - `fetchVersionDetails` reads `getGetApplicationVersionDetailQueryOptions(projectId, id, versionId, { query: { staleTime: 0 } })` first. On `403` for the Public project it falls back to `getGetPublicApplicationQueryOptions(id, versionName, { query: { staleTime: 0 } })` when `versionName.trim() !== ''`, otherwise `getPublicApplicationLatestQueryOptions(id, { query: { staleTime: 0 } })`, returning `version_details || {}`.
   - Added unit tests in `apps/elitea-web/src/features/chat-participants/lib/hooks/useFetchParticipantDetails.test.tsx`.

2. **Workshop → Skills aligned with RBAC on the Public project (Issue B)**
   - Added `PERMISSIONS.skills.list = 'models.applications.skills.list'` and `PERMISSION_GROUPS.skills = [PERMISSIONS.skills.list]` in `apps/elitea-web/src/shared/lib/permissions.ts`.
   - Removed the unconditional `isSelectedProjectPublic` hide for `skills` (and `VisibleNavSectionsOptions`) from `apps/elitea-web/src/widgets/sidebar/lib/navSections.ts` and dropped the parameter from `SidebarBody.tsx`, `eliteaSections.ts`, `DesktopFrame.tsx`, and `DesktopSidebar.tsx`. `useIsSelectedProjectPublic` remains intact for `useCreateGate.ts`.
   - Removed `SkillsPublicProjectGuard` from `PublicProjectGuards.tsx`, `_shell/skills/$tab.tsx`, `_shell/skills/create.tsx`, and `scripts/build-route-wiring-map.mjs` while keeping `IntegrationProjectGuard` unchanged. Updated comments in `_shell/skills/index.tsx`, `_shell/skills/$tab.$skillId.tsx`, and `-guards/skillsGuard.ts`.
   - Skipped firing project-scoped `useSkills` in `apps/elitea-web/src/pages/skills/Skills.tsx` when `activeTab === 'public'` (`useSkills(onAllTab ? projectId : undefined, query)`) so non-members browsing the public catalog avoid a spurious `403`.
   - Updated unit tests, `apps/elitea-web/e2e/journeys/shell/shell.sidebar-public-project.spec.ts`, and recorded formal waivers for `PERM-058` (`parity/manifest/skills.json`) and `SHELL-010` (`parity/manifest/shell.json`) without altering immutable acceptance lines.

## Ownership Mapping

| Behavior | Owning path | Status |
| --- | --- | --- |
| Public application latest query options (no version segment) | `apps/elitea-web/src/shared/api/publicApplicationLatest.ts` | ported |
| Project-first participant/version read with Public `403`-only fallback | `apps/elitea-web/src/features/chat-participants/lib/hooks/useFetchParticipantDetails.ts` | ported |
| Skills list RBAC nav gating (`models.applications.skills.list`) | `apps/elitea-web/src/shared/lib/permissions.ts`, `apps/elitea-web/src/widgets/sidebar/lib/navSections.ts` | intentional deviation |
| Retirement of `SkillsPublicProjectGuard` (`IntegrationProjectGuard` retained) | `apps/elitea-web/src/routes/-ui/PublicProjectGuards.tsx`, `apps/elitea-web/src/routes/_shell/skills/` | intentional deviation |
| Skip project-scoped skills list query on `/skills/public` | `apps/elitea-web/src/pages/skills/Skills.tsx` | ported |
| Manifest waivers (`PERM-058`, `SHELL-010`) | `apps/elitea-web/parity/manifest/skills.json`, `apps/elitea-web/parity/manifest/shell.json` | intentional deviation |

## Verification Boundaries

- Full browser E2E verification (`shell.sidebar-public-project.spec.ts` and chat participant selection on Public projects) runs via `ci-web-e2e` on the pull request against the live stack.
- Backend `models.applications.skills.list` enforcement and `GET /elitea_core/public_application/prompt_lib/{applicationID}` remain unchanged; this change only aligns client reads, navigation gating, and route wrappers.
