/**
 * The Audit Trail export (ADR-0058 E5.17, #2419): the rows of the page's
 * current filters as a CSV or JSON file. `exportAuditTrail` comes from orval;
 * this module maps the page's filters onto its parameters and saves the file.
 * The server writes its own audit row before it sends anything, and answers
 * 503 when it cannot, so a refused export rejects here. A file holding fewer
 * rows than the server announced (`X-Audit-Export-Rows`) is never saved: the
 * download rejects instead of handing over a short file that looks whole.
 */
import { parseObjectId, wireId } from '@elitea/client-core/ids';
import { exportAuditTrail } from '@/shared/api/generated/admin/admin';
import type { ExportAuditTrailParams } from '@/shared/api/generated/model';
import { filenameFromContentDisposition, triggerBlobDownload } from '@/shared/lib/download';

import type { AuditQueryFilters, AuditViewMode } from './adminAuditApi';

export type AuditExportFormat = 'csv' | 'json';

/** The table's sort, which a cut export follows (spans view only). */
export interface AuditExportSort {
  readonly field: string;
  readonly direction: 'asc' | 'desc';
}

/** What the server says about the saved file. */
export interface AuditExportResult {
  readonly rows: number;
  readonly total: number;
  /** True when the filters matched more rows than one export holds. */
  readonly truncated: boolean;
}

function optionalInteger(value: string | undefined): number | undefined {
  if (!value) return undefined;
  const parsed = Number(value);
  return Number.isInteger(parsed) ? parsed : undefined;
}

/**
 * The table's sort as the export's. The trace view sorts traces, not spans:
 * its columns are not the export's, which keeps the server's default (newest
 * first) there.
 */
function sortParams(view: AuditViewMode, sort: AuditExportSort | undefined): Partial<ExportAuditTrailParams> {
  return sort && view === 'spans' ? { sort_by: sort.field, sort_order: sort.direction } : {};
}

/** The duration band of a clicked heatmap cell; 0 is a real lower bound. */
function durationParams(filters: AuditQueryFilters): Partial<ExportAuditTrailParams> {
  return {
    ...(filters.durationMin === undefined ? {} : { duration_min: filters.durationMin }),
    ...(filters.durationMax === undefined ? {} : { duration_max: filters.durationMax }),
  };
}

/** The page's filters as the export's query, the same set the reads send. */
function auditExportParams(
  filters: AuditQueryFilters,
  format: AuditExportFormat,
  view: AuditViewMode,
  sort: AuditExportSort | undefined,
): ExportAuditTrailParams {
  const params: ExportAuditTrailParams = { format, view, ...sortParams(view, sort) };
  if (filters.search) params.search = filters.search;
  if (filters.tab) params.tab = filters.tab;
  if (filters.eventTypes) params.event_type = filters.eventTypes;
  if (filters.onlyErrors) params.is_error = 'true';
  const userId = optionalInteger(filters.userId);
  if (userId !== undefined) params.user_id = userId;
  const projectId = parseObjectId(filters.projectId?.trim());
  if (projectId !== null) params.project_id = wireId(projectId);
  if (filters.via) params.via = filters.via;
  if (filters.traceId) params.trace_id = filters.traceId;
  if (filters.dateFrom) params.date_from = filters.dateFrom;
  if (filters.dateTo) params.date_to = filters.dateTo;
  return { ...params, ...durationParams(filters) };
}

/** The number of CSV records after the header, newlines in quoted cells kept. */
function csvRecordCount(text: string): number {
  let records = 0;
  let quoted = false;
  let empty = true;
  for (const char of text) {
    if (char === '"') quoted = !quoted;
    if (char === '\n' && !quoted) {
      if (!empty) records += 1;
      empty = true;
    } else if (char !== '\r') {
      empty = false;
    }
  }
  if (!empty) records += 1;
  return Math.max(records - 1, 0);
}

function headerNumber(headers: Headers | undefined, name: string): number | undefined {
  const value = headers?.get(name);
  if (value === null || value === undefined) return undefined;
  const parsed = Number(value);
  return Number.isInteger(parsed) ? parsed : undefined;
}

interface ExportResponse {
  readonly data: unknown;
  readonly headers?: Headers;
}

/** The file's text; rejects an answer that is not a file of `format`. */
function exportFileBody(format: AuditExportFormat, data: unknown): string {
  const body = format === 'csv' ? data : JSON.stringify(data);
  if (typeof body !== 'string' || (format === 'json' && !Array.isArray(data))) {
    throw new Error('audit export: the server answered with no file');
  }
  return body;
}

/** The announced row count; rejects a file that holds a different number. */
function verifiedRows(response: ExportResponse, body: string): number {
  const rows = headerNumber(response.headers, 'x-audit-export-rows');
  const held = Array.isArray(response.data) ? response.data.length : csvRecordCount(body);
  if (rows === undefined || held !== rows) {
    throw new Error(`audit export: the file holds ${held} rows, the server announced ${rows ?? 'none'}`);
  }
  return rows;
}

/**
 * Downloads the filtered rows under the server's filename and answers what
 * the server said about them. Rejects when the server refuses (eliteaFetch
 * throws on a non-2xx), answers with no body, or the file holds a different
 * number of rows than it announced.
 */
export async function downloadAuditTrailExport(
  filters: AuditQueryFilters,
  format: AuditExportFormat,
  view: AuditViewMode,
  sort?: AuditExportSort,
): Promise<AuditExportResult> {
  const response = (await exportAuditTrail(auditExportParams(filters, format, view, sort))) as ExportResponse;
  const body = exportFileBody(format, response.data);
  const rows = verifiedRows(response, body);
  const filename = filenameFromContentDisposition(
    response.headers?.get('content-disposition') ?? null,
    `audit-trail.${format}`,
  );
  const type = format === 'csv' ? 'text/csv;charset=utf-8' : 'application/json';
  triggerBlobDownload(new Blob([body], { type }), filename);
  return {
    rows,
    total: headerNumber(response.headers, 'x-audit-export-total') ?? rows,
    truncated: response.headers?.get('x-audit-export-truncated') === 'true',
  };
}
