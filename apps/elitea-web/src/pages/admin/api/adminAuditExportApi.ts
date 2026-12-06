/**
 * The Audit Trail export (ADR-0058 E5.17, #2419): the rows of the page's
 * current filters as a CSV or JSON file. `exportAuditTrail` comes from orval;
 * this module maps the page's filters onto its parameters and saves the file.
 * The server writes its own audit row before it sends anything, and answers
 * 503 when it cannot, so a refused export rejects here.
 */
import { exportAuditTrail } from '@/shared/api/generated/admin/admin';
import type { ExportAuditTrailParams } from '@/shared/api/generated/model';
import { filenameFromContentDisposition, triggerBlobDownload } from '@/shared/lib/download';

import type { AuditQueryFilters, AuditViewMode } from './adminAuditApi';

export type AuditExportFormat = 'csv' | 'json';

function optionalInteger(value: string | undefined): number | undefined {
  if (!value) return undefined;
  const parsed = Number(value);
  return Number.isInteger(parsed) ? parsed : undefined;
}

/** The page's filters as the export's query, the same set the reads send. */
export function auditExportParams(
  filters: AuditQueryFilters,
  format: AuditExportFormat,
  view: AuditViewMode,
): ExportAuditTrailParams {
  const params: ExportAuditTrailParams = { format, view };
  if (filters.search) params.search = filters.search;
  if (filters.tab) params.tab = filters.tab;
  if (filters.eventTypes) params.event_type = filters.eventTypes;
  if (filters.onlyErrors) params.is_error = 'true';
  const userId = optionalInteger(filters.userId);
  if (userId !== undefined) params.user_id = userId;
  const projectId = optionalInteger(filters.projectId);
  if (projectId !== undefined) params.project_id = projectId;
  if (filters.traceId) params.trace_id = filters.traceId;
  if (filters.dateFrom) params.date_from = filters.dateFrom;
  if (filters.dateTo) params.date_to = filters.dateTo;
  if (filters.durationMin !== undefined) params.duration_min = filters.durationMin;
  if (filters.durationMax !== undefined) params.duration_max = filters.durationMax;
  return params;
}

/**
 * Downloads the filtered rows under the server's filename. Rejects when the
 * server refuses (eliteaFetch throws on a non-2xx) or answers with no body.
 */
export async function downloadAuditTrailExport(
  filters: AuditQueryFilters,
  format: AuditExportFormat,
  view: AuditViewMode,
): Promise<void> {
  const response = (await exportAuditTrail(auditExportParams(filters, format, view))) as {
    readonly data: unknown;
    readonly headers?: Headers;
  };
  const body = format === 'csv' ? response.data : JSON.stringify(response.data);
  if (typeof body !== 'string' || (format === 'json' && !Array.isArray(response.data))) {
    throw new Error('audit export: the server answered with no file');
  }
  const filename = filenameFromContentDisposition(
    response.headers?.get('content-disposition') ?? null,
    `audit-trail.${format}`,
  );
  const type = format === 'csv' ? 'text/csv;charset=utf-8' : 'application/json';
  triggerBlobDownload(new Blob([body], { type }), filename);
}
