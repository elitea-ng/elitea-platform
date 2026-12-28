/**
 * REST client for the admin LLM Proxy section's **Logs** tab —
 * `GET /api/v2/console/gateway/logs`.
 *
 * ## The question the Usage tab cannot answer
 *
 * Usage reads `gateway.llm_usage_events`, which is written from the billing
 * delta — and a billing delta rides only a BILLED request. A call refused by a
 * budget, rejected by a policy, addressed to a model that does not resolve, or
 * failed upstream is absent from it. So Usage can say what a deployment spent
 * and can never say what failed.
 *
 * This reads `gateway.llm_request_logs`: one row per request the gateway
 * served, whatever happened to it.
 *
 * ## There is no payload here, and there cannot be
 *
 * No prompt, no completion, no upstream error text — the table has no column
 * any of them could reach. A prompt carries whatever a user pasted into it, and
 * provider errors quote the offending fragment of the request back. The failure
 * field is a CODE the gateway assigns from its own taxonomy.
 *
 * That is worth stating in the UI rather than leaving an operator to discover
 * it: someone who opens a log expecting to read a request needs to know the
 * answer is "reproduce it", not "look harder".
 *
 * ## Paging is by limit and offset
 *
 * As on every other admin list, so an operator can go back a page and sees how
 * many requests match. The listing is newest-first and the table grows at the
 * top, so rows shift down while requests arrive and a row can show on two
 * pages. The route keeps its `cursor` for an API client that needs a stable
 * walk back through time.
 *
 * Not generated: `orval` builds from `v2.yaml`, which does not describe the
 * admin-panel routes.
 */
import { useQuery, type UseQueryResult } from '@tanstack/react-query';

import { eliteaFetch } from '@/shared/api/generated/mutator';
import { unwrapBody } from '@/shared/api/unwrap';

import type { UsageWindow } from './usageWindow';
import { keepWhilePaging } from './keepWhilePaging';
import type { ProjectId } from '@elitea/client-core/ids';

const LOGS_URL = '/console/gateway/logs';

export interface LlmRequestLogRow {
  /** A string because the id is a BIGSERIAL. */
  readonly id: string;
  readonly occurred_at: string;
  readonly project_id: ProjectId | null;
  readonly user_id: string | null;
  /** The chi route pattern, never a raw URL. */
  readonly route: string;
  readonly method: string;
  readonly status: number;
  readonly duration_ms: number;
  readonly provider: string;
  readonly model: string;
  readonly streaming: boolean;
  /** The gateway's own classification. Empty on success. */
  readonly error_code: string;
  readonly prompt_tokens: number;
  readonly completion_tokens: number;
  /** The label the client gave its session, for example one Pi session. The
   * client chose it: it groups calls, it proves nothing. Empty when none. */
  readonly client_session?: string;
}

export interface LlmLogSummary {
  readonly requests: number;
  readonly failed: number;
  /** Median and p95 rather than a mean: a mean over a mix of streamed and
   * buffered responses is dominated by the streams and describes neither. */
  readonly median_ms: number;
  readonly p95_ms: number;
}

export interface LlmLogPage {
  readonly items: readonly LlmRequestLogRow[];
  readonly window: UsageWindow;
  readonly summary: LlmLogSummary;
  /** How many days of log survive the gateway's prune. */
  readonly retention_days: number;
  /** How many requests match in the window. Absent when the summary, which counts them, failed. */
  readonly total?: number;
  /** Why the whole page could not be read. */
  readonly error?: string;
  /** Why the window summary could not be computed, when the page could. */
  readonly summary_error?: string;
}

export interface LlmLogFilters {
  readonly window: UsageWindow;
  /** Empty means every project. */
  readonly projectID: string;
  /** Empty means every model. */
  readonly model: string;
  readonly failedOnly: boolean;
}

const EMPTY_SUMMARY: LlmLogSummary = { requests: 0, failed: 0, median_ms: 0, p95_ms: 0 };

const logKeys = {
  page: (filters: LlmLogFilters, page: { readonly limit: number; readonly offset: number }) =>
    ['admin', 'llmProxy', 'logs', filters.window, filters.projectID, filters.model, filters.failedOnly, page] as const,
};

/** Fills in what an absent or partial body leaves out. */
function normaliseLogPage(body: LlmLogPage | undefined, window: UsageWindow): LlmLogPage {
  if (body === undefined) {
    return { items: [], window, summary: EMPTY_SUMMARY, retention_days: 0 };
  }
  const base = {
    items: body.items ?? [],
    window: body.window ?? window,
    summary: body.summary ?? EMPTY_SUMMARY,
    retention_days: body.retention_days ?? 0,
  };
  // Each optional field is carried through when present and OMITTED when not.
  return {
    ...base,
    ...(body.total !== undefined ? { total: body.total } : {}),
    ...(body.error !== undefined ? { error: body.error } : {}),
    ...(body.summary_error !== undefined ? { summary_error: body.summary_error } : {}),
  };
}

/**
 * `GET /console/gateway/logs` — one page.
 *
 * A log is read during an incident, so the first page refetches on an interval.
 * A later page does not: each new request would move the rows under the reader.
 */
export function useAdminLlmLogs(
  filters: LlmLogFilters,
  page: { readonly limit: number; readonly offset: number },
): UseQueryResult<LlmLogPage, Error> {
  const queryKey = logKeys.page(filters, page);
  return useQuery({
    queryKey,
    queryFn: async (): Promise<LlmLogPage> => {
      const query = new URLSearchParams({
        window: filters.window,
        limit: String(page.limit),
        offset: String(page.offset),
      });
      if (filters.projectID !== '') query.set('project_id', filters.projectID);
      if (filters.model !== '') query.set('model', filters.model);
      if (filters.failedOnly) query.set('failed', 'true');

      const body = unwrapBody(await eliteaFetch<unknown>(`${LOGS_URL}?${query.toString()}`)) as
        | LlmLogPage
        | undefined;
      return normaliseLogPage(body, filters.window);
    },
    placeholderData: keepWhilePaging(queryKey),
    refetchInterval: page.offset === 0 ? 15_000 : false,
  });
}
