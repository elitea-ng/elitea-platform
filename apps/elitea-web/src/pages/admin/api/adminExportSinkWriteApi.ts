/**
 * The writes of Console > Security signals > Export (ADR-0058 section 6,
 * E4.17 issue 2666) over the GENERATED fetchers of E4.3b (issue 2662); this
 * module peels the transport envelope (`eliteaFetch` resolves the envelope,
 * not the body).
 *
 *   GET    /console/audit_export/settings                  the operator switch, default mode, bound
 *   POST   /console/audit_export/sinks                     create
 *   PUT    /console/audit_export/sinks/{sink_id}           change
 *   DELETE /console/audit_export/sinks/{sink_id}           delete
 *   POST   /console/audit_export/sinks/{sink_id}/backfill  backfill
 *
 * Every route is gated on `security.export.manage`. No answer holds a secret
 * value: the record names the secrets that are set. A write re-reads the list.
 */
import {
  useMutation,
  useQuery,
  useQueryClient,
  type UseMutationResult,
  type UseQueryResult,
} from '@tanstack/react-query';

import {
  backfillAuditExportSink,
  createAuditExportSink,
  deleteAuditExportSink,
  getAuditExportSinkSettings,
  getGetAuditExportSinkSettingsQueryKey,
  getListAuditExportSinksQueryKey,
  updateAuditExportSink,
} from '@/shared/api/generated/admin/admin';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import type {
  AuditExportSink,
  AuditExportSinkBackfill,
  AuditExportSinkBackfillResult,
  AuditExportSinkCreate,
  AuditExportSinkSettings,
  AuditExportSinkUpdate,
} from '@/shared/api/generated/model';
import { serverErrorOf } from '@/shared/api/serverErrorMessage';
import { unwrapBody } from '@/shared/api/unwrap';

export type { AuditExportSinkSettings };

/** `GET /console/audit_export/settings`. */
export function useExportSinkSettings(enabled: boolean): UseQueryResult<AuditExportSinkSettings, Error> {
  return useQuery({
    queryKey: getGetAuditExportSinkSettingsQueryKey(),
    enabled,
    queryFn: async ({ signal }) => unwrapBody(await getAuditExportSinkSettings({ signal })) as AuditExportSinkSettings,
  });
}

function useRefreshSinks(): () => Promise<void> {
  const queryClient = useQueryClient();
  return () => queryClient.invalidateQueries({ queryKey: getListAuditExportSinksQueryKey() });
}

/** What the dialog saves: an id when editing. */
export interface ExportSinkSave {
  readonly id: string | undefined;
  readonly body: Record<string, unknown>;
}

/** `POST` or `PUT /console/audit_export/sinks[/{sink_id}]`. */
export function useSaveExportSink(): UseMutationResult<AuditExportSink, Error, ExportSinkSave> {
  const refresh = useRefreshSinks();
  return useMutation({
    mutationFn: async ({ id, body }: ExportSinkSave) =>
      unwrapBody(
        id === undefined
          ? await createAuditExportSink(body as unknown as AuditExportSinkCreate)
          : await updateAuditExportSink(encodeURIComponent(id), body as unknown as AuditExportSinkUpdate),
      ) as AuditExportSink,
    onSuccess: refresh,
  });
}

/** `DELETE /console/audit_export/sinks/{sink_id}`. */
export function useDeleteExportSink(): UseMutationResult<void, Error, string> {
  const refresh = useRefreshSinks();
  return useMutation({
    mutationFn: async (id: string) => {
      await deleteAuditExportSink(encodeURIComponent(id));
    },
    onSuccess: refresh,
  });
}

/** What the backfill dialog sends. */
export interface ExportSinkBackfill {
  readonly id: string;
  readonly body: AuditExportSinkBackfill;
}

/** `POST /console/audit_export/sinks/{sink_id}/backfill`. */
export function useBackfillExportSink(): UseMutationResult<AuditExportSinkBackfillResult, Error, ExportSinkBackfill> {
  const refresh = useRefreshSinks();
  return useMutation({
    mutationFn: async ({ id, body }: ExportSinkBackfill) =>
      unwrapBody(await backfillAuditExportSink(encodeURIComponent(id), body)) as AuditExportSinkBackfillResult,
    onSuccess: refresh,
  });
}

/** A route refusal: the stable `code` (v2.yaml `AuditExportSinkError`) and the server's sentence. */
export interface SinkRefusal {
  readonly code: string | undefined;
  readonly sentence: string | undefined;
}

export function sinkRefusalOf(error: unknown): SinkRefusal {
  if (!(error instanceof EliteaApiError) || error.failure.kind !== 'http')
    return { code: undefined, sentence: undefined };
  const body = error.failure.body;
  const code = typeof body === 'object' && body !== null ? (body as { code?: unknown }).code : undefined;
  return { code: typeof code === 'string' && code !== '' ? code : undefined, sentence: serverErrorOf(error) };
}
