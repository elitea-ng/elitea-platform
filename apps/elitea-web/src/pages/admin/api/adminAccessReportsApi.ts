/**
 * The access reports of the Access page (ADR-0059 R4.3 and R4.5, issues 2549
 * and 2551):
 *
 *  - the access review export (`GET /console/entitlements/access_review`): the
 *    role holders, the grant history of a period, the tokens with
 *    administration access and the elevations of a period, saved as a file;
 *  - the custom roles that still hold a legacy permission
 *    (`GET /console/access/legacy_permissions`) and the early replacement
 *    (`POST /console/access/legacy_permissions/{role}/replace`), a critical
 *    matrix edit that sends the reason of the dangerous-action dialog.
 */
import { useMutation, useQueryClient, type UseMutationResult } from '@tanstack/react-query';

import {
  getExportAccessReviewUrl,
  getGetAccessPostureQueryKey,
  getListLegacyPermissionRolesQueryKey,
  replaceLegacyPermissions,
} from '@/shared/api/generated/admin/admin';
import type { ExportAccessReviewParams, LegacyPermissionReplaced } from '@/shared/api/generated/model';
import { downloadFromApi } from '@/shared/lib/download';

import { reasonHeaders, type AdminReason } from '../adminDangerousAction';
import { adminApiBaseUrl } from '../adminUiConfig';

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

/**
 * Downloads the export and saves the bytes as the server sent them, under the
 * server's filename: the JSON is streamed by the server and is never parsed
 * or re-serialised here, so the file is the one the audit row counted.
 * Rejects when the server refuses or the request fails, so the caller can say
 * so.
 */
export async function downloadAccessReview(request: AccessReviewDownload): Promise<void> {
  const result = await downloadFromApi({
    baseUrl: adminApiBaseUrl(),
    path: getExportAccessReviewUrl(exportParams(request)),
    fallbackName: request.format === 'csv' ? `access-review-${request.set ?? 'set'}.csv` : 'access-review.json',
  });
  if (!result.ok) throw new Error(`access review export failed: ${result.error.kind}`);
}

/** The query of a download. A date in `to` is the last day, included: the server reads it so. */
function exportParams(request: AccessReviewDownload): ExportAccessReviewParams {
  return {
    format: request.format,
    ...(request.format === 'csv' && request.set !== undefined ? { sets: request.set } : {}),
    ...(request.fromDay === '' ? {} : { from: request.fromDay }),
    ...(request.toDay === '' ? {} : { to: request.toDay }),
  };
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
        reasonHeaders('POST /api/v2/console/access/legacy_permissions/{role}/replace', reason),
      );
      return response.data as LegacyPermissionReplaced;
    },
    // Settled, not only on success: a 409 (the role changed) or a 404 (it is
    // gone) means the list on screen is stale, and its retry would fail again.
    onSettled: () =>
      Promise.all([
        queryClient.invalidateQueries({ queryKey: getListLegacyPermissionRolesQueryKey() }),
        queryClient.invalidateQueries({ queryKey: getGetAccessPostureQueryKey() }),
      ]),
  });
}
