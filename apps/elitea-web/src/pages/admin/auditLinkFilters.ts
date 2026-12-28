/**
 * The Audit Trail filters a link may carry (ADR-0058 E5.4a, issue 2406): the
 * signal drawer links to the trail filtered by a trace id, or by a project
 * and a time window. `./useAdminAuditTrailPage` seeds its first state from
 * them.
 */
import { isAuditViaFilter, type AuditViaFilter } from './auditVia';
import { parseObjectId } from '@elitea/client-core/ids';

/**
 * The filters a link may carry (`?trace_id=&project_id=&date_from=&date_to=&via=`;
 * the signal drawer of ADR-0058 E5.4a writes them). Read once, when the page
 * mounts: a plain URL read, as `useAdminAppRequestsPage` does, since the
 * admin routes declare no search schema. A malformed value is ignored.
 */
export interface AuditLinkFilters {
  readonly traceId: string | null;
  readonly projectId: string;
  readonly dateFrom: Date | null;
  readonly dateTo: Date | null;
  /** The agent filter, '' for none. */
  readonly via: AuditViaFilter | '';
}

function linkDate(raw: string | null): Date | null {
  if (raw === null) return null;
  const at = new Date(raw);
  return Number.isNaN(at.getTime()) ? null : at;
}

export function auditLinkFilters(search: string): AuditLinkFilters {
  const params = new URLSearchParams(search);
  const trace = params.get('trace_id') ?? '';
  const via = params.get('via') ?? '';
  const project = params.get('project_id') ?? '';
  const dateFrom = linkDate(params.get('date_from'));
  const dateTo = linkDate(params.get('date_to'));
  const window = dateFrom !== null && dateTo !== null && dateTo > dateFrom;
  return {
    traceId: /^[0-9a-f]{1,64}$/i.test(trace) ? trace : null,
    projectId: parseObjectId(project) ?? '',
    dateFrom: window ? dateFrom : null,
    dateTo: window ? dateTo : null,
    via: isAuditViaFilter(via) ? via : '',
  };
}

export function currentLinkFilters(): AuditLinkFilters {
  return auditLinkFilters(typeof window === 'undefined' ? '' : window.location.search);
}
