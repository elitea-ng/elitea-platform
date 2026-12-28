/**
 * The calls of project backup and restore (issue 3920), through the generated
 * `projects` client.
 *
 * The generated `useXxx` hooks are query-shaped whatever the verb
 * (`orval.config.ts`), so the reads below wrap the raw functions in
 * `useQuery` and the writes in `useMutation`. `eliteaFetch` resolves the
 * transport envelope, `unwrapBody` takes the body out of it.
 *
 * A passphrase goes in a request body or a multipart part, never in a URL, a
 * query key or a log: no key below contains one.
 */
import { useMutation, useQuery, useQueryClient, type UseMutationResult, type UseQueryResult } from '@tanstack/react-query';

import type {
  CreateProjectBackupRequest,
  ProjectBackupListOutput,
  ProjectBackupOptionsOutput,
  ProjectBackupOutput,
  ProjectRestoreListOutput,
  ProjectRestoreOutput,
  RestorePreviewOutput,
  RestoredRunListOutput,
  RestoredRunOutput,
  StartProjectRestoreRequest,
} from '@/shared/api/generated/model';
import { approveAllAgentMemory } from '@/shared/api/agentMemoryApprove';
import {
  cancelProjectBackup,
  cancelProjectRestore,
  createProjectBackup,
  deleteProjectBackup,
  deleteProjectRestorePreview,
  getDownloadProjectBackupUrl,
  getGetProjectBackupOptionsQueryKey,
  getGetProjectRestoreQueryKey,
  getListProjectBackupsQueryKey,
  getListProjectRestoresQueryKey,
  getListRestoredRunsQueryKey,
  getProjectBackupOptions,
  getProjectRestore,
  listProjectBackups,
  listProjectRestores,
  listRestoredRuns,
  previewProjectBackupRestore,
  previewProjectRestore,
  previewProjectRestoreUpload,
  startProjectRestore,
} from '@/shared/api/generated/projects/projects';
import { unwrapBody } from '@/shared/api/unwrap';
import { getConfig } from '@/shared/config';
import { downloadFromApi, type ApiDownloadResult } from '@/shared/lib/download';

/** How often a running job is asked about, in ms. */
const POLL_MS = 2500;

const NO_PROJECT = '';

const isRunning = (state: string | undefined): boolean => state === 'queued' || state === 'running';

/** What a backup can hold here, and why a part is not offered. */
export function useBackupOptions(projectId: string | undefined, enabled: boolean): UseQueryResult<ProjectBackupOptionsOutput> {
  const id = projectId ?? NO_PROJECT;
  return useQuery({
    queryKey: getGetProjectBackupOptionsQueryKey(id),
    queryFn: async ({ signal }) => unwrapBody(await getProjectBackupOptions(id, { signal })) as ProjectBackupOptionsOutput,
    enabled: enabled && id !== NO_PROJECT,
  });
}

/** The backups the server keeps, newest first. It asks again while one runs. */
export function useBackups(projectId: string | undefined, enabled: boolean): UseQueryResult<ProjectBackupOutput[]> {
  const id = projectId ?? NO_PROJECT;
  return useQuery({
    queryKey: getListProjectBackupsQueryKey(id),
    queryFn: async ({ signal }) => (unwrapBody(await listProjectBackups(id, { signal })) as ProjectBackupListOutput).items,
    enabled: enabled && id !== NO_PROJECT,
    refetchInterval: (query) => (query.state.data?.some((backup) => isRunning(backup.state)) === true ? POLL_MS : false),
  });
}

/** The restores of the project, newest first. It asks again while one runs. */
export function useRestores(projectId: string | undefined, enabled: boolean): UseQueryResult<ProjectRestoreOutput[]> {
  const id = projectId ?? NO_PROJECT;
  return useQuery({
    queryKey: getListProjectRestoresQueryKey(id),
    queryFn: async ({ signal }) => (unwrapBody(await listProjectRestores(id, { signal })) as ProjectRestoreListOutput).items,
    enabled: enabled && id !== NO_PROJECT,
    refetchInterval: (query) => (query.state.data?.some((job) => isRunning(job.state)) === true ? POLL_MS : false),
  });
}

/** The runs that restores brought back into the project, newest first (at most 100). Read-only history. */
export function useRestoredRuns(projectId: string | undefined, enabled: boolean): UseQueryResult<RestoredRunOutput[]> {
  const id = projectId ?? NO_PROJECT;
  return useQuery({
    queryKey: getListRestoredRunsQueryKey(id),
    queryFn: async ({ signal }) => (unwrapBody(await listRestoredRuns(id, { signal })) as RestoredRunListOutput).items,
    enabled: enabled && id !== NO_PROJECT,
  });
}

/** One restore job. It asks again while the job is queued or running. */
export function useRestoreJob(projectId: string | undefined, restoreId: string | undefined): UseQueryResult<ProjectRestoreOutput> {
  const id = projectId ?? NO_PROJECT;
  const job = restoreId ?? NO_PROJECT;
  return useQuery({
    queryKey: getGetProjectRestoreQueryKey(id, job),
    queryFn: async ({ signal }) => unwrapBody(await getProjectRestore(id, job, { signal })) as ProjectRestoreOutput,
    enabled: id !== NO_PROJECT && job !== NO_PROJECT,
    refetchInterval: (query) => (isRunning(query.state.data?.state) ? POLL_MS : false),
  });
}

/** The base of the API as the deployment configured it. */
function apiBaseUrl(): string {
  const config = getConfig();
  return config.status === 'ok' ? config.config.vite_server_url : '/api/v2';
}

export interface BackupActions {
  readonly create: UseMutationResult<ProjectBackupOutput, Error, CreateProjectBackupRequest>;
  readonly cancel: UseMutationResult<unknown, Error, string>;
  readonly remove: UseMutationResult<unknown, Error, string>;
  readonly download: UseMutationResult<ApiDownloadResult, Error, string>;
}

/** The writes on the list of backups; each one refreshes the list when it ends. */
export function useBackupActions(projectId: string): BackupActions {
  const queryClient = useQueryClient();
  const refresh = (): Promise<void> => queryClient.invalidateQueries({ queryKey: getListProjectBackupsQueryKey(projectId) });
  const create = useMutation({
    mutationFn: async (body: CreateProjectBackupRequest) =>
      unwrapBody(await createProjectBackup(projectId, body)) as ProjectBackupOutput,
    onSuccess: refresh,
  });
  const cancel = useMutation({
    mutationFn: (backupId: string) => cancelProjectBackup(projectId, backupId),
    onSuccess: refresh,
  });
  const remove = useMutation({
    mutationFn: (backupId: string) => deleteProjectBackup(projectId, backupId),
    onSuccess: refresh,
  });
  const download = useMutation({
    mutationFn: (backupId: string) =>
      downloadFromApi({
        baseUrl: apiBaseUrl(),
        path: getDownloadProjectBackupUrl(projectId, backupId),
        fallbackName: 'project.elitea-backup',
      }),
  });
  return { create, cancel, remove, download };
}

/** What the person picked to preview: an uploaded file, or an archive the server keeps. */
export type PreviewRequest =
  | { readonly kind: 'file'; readonly file: File; readonly passphrase: string }
  | { readonly kind: 'kept'; readonly backupId: string; readonly passphrase: string }
  /** An upload the server kept after a wrong or missing passphrase: ask again about it, without uploading the file again. */
  | { readonly kind: 'upload'; readonly previewId: string; readonly passphrase: string };

export interface RestoreActions {
  readonly preview: UseMutationResult<RestorePreviewOutput, Error, PreviewRequest>;
  readonly start: UseMutationResult<ProjectRestoreOutput, Error, StartProjectRestoreRequest>;
  readonly cancel: UseMutationResult<unknown, Error, string>;
  /** Deletes an uploaded file that was kept only to read its preview. */
  readonly discardPreview: UseMutationResult<unknown, Error, string>;
}

/** The writes of a restore: preview (writes nothing), start, cancel. */
export function useRestoreActions(projectId: string): RestoreActions {
  const queryClient = useQueryClient();
  const preview = useMutation({
    mutationFn: async (request: PreviewRequest) => {
      const passphrase = request.passphrase === '' ? undefined : request.passphrase;
      const body = passphrase === undefined ? {} : { passphrase };
      switch (request.kind) {
        case 'file':
          return unwrapBody(await previewProjectRestore(projectId, { ...body, file: request.file })) as RestorePreviewOutput;
        case 'upload':
          return unwrapBody(await previewProjectRestoreUpload(projectId, request.previewId, body)) as RestorePreviewOutput;
        case 'kept':
          return unwrapBody(await previewProjectBackupRestore(projectId, request.backupId, body)) as RestorePreviewOutput;
      }
    },
  });
  const start = useMutation({
    mutationFn: async (body: StartProjectRestoreRequest) => unwrapBody(await startProjectRestore(projectId, body)) as ProjectRestoreOutput,
    onSuccess: (job) => {
      queryClient.setQueryData(getGetProjectRestoreQueryKey(projectId, job.id), job);
      return queryClient.invalidateQueries({ queryKey: getListProjectRestoresQueryKey(projectId) });
    },
  });
  const cancel = useMutation({
    mutationFn: (restoreId: string) => cancelProjectRestore(projectId, restoreId),
    onSuccess: async (_result, restoreId) => {
      await queryClient.invalidateQueries({ queryKey: getGetProjectRestoreQueryKey(projectId, restoreId) });
      await queryClient.invalidateQueries({ queryKey: getListProjectRestoresQueryKey(projectId) });
    },
  });
  const discardPreview = useMutation({ mutationFn: (previewId: string) => deleteProjectRestorePreview(projectId, previewId) });
  return { preview, start, cancel, discardPreview };
}

/** One restored agent whose memory still waits for approval, as the read of a restore lists it. */
export type PendingMemoryAgent = NonNullable<ProjectRestoreOutput['pending_memory_agents']>[number];

/**
 * "Approve all" for the memory one restore wrote: only the agents the server
 * names in `pending_memory_agents` of the restore are asked, each with the
 * restore's id. The restore is read again afterwards, so the counts and the
 * list of agents are the live ones.
 */
export function useApproveRestoredMemory(
  projectId: string,
  readProjectId: string,
  restoreId: string,
): UseMutationResult<number, Error, readonly PendingMemoryAgent[]> {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (agents) => {
      let approved = 0;
      for (const agent of agents) {
        approved += await approveAllAgentMemory(projectId, agent.id, restoreId);
      }
      return approved;
    },
    onSettled: () => client.invalidateQueries({ queryKey: getGetProjectRestoreQueryKey(readProjectId, restoreId) }),
  });
}
