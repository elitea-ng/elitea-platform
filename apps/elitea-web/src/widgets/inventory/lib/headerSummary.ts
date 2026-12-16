/**
 * The one-line summary above the Inventory workspace's tabs (issue 3922).
 *
 * BUILT FROM `get_sources_status` ONLY, joined to the configured sources as
 * the Sources tab joins it. That tab (the one the workspace opens on) already
 * makes this read, so the header costs no extra invocation on the engine. `get_stats` would count the graph exactly, but it loads the
 * whole graph, and a header that does that on every visit is real load for a
 * line of text. The per-source counts are what each source contributed, so
 * an entity two sources both cite is counted twice; the Statistics tab has
 * the exact totals.
 */
import type { InventorySource } from '@/entities/inventory';

export interface HeaderSummary {
  /** The sources the toolkit is configured with. */
  readonly sources: number;
  /** `null` until the status read answered. */
  readonly entities: number | null;
  readonly relations: number | null;
  /** When the latest completed run finished, or '' when none has. */
  readonly lastCompletedRun: string;
  /** Whether a configured source reports a run under way. */
  readonly running: boolean;
}

/**
 * The provider's timestamps are UTC without a zone (`2026-12-16T09:30:00.123456`);
 * read without one, `Date` would take them as local time.
 */
function instant(value: string): number {
  const zoned = /(?:Z|[+-]\d{2}:?\d{2})$/.test(value) ? value : `${value}Z`;
  return Date.parse(zoned);
}

/**
 * `sources` are the Sources tab's joined rows. The SOURCE COUNT is the
 * configured ones only; the entities, relations and last run cover every row,
 * a removed source's included (joined with no toolkit id): the graph keeps
 * what a removed source contributed, and the Statistics tab counts it.
 */
export function headerSummary(sources: readonly InventorySource[], loaded: boolean): HeaderSummary {
  const configured = sources.filter((source) => source.toolkitId !== '').length;
  if (!loaded) {
    return { sources: configured, entities: null, relations: null, lastCompletedRun: '', running: false };
  }
  let entities = 0;
  let relations = 0;
  let latest = Number.NaN;
  let lastCompletedRun = '';
  for (const row of sources) {
    entities += row.entityCount ?? 0;
    relations += row.relationCount ?? 0;
    if (row.status !== 'completed' || row.lastUpdated === '') continue;
    const at = instant(row.lastUpdated);
    if (Number.isNaN(at) || at <= latest) continue;
    latest = at;
    lastCompletedRun = new Date(at).toISOString();
  }
  const running = sources.some((row) => row.status === 'in_progress');
  return { sources: configured, entities, relations, lastCompletedRun, running };
}

/** The toolkit row's description, or '' when it has none. */
export function toolkitDescription(toolkit: Readonly<Record<string, unknown>>): string {
  const value = toolkit['description'];
  return typeof value === 'string' ? value.trim() : '';
}
