/**
 * The one-line summary above the Inventory workspace's tabs (issue 3922).
 *
 * BUILT FROM `get_sources_status` ONLY, the read the Sources tab (the tab the
 * workspace opens on) already makes: the header costs no extra invocation on
 * the engine. `get_stats` would count the graph exactly, but it loads the
 * whole graph, and a header that does that on every visit is real load for a
 * line of text. The per-source counts are what each source contributed, so
 * an entity two sources both cite is counted twice; the Statistics tab has
 * the exact totals.
 */
import type { inventoryDocuments } from '@/entities/inventory';

/** One row of `get_sources_status`, as the entity reads it. */
type SourceStatusRow = ReturnType<typeof inventoryDocuments.sourceStatuses>[number];

export interface HeaderSummary {
  /** The sources the toolkit is configured with. */
  readonly sources: number;
  /** `null` until the status read answered. */
  readonly entities: number | null;
  readonly relations: number | null;
  /** When the latest completed run finished, or '' when none has. */
  readonly lastCompletedRun: string;
}

/**
 * The provider's timestamps are UTC without a zone (`2026-12-16T09:30:00.123456`);
 * read without one, `Date` would take them as local time.
 */
function instant(value: string): number {
  const zoned = /(?:Z|[+-]\d{2}:?\d{2})$/.test(value) ? value : `${value}Z`;
  return Date.parse(zoned);
}

export function headerSummary(
  sourceCount: number,
  statuses: readonly SourceStatusRow[] | null,
): HeaderSummary {
  if (statuses === null) {
    return { sources: sourceCount, entities: null, relations: null, lastCompletedRun: '' };
  }
  let entities = 0;
  let relations = 0;
  let latest = Number.NaN;
  let lastCompletedRun = '';
  for (const row of statuses) {
    entities += row.entityCount ?? 0;
    relations += row.relationCount ?? 0;
    if (row.status !== 'completed' || row.lastUpdated === '') continue;
    const at = instant(row.lastUpdated);
    if (Number.isNaN(at) || at <= latest) continue;
    latest = at;
    lastCompletedRun = new Date(at).toISOString();
  }
  return { sources: sourceCount, entities, relations, lastCompletedRun };
}

/** The toolkit row's description, or '' when it has none. */
export function toolkitDescription(toolkit: Readonly<Record<string, unknown>>): string {
  const value = toolkit['description'];
  return typeof value === 'string' ? value.trim() : '';
}
