/**
 * Client for the admin AUDIT TRAIL surface: unit A14 (issue #200), moved onto
 * the contract by ADR-0058 E10.5b (issue 2708).
 *
 * Four reads, zero writes. That is the whole surface: the audit trail is a
 * record of what happened, and nothing in the product edits it.
 *
 * ## Generated, not hand-typed
 *
 * The four reads are operations of `v2.yaml` (E10.5a, contract 1.74):
 * `listAuditSpans`, `listAuditTraces`, `getAuditSpanHeatmap` and
 * `getAuditTraceHeatmap`. The hooks, the parameter types and the row types all
 * come from `@/shared/api/generated`; what is left here is the mapping from the
 * page's filter state to the wire parameters, the query keys and the heatmap's
 * view model. The unit tests mock the same operations from the contract's own
 * examples (`admin.msw.ts`), so a field the server stops sending fails the
 * build and the tests, rather than rendering as a blank cell.
 */
import type { UseQueryResult } from '@tanstack/react-query';

import {
  getGetAuditSpanHeatmapQueryKey,
  getGetAuditTraceHeatmapQueryKey,
  getListAuditSpansQueryKey,
  getListAuditTracesQueryKey,
  useGetAuditSpanHeatmap,
  useGetAuditTraceHeatmap,
  useGetUserActivitySummary,
  useListAuditSpans,
  useListAuditTraces,
} from '@/shared/api/generated/admin/admin';
import type {
  AuditHeatmap as AuditHeatmapBody,
  AuditSpan,
  AuditTrace,
  GetAuditSpanHeatmapParams,
  ListAuditSpansParams,
  UserActivityDay,
  UserActivitySummary,
} from '@/shared/api/generated/model';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import { unwrapBody, unwrapListPage } from '@/shared/api/unwrap';

import auditEventTypes from '../auditEventTypes.json';
import { viewerTimeZone } from '../auditTimeZone';

/**
 * The event-type vocabulary of `centry.audit_events` and the tab each type is
 * shown on (ADR-0058 E10.2). The JSON is the server's `audit.EventTypes`
 * (`services/elitea-main/internal/audit/event_types.go`); a Go test fails when
 * the two disagree.
 */
type AuditTabName = 'user' | 'system';

interface AuditEventTypeEntry {
  readonly event_type: string;
  readonly tab: AuditTabName;
}

export const AUDIT_EVENT_TYPES: readonly AuditEventTypeEntry[] = (
  auditEventTypes as { eventTypes: AuditEventTypeEntry[] }
).eventTypes;

/** The types the type dropdown offers on `tab`. */
export function eventTypesOfTab(tab: AuditTabName): readonly string[] {
  return AUDIT_EVENT_TYPES.filter((entry) => entry.tab === tab).map((entry) => entry.event_type);
}

/** `traces` groups spans by `trace_id`; `spans` lists them individually. */
export type AuditViewMode = 'traces' | 'spans';

/**
 * One row of `listAuditSpans`: one `audit_events` row. `user_email` is the
 * account's current email, resolved when read, null for a deleted account
 * (rendered "Deleted user (ID: n)").
 */
export type AuditSpanRow = AuditSpan;

/** One row of `listAuditTraces`: one trace, with the user of its first span. */
export type AuditTraceRow = AuditTrace;

/** A heatmap cell. `y === null` means "no events", which is not the same as 0. */
interface AuditHeatmapPoint {
  /** Bucket start, in epoch SECONDS. Formatted into local time by the client. */
  readonly x: number;
  readonly y: number | null;
}

/** One duration band's row of cells. `id` is the band label, e.g. `"1-10s"`. */
interface AuditHeatmapSeries {
  readonly id: string;
  readonly data: readonly AuditHeatmapPoint[];
}

interface AuditHeatmapMetadata {
  readonly interval_seconds: number;
  readonly interval_label: string;
  readonly bucket_count: number;
  readonly range_seconds: number;
  /** The span heatmap reports `total_events`, the trace heatmap `total_traces`. */
  readonly total: number;
}

export interface AuditHeatmap {
  readonly series: readonly AuditHeatmapSeries[];
  readonly metadata: AuditHeatmapMetadata | null;
}

/**
 * The filter set, shared by all four endpoints because the server accepts the
 * same one on all four, and because the chart and the table below it must be
 * drawn over the SAME query. A heatmap filtered differently from its table is a
 * lie about the same data.
 */
export interface AuditQueryFilters {
  readonly search?: string | undefined;
  /**
   * The Audit Trail tab. The server resolves it: the system tab is the system
   * types, the user tab EVERY other type, so a type the vocabulary does not
   * name (a legacy `llm` row) still shows rather than on no tab.
   */
  readonly tab?: AuditTabName | undefined;
  /** One chosen type (comma-joined server-side), narrowing within the tab. */
  readonly eventTypes?: string | undefined;
  readonly onlyErrors?: boolean | undefined;
  readonly userId?: string | undefined;
  readonly projectId?: string | undefined;
  readonly traceId?: string | undefined;
  readonly dateFrom?: string | undefined;
  readonly dateTo?: string | undefined;
  readonly durationMin?: number | undefined;
  readonly durationMax?: number | undefined;
  /**
   * Cache-buster for the Refresh button. Part of the query KEY and deliberately
   * never put on the wire: react-query would otherwise serve the cached answer
   * for an unchanged filter set, and a refresh control that re-renders the rows
   * it already had is a control that does nothing.
   */
  readonly refreshToken?: number | undefined;
}

interface AuditListParams extends AuditQueryFilters {
  readonly limit: number;
  readonly offset: number;
  readonly sortBy: string;
  readonly sortOrder: 'asc' | 'desc';
  /**
   * The span list's keyset cursor (ADR-0058 E11.6b): the `next_cursor` of the
   * page before. Only `listAuditSpans` sorted by time accepts one.
   */
  readonly cursor?: string | undefined;
}

interface AuditPage<TRow> {
  readonly rows: TRow[];
  readonly total: number;
}

/**
 * A span page: the span list counts at most 10 000 rows (`totalCapped` when
 * more match) and carries the cursor of the next page when sorted by time.
 */
export interface AuditSpanPageView extends AuditPage<AuditSpanRow> {
  readonly totalCapped: boolean;
  readonly nextCursor: string | null;
}

/**
 * The id filters are typed text fields. The server ignores a value that is not
 * an integer (`optionalInt` in audit_query.go), so a value that is not one is
 * left off the wire here too: the same answer, without a malformed parameter.
 */
function wireId(raw: string | undefined): number | undefined {
  if (raw === undefined || raw.trim() === '') return undefined;
  const value = Number(raw);
  return Number.isSafeInteger(value) ? value : undefined;
}

/** The filter set as the operations' query parameters; unset keys stay off the wire. */
function wireFilters(filters: AuditQueryFilters): GetAuditSpanHeatmapParams {
  const wire: GetAuditSpanHeatmapParams = {
    search: filters.search || undefined,
    tab: filters.tab,
    event_type: filters.eventTypes || undefined,
    // Only ever sent as `true`: the server reads it as "errors only", so sending
    // `false` would have to mean "successes only", which it does not.
    is_error: filters.onlyErrors ? 'true' : undefined,
    user_id: wireId(filters.userId),
    project_id: wireId(filters.projectId),
    trace_id: filters.traceId || undefined,
    date_from: filters.dateFrom || undefined,
    date_to: filters.dateTo || undefined,
    duration_min: filters.durationMin,
    duration_max: filters.durationMax,
  };
  return Object.fromEntries(Object.entries(wire).filter(([, value]) => value !== undefined));
}

function wireListParams(params: AuditListParams): ListAuditSpansParams {
  return {
    limit: params.limit,
    offset: params.offset,
    ...(params.cursor ? { cursor: params.cursor } : {}),
    sort_by: params.sortBy,
    sort_order: params.sortOrder,
    ...wireFilters(params),
  };
}

/** The span page with its capped count and next cursor. */
function readSpanPage(response: unknown): AuditSpanPageView {
  const page = unwrapListPage<AuditSpanRow>(response, 'listAuditSpans');
  const body = unwrapBody(response);
  const record = typeof body === 'object' && body !== null ? (body as Record<string, unknown>) : {};
  return {
    ...page,
    totalCapped: record['total_capped'] === true,
    nextCursor: typeof record['next_cursor'] === 'string' ? record['next_cursor'] : null,
  };
}

/** The generated key, plus the refresh token that never goes on the wire. */
function withRefresh<TKey extends readonly unknown[]>(key: TKey, filters: AuditQueryFilters) {
  return [...key, { refreshToken: filters.refreshToken ?? 0 }] as const;
}

/** `listAuditSpans`: one page of individual spans. */
export function useAuditSpans(
  params: AuditListParams,
  options: { enabled?: boolean } = {},
): UseQueryResult<AuditSpanPageView, unknown> {
  const wire = wireListParams(params);
  return useListAuditSpans(wire, {
    query: {
      queryKey: withRefresh(getListAuditSpansQueryKey(wire), params),
      enabled: options.enabled ?? true,
      select: readSpanPage,
    },
  });
}

/** `listAuditTraces`: one page of traces. */
export function useAuditTraces(
  params: AuditListParams,
  options: { enabled?: boolean } = {},
): UseQueryResult<AuditPage<AuditTraceRow>, unknown> {
  const wire = wireListParams(params);
  return useListAuditTraces(wire, {
    query: {
      queryKey: withRefresh(getListAuditTracesQueryKey(wire), params),
      enabled: options.enabled ?? true,
      select: (response) => unwrapListPage<AuditTraceRow>(response, 'listAuditTraces'),
    },
  });
}

/**
 * The heatmap body carries a `data` array AND a sibling `metadata` the rows do
 * not describe, so the transport peel comes from `unwrapBody` rather than a
 * hand-rolled `resp.data` descent.
 *
 * A missing or malformed `metadata` degrades to `null`, which renders as a
 * chart with no caption, never as a wrong bucket width. `interval_seconds` is
 * what turns a clicked cell back into a time RANGE, so a guessed value would
 * drill down into the wrong window.
 */
function readHeatmap(response: unknown, totalKey: 'total_events' | 'total_traces'): AuditHeatmap {
  const body = unwrapBody(response) as Partial<AuditHeatmapBody> | null | undefined;
  if (typeof body !== 'object' || body === null) return { series: [], metadata: null };
  return {
    series: Array.isArray(body.data) ? body.data : [],
    metadata: readHeatmapMetadata(body.metadata, totalKey),
  };
}

function readHeatmapMetadata(
  metadata: unknown,
  totalKey: 'total_events' | 'total_traces',
): AuditHeatmapMetadata | null {
  if (typeof metadata !== 'object' || metadata === null) return null;
  const record = metadata as Record<string, unknown>;
  const intervalSeconds = record['interval_seconds'];
  // Without a usable bucket width there is no honest drill-down, so the whole
  // caption is dropped rather than defaulted to a plausible-looking number.
  if (typeof intervalSeconds !== 'number' || intervalSeconds <= 0) return null;
  return {
    interval_seconds: intervalSeconds,
    interval_label: typeof record['interval_label'] === 'string' ? record['interval_label'] : '',
    bucket_count: typeof record['bucket_count'] === 'number' ? record['bucket_count'] : 0,
    range_seconds: typeof record['range_seconds'] === 'number' ? record['range_seconds'] : 0,
    total: typeof record[totalKey] === 'number' ? record[totalKey] : 0,
  };
}

/**
 * `getAuditSpanHeatmap` or `getAuditTraceHeatmap`.
 *
 * `mode` selects WHICH operation, because the two count different things: the
 * span heatmap counts events, the trace heatmap counts traces. One trace of
 * five 30ms spans is five cells in one and a single cell in the other, in a
 * different duration band. Both hooks are called (hooks cannot be conditional)
 * and only the one for `mode` is enabled.
 *
 * Both bounds are required by the server (400 otherwise), so the query stays
 * disabled until the page has them.
 */
export function useAuditHeatmap(
  mode: AuditViewMode,
  filters: AuditQueryFilters,
  options: { enabled?: boolean } = {},
): UseQueryResult<AuditHeatmap, unknown> {
  // Day buckets follow the viewer's zone, as their labels do (E10.7).
  const zone = viewerTimeZone();
  const wire = { ...wireFilters(filters), ...(zone ? { tz: zone } : {}) };
  const ready = (options.enabled ?? true) && Boolean(filters.dateFrom) && Boolean(filters.dateTo);
  const spans = useGetAuditSpanHeatmap(wire, {
    query: {
      queryKey: withRefresh(getGetAuditSpanHeatmapQueryKey(wire), filters),
      enabled: ready && mode === 'spans',
      select: (response) => readHeatmap(response, 'total_events'),
    },
  });
  const traces = useGetAuditTraceHeatmap(wire, {
    query: {
      queryKey: withRefresh(getGetAuditTraceHeatmapQueryKey(wire), filters),
      enabled: ready && mode === 'traces',
      select: (response) => readHeatmap(response, 'total_traces'),
    },
  });
  return mode === 'traces' ? traces : spans;
}

/** The widest window `getUserActivitySummary` answers; a wider one is a 400. */
const USER_ACTIVITY_SUMMARY_MAX_MS = 90 * 24 * 60 * 60 * 1000;
const DAY_MS = 24 * 60 * 60 * 1000;
/** The read scans the request log; a drawer reopened within this reuses it. */
const USER_ACTIVITY_SUMMARY_STALE_MS = 5 * 60 * 1000;

export interface UserActivitySummaryResult {
  readonly days: readonly UserActivityDay[];
  /** The window is wider than the summary answers: nothing was asked. */
  readonly tooWide: boolean;
  /** The account no longer exists (404 `audit.activity_user_not_found`). */
  readonly accountGone: boolean;
  /** This deployment has no request log (501 `audit.activity_source_absent`). */
  readonly unavailable: boolean;
  readonly isFetching: boolean;
  readonly isError: boolean;
}

/**
 * The window widened to whole UTC days, the unit the server counts in, so no
 * entry covers part of a day. Clamped to the cap from its end: a 90-day local
 * range can touch 92 UTC days.
 */
function utcDayWindow(dateFrom: Date, dateTo: Date): { readonly from: Date; readonly to: Date } {
  const to = Math.ceil(dateTo.getTime() / DAY_MS) * DAY_MS;
  const from = Math.max(Math.floor(dateFrom.getTime() / DAY_MS) * DAY_MS, to - USER_ACTIVITY_SUMMARY_MAX_MS);
  return { from: new Date(from), to: new Date(to) };
}

function failedWith(error: unknown, status: number): boolean {
  return error instanceof EliteaApiError && error.failure.kind === 'http' && error.failure.status === status;
}

/** 404 (no account) and 501 (no request log) are answers, not faults to retry. */
function isFinal(error: unknown): boolean {
  return failedWith(error, 404) || failedWith(error, 501);
}

/**
 * `getUserActivitySummary`: one person's model calls and the runs that called
 * a model, per UTC day, across projects (ADR-0058 E10.4b), over the whole UTC
 * days that hold the drawer's window. A window wider than the server answers
 * is not sent; the strip says so.
 */
export function useUserActivitySummary(userId: number, dateFrom: Date, dateTo: Date): UserActivitySummaryResult {
  const tooWide = dateTo.getTime() - dateFrom.getTime() > USER_ACTIVITY_SUMMARY_MAX_MS;
  const window = utcDayWindow(dateFrom, dateTo);
  const query = useGetUserActivitySummary(
    { user_id: userId, date_from: window.from.toISOString(), date_to: window.to.toISOString() },
    {
      query: {
        enabled: !tooWide,
        staleTime: USER_ACTIVITY_SUMMARY_STALE_MS,
        retry: (failures, error) => !isFinal(error) && failures < 2,
        select: (response) => (unwrapBody(response) as Partial<UserActivitySummary> | undefined)?.days ?? [],
      },
    },
  );
  return {
    days: query.data ?? [],
    tooWide,
    accountGone: failedWith(query.error, 404),
    unavailable: failedWith(query.error, 501),
    isFetching: query.isFetching,
    isError: query.isError,
  };
}
