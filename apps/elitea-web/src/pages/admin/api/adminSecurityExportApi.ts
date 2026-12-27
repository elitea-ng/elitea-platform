/**
 * Data layer of Console > Security signals > Export (ADR-0058 section 6 and
 * decision 9, E5.10, issue 2412). Every call goes through the GENERATED
 * fetchers; this module peels the transport envelope (`eliteaFetch`
 * resolves the envelope, not the body).
 *
 *   GET  /console/audit_export/sinks                              the sinks (E4.3b)
 *   POST /console/audit_export/sinks/{sink_id}/test               Send test event (E4.3b)
 *   POST /console/audit_export/sinks/{sink_id}/dead_letters/redrive  the re-drive (E4.16)
 *
 * All three are gated on `security.export.manage` by the server. The list
 * also holds the projects' own sinks (E4.13a); this tab shows the operator
 * and administrator sinks only (`exportTabSinks`).
 */
import { useMutation, useQuery, useQueryClient, type UseMutationResult, type UseQueryResult } from '@tanstack/react-query';

import {
  getListAuditExportSinksQueryKey,
  listAuditExportSinks,
  redriveAuditExportSinkDeadLetters,
  testAuditExportSink,
} from '@/shared/api/generated/admin/admin';
import type {
  AuditExportSink,
  AuditExportSinkRedriveResult,
  AuditExportSinkTestResult,
} from '@/shared/api/generated/model';
import { unwrapBody } from '@/shared/api/unwrap';

import { exportTabSinks } from '../securityExportModel';

export type { AuditExportSink, AuditExportSinkRedriveResult, AuditExportSinkTestResult };

/** `GET /console/audit_export/sinks`: the operator and administrator sinks, in the server's order. */
export function useExportSinks(): UseQueryResult<readonly AuditExportSink[], Error> {
  return useQuery({
    queryKey: getListAuditExportSinksQueryKey(),
    queryFn: async ({ signal }): Promise<readonly AuditExportSink[]> => {
      const body = unwrapBody(await listAuditExportSinks({ signal })) as { sinks?: unknown } | undefined;
      // A body without the list is a failed read, never "no sink is configured".
      if (!Array.isArray(body?.sinks)) throw new Error('admin/audit_export/sinks: the answer holds no sinks list');
      return exportTabSinks(body.sinks as AuditExportSink[]);
    },
  });
}

/** `POST /console/audit_export/sinks/{sink_id}/test`: the receiver's answer. */
export function useTestExportSink(): UseMutationResult<AuditExportSinkTestResult, Error, string> {
  return useMutation({
    mutationFn: async (sinkId: string): Promise<AuditExportSinkTestResult> =>
      unwrapBody(await testAuditExportSink(encodeURIComponent(sinkId))) as AuditExportSinkTestResult,
  });
}

/** `POST /console/audit_export/sinks/{sink_id}/dead_letters/redrive` over every dead letter; the list is read again. */
export function useRedriveExportSink(): UseMutationResult<AuditExportSinkRedriveResult, Error, string> {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (sinkId: string): Promise<AuditExportSinkRedriveResult> =>
      unwrapBody(await redriveAuditExportSinkDeadLetters(encodeURIComponent(sinkId))) as AuditExportSinkRedriveResult,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: getListAuditExportSinksQueryKey() }),
  });
}
