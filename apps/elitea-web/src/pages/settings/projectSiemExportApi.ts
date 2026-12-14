/**
 * Data layer of Settings › General › SIEM export (ADR-0058 section 6, E4.13b
 * issue 2664) over the GENERATED fetchers of E4.13a (issue 2400); this module
 * peels the transport envelope (`eliteaFetch` resolves the envelope, not the
 * body).
 *
 *   GET    /projects/{id}/audit_export/settings          whether the platform allows project sinks, the ceilings
 *   GET    /projects/{id}/audit_export/sinks             the project's sinks
 *   POST   /projects/{id}/audit_export/sinks             create
 *   PUT    /projects/{id}/audit_export/sinks/{sink_id}   change
 *   DELETE /projects/{id}/audit_export/sinks/{sink_id}   delete
 *   POST   /projects/{id}/audit_export/sinks/{sink_id}/test  Send test event
 *
 * Every route needs `models.project_settings.edit` in the project. The
 * caller passes `enabled`, so nothing is sent without the permission, and the
 * list is not read while the platform does not allow project sinks.
 */
import {
  useMutation,
  useQuery,
  useQueryClient,
  type UseMutationResult,
  type UseQueryResult,
} from '@tanstack/react-query';

import type {
  AuditExportSinkTestResult,
  ProjectAuditExportSettings,
  ProjectAuditExportSink,
  ProjectAuditExportSinkCreate,
  ProjectAuditExportSinkUpdate,
} from '@/shared/api/generated/model';
import {
  createProjectAuditExportSink,
  deleteProjectAuditExportSink,
  getGetProjectAuditExportSettingsQueryKey,
  getListProjectAuditExportSinksQueryKey,
  getProjectAuditExportSettings,
  listProjectAuditExportSinks,
  testProjectAuditExportSink,
  updateProjectAuditExportSink,
} from '@/shared/api/generated/settings/settings';
import { unwrapBody } from '@/shared/api/unwrap';

export type { AuditExportSinkTestResult, ProjectAuditExportSettings, ProjectAuditExportSink };

/** `GET /projects/{id}/audit_export/settings`; sent only when `enabled`. */
export function useProjectSinkSettings(
  projectId: string,
  enabled: boolean,
): UseQueryResult<ProjectAuditExportSettings, Error> {
  return useQuery({
    queryKey: getGetProjectAuditExportSettingsQueryKey(projectId),
    enabled,
    queryFn: async ({ signal }) =>
      unwrapBody(
        await getProjectAuditExportSettings(encodeURIComponent(projectId), { signal }),
      ) as ProjectAuditExportSettings,
  });
}

/** `GET /projects/{id}/audit_export/sinks`; sent only when `enabled`. */
export function useProjectSinks(
  projectId: string,
  enabled: boolean,
): UseQueryResult<readonly ProjectAuditExportSink[], Error> {
  return useQuery({
    queryKey: getListProjectAuditExportSinksQueryKey(projectId),
    enabled,
    queryFn: async ({ signal }): Promise<readonly ProjectAuditExportSink[]> => {
      const body = unwrapBody(await listProjectAuditExportSinks(encodeURIComponent(projectId), { signal })) as
        { sinks?: unknown } | undefined;
      // A body without the list is a failed read, never "no sink".
      if (!Array.isArray(body?.sinks)) throw new Error('audit_export/sinks: the answer holds no sinks list');
      return body.sinks as ProjectAuditExportSink[];
    },
  });
}

function useRefresh(projectId: string): () => Promise<void> {
  const queryClient = useQueryClient();
  return () => queryClient.invalidateQueries({ queryKey: getListProjectAuditExportSinksQueryKey(projectId) });
}

export interface ProjectSinkSave {
  readonly id: string | undefined;
  readonly body: Record<string, unknown>;
}

/** `POST` or `PUT /projects/{id}/audit_export/sinks[/{sink_id}]`. */
export function useSaveProjectSink(
  projectId: string,
): UseMutationResult<ProjectAuditExportSink, Error, ProjectSinkSave> {
  const refresh = useRefresh(projectId);
  const project = encodeURIComponent(projectId);
  return useMutation({
    mutationFn: async ({ id, body }: ProjectSinkSave) =>
      unwrapBody(
        id === undefined
          ? await createProjectAuditExportSink(project, body as unknown as ProjectAuditExportSinkCreate)
          : await updateProjectAuditExportSink(
              project,
              encodeURIComponent(id),
              body as unknown as ProjectAuditExportSinkUpdate,
            ),
      ) as ProjectAuditExportSink,
    onSuccess: refresh,
  });
}

/** `DELETE /projects/{id}/audit_export/sinks/{sink_id}`. */
export function useDeleteProjectSink(projectId: string): UseMutationResult<void, Error, string> {
  const refresh = useRefresh(projectId);
  return useMutation({
    mutationFn: async (id: string) => {
      await deleteProjectAuditExportSink(encodeURIComponent(projectId), encodeURIComponent(id));
    },
    onSuccess: refresh,
  });
}

/** `POST /projects/{id}/audit_export/sinks/{sink_id}/test`: the receiver's answer. */
export function useTestProjectSink(projectId: string): UseMutationResult<AuditExportSinkTestResult, Error, string> {
  return useMutation({
    mutationFn: async (id: string) =>
      unwrapBody(
        await testProjectAuditExportSink(encodeURIComponent(projectId), encodeURIComponent(id)),
      ) as AuditExportSinkTestResult,
  });
}
