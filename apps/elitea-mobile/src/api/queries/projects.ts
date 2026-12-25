import { useQuery } from '@tanstack/react-query';

import { sessionApiClient, type ApiClient } from '@/api/client';
import { unwrap } from '@/api/errors';
import { queryKeys } from '@/api/queries/keys';
import { isObjectId, type ObjectId } from '@/api/ids';

/**
 * The caller's projects (`listProjects`). The contract mounts the list at
 * `/projects/project/default/{public_project_id}`. The server reads the segment only as the subject of
 * the `check_public_role` filter, which the app does not send, so the list takes any GUID there:
 * the all-zero one, because the app does not know the public project before it has the list.
 */
export const PROJECT_LIST_SEGMENT = '00000000-0000-0000-0000-000000000000';

export interface Project {
  id: ObjectId;
  name: string;
  suspended: boolean;
}

export async function fetchProjects(
  client: ApiClient = sessionApiClient(),
  signal?: AbortSignal,
): Promise<Project[]> {
  const rows = await unwrap(
    client.GET('/projects/project/default/{public_project_id}', {
      params: { path: { public_project_id: PROJECT_LIST_SEGMENT } },
      signal,
    }),
  );
  if (!Array.isArray(rows)) return [];
  return rows
    .filter((p) => isObjectId(p.id))
    .map((p) => ({ id: p.id, name: typeof p.name === 'string' ? p.name : 'Project', suspended: p.suspended === true }));
}

/** Projects the user can switch to: the suspended ones are hidden. */
export function selectableProjects(projects: readonly Project[]): Project[] {
  return projects.filter((p) => !p.suspended);
}

/**
 * The project to use: `selectedId` when it is in the list and not suspended,
 * else the caller's personal project (the one a client opens by default,
 * contract 1.2) when known and usable, else the first non-suspended project,
 * else null.
 */
export function resolveProjectSelection(
  projects: readonly Project[],
  selectedId: ObjectId | null,
  personalProjectId: ObjectId | null = null,
): ObjectId | null {
  const selectable = selectableProjects(projects);
  if (selectedId !== null && selectable.some((p) => p.id === selectedId)) return selectedId;
  if (personalProjectId !== null && selectable.some((p) => p.id === personalProjectId)) return personalProjectId;
  return selectable[0]?.id ?? null;
}

export interface ProjectGroups {
  /** The caller's personal project, when it is in the list and usable. */
  personal: Project | null;
  /** Every other usable project (team projects), in the server's order. */
  team: Project[];
}

/**
 * Splits the switcher's projects into the personal one and the team ones.
 * The personal project is named by "who am I" (`personal_project_id`); until
 * that is known every project is listed as a team project.
 */
export function groupProjects(projects: readonly Project[], personalProjectId: ObjectId | null): ProjectGroups {
  const selectable = selectableProjects(projects);
  const personal = personalProjectId === null ? null : (selectable.find((p) => p.id === personalProjectId) ?? null);
  return { personal, team: selectable.filter((p) => p !== personal) };
}

export function useProjects() {
  return useQuery({
    queryKey: queryKeys.projects(),
    queryFn: ({ signal }) => fetchProjects(sessionApiClient(), signal),
    staleTime: 5 * 60_000,
  });
}
