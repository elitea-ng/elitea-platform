/**
 * What a row of a run's usage says when a record is missing (issue 4144). The
 * page and the Excel file both use it, so they say the same.
 */
import type { AnalyticsUsageFigures } from '@/shared/api/generated/model';

/**
 * The estimate of figures: `undefined` when a call has no price, because the
 * sum is then only a lower bound. No call at all costs nothing.
 */
export function estimateOf(figures: AnalyticsUsageFigures, value: number | undefined): number | undefined {
  if (figures.unpriced_calls > 0) return undefined;
  return figures.llm_calls === 0 ? 0 : value;
}

/**
 * A row by user or by model exists because of a call. With no call, only the
 * usage ledger named it: it was billed, and the request log lost its figures.
 */
export function isLogged(row: AnalyticsUsageFigures): boolean {
  return row.llm_calls > 0;
}
