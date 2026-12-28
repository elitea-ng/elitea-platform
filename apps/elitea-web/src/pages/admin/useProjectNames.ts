/**
 * Project names for the pages that only hold project ids (Security signals,
 * Service Descriptors, App and project requests, Providers and models).
 *
 * One call to the admin project list (the biggest page the server allows), no
 * request per row, no new API. A user who may not list projects gets an error
 * from it, which is swallowed here: every lookup then answers `undefined` and
 * the page falls back to the short id.
 */
import { useAdminProjects } from './api/adminProjectsApi';

const NAMES_PAGE_SIZE = 100;

export type ProjectNameLookup = (projectId: string | null | undefined) => string | undefined;

/** `enabled: false` for the project views, which read no admin route at all. */
export function useProjectNames(enabled = true): ProjectNameLookup {
  const { data } = useAdminProjects({ limit: NAMES_PAGE_SIZE, offset: 0 }, { enabled });
  const names = new Map<string, string>((data?.rows ?? []).map((row) => [row.id, row.name]));
  return (projectId) => (projectId === null || projectId === undefined ? undefined : names.get(projectId));
}
