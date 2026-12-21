/**
 * The query string of a catalogue read (`GET /admin/gateway/models`): the usage
 * window, the search, the filters and the page. Pure, so the page and the
 * command palette build the same request.
 */
import type { UsageWindow } from './adminLlmProxyApi';

/**
 * The page and filters of a catalogue read. Every field is optional: a caller
 * that sets none gets the server's default first page of 50, which is what the
 * command palette wants.
 */
export interface LlmModelPageQuery {
  readonly limit?: number;
  readonly offset?: number;
  /** An exact provider; `''` for every provider. */
  readonly provider?: string;
  /** Only models with requests in the window. */
  readonly usedOnly?: boolean;
  /** Only models whose price an operator authored. */
  readonly overriddenOnly?: boolean;
  /** Only catalogue rows that carry no price at all. */
  readonly unpricedOnly?: boolean;
}

export function catalogueQuery(usageWindow: UsageWindow, search: string, page: LlmModelPageQuery): string {
  const query = new URLSearchParams({ window: usageWindow });
  if (search !== '') query.set('q', search);
  if (page.provider !== undefined && page.provider !== '') query.set('provider', page.provider);
  if (page.usedOnly === true) query.set('used_only', 'true');
  if (page.overriddenOnly === true) query.set('overridden_only', 'true');
  if (page.unpricedOnly === true) query.set('unpriced_only', 'true');
  if (page.limit !== undefined) query.set('limit', String(page.limit));
  if (page.offset !== undefined) query.set('offset', String(page.offset));
  return query.toString();
}

