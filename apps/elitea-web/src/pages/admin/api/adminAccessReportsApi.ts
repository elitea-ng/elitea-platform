/**
 * The access reports of the Access page (ADR-0059 R4.3 and R4.5, issues 2549
 * and 2551):
 *
 *  - the access review export (`GET /admin/entitlements/access_review`): the
 *    role holders, the grant history of a period, the tokens with
 *    administration access and the elevations of a period, saved as a file;
 *  - the custom roles that still hold a legacy permission
 *    (`GET /admin/access/legacy_permissions`) and the early replacement
 *    (`POST /admin/access/legacy_permissions/{role}/replace`), a critical
 *    matrix edit that sends the reason of the dangerous-action dialog.
 */
import { useMutation, useQueryClient, type UseMutationResult } from '@tanstack/react-query';

import {
  exportAccessReview,
  getGetAccessPostureQueryKey,
  getListLegacyPermissionRolesQueryKey,
  replaceLegacyPermissions,
} from '@/shared/api/generated/admin/admin';
import type { ExportAccessReviewParams, LegacyPermissionReplaced } from '@/shared/api/generated/model';
import { filenameFromContentDisposition, triggerBlobDownload } from '@/shared/lib/download';

import { reasonHeaders, type AdminReason } from '../adminDangerousAction';

/** The sets of the export, in the server's order. */
export const ACCESS_REVIEW_SETS = ['role_holders', 'role_history', 'tokens', 'elevations'] as const;
export type AccessReviewSet = (typeof ACCESS_REVIEW_SETS)[number];

/** What one download asks for: every set as JSON, or one set as CSV. */
export interface AccessReviewDownload {
  readonly format: 'json' | 'csv';
  /** The set of a CSV download. */
  readonly set?: AccessReviewSet;
  /** The first day of the period (YYYY-MM-DD), or empty for an open start. */
  readonly fromDay: string;
  /** The last day of the period, included (YYYY-MM-DD), or empty for an open end. */
  readonly toDay: string;
}

/** The day after `day` (YYYY-MM-DD): the server's `to` is the first instant after the period. */
export function dayAfter(day: string): string {
  const next = new Date(`${day}T00:00:00Z`);
  next.setUTCDate(next.getUTCDate() + 1);
  return next.toISOString().slice(0, 10);
}

/**
 * Downloads the export under the server's filename. Rejects when the server
 * refuses (eliteaFetch throws on a non-2xx) or answers with no body, so the
 * caller can say so.
 */
export async function downloadAccessReview(request: AccessReviewDownload): Promise<void> {
  const response = (await exportAccessReview(exportParams(request))) as {
    readonly data: unknown;
    readonly headers?: Headers;
  };
  const file = request.format === 'csv' ? csvFile(response.data, request.set) : jsonFile(response.data);
  const filename = filenameFromContentDisposition(response.headers?.get('content-disposition') ?? null, file.name);
  triggerBlobDownload(file.blob, filename);
}

/** The query of a download. */
function exportParams(request: AccessReviewDownload): ExportAccessReviewParams {
  return {
    format: request.format,
    ...(request.format === 'csv' && request.set !== undefined ? { sets: request.set } : {}),
    ...(request.fromDay === '' ? {} : { from: request.fromDay }),
    ...(request.toDay === '' ? {} : { to: dayAfter(request.toDay) }),
  };
}

function csvFile(data: unknown, set: AccessReviewSet | undefined): { readonly blob: Blob; readonly name: string } {
  if (typeof data !== 'string') throw new Error('access review export: the server answered with no CSV');
  return { blob: new Blob([data], { type: 'text/csv;charset=utf-8' }), name: `access-review-${set ?? 'set'}.csv` };
}

function jsonFile(data: unknown): { readonly blob: Blob; readonly name: string } {
  if (typeof data !== 'object' || data === null) throw new Error('access review export: the server answered with no JSON');
  return { blob: new Blob([JSON.stringify(data, null, 2)], { type: 'application/json' }), name: 'access-review.json' };
}

/** The early replacement of one role's legacy permissions, with the dialog's reason. */
export function useReplaceLegacyPermissions(): UseMutationResult<
  LegacyPermissionReplaced,
  Error,
  { readonly role: string; readonly reason: AdminReason }
> {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async ({ role, reason }) => {
      const response = await replaceLegacyPermissions(
        encodeURIComponent(role),
        reasonHeaders('POST /api/v2/admin/access/legacy_permissions/{role}/replace', reason),
      );
      return response.data as LegacyPermissionReplaced;
    },
    onSuccess: () =>
      Promise.all([
        queryClient.invalidateQueries({ queryKey: getListLegacyPermissionRolesQueryKey() }),
        queryClient.invalidateQueries({ queryKey: getGetAccessPostureQueryKey() }),
      ]),
  });
}
