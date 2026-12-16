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
import { sourceStatusView } from '@/features/inventory-sources';

export interface HeaderSummary {
  /** Whether the status read answered; nothing else is known before it. */
  readonly loaded: boolean;
  /** The sources the toolkit is configured with. */
  readonly sources: number;
  /** `null` when no status row reports the count: unknown, not 0. */
  readonly entities: number | null;
  readonly relations: number | null;
  /** When the latest finished run ended, or '' when no finished row carries a time. */
  readonly lastCompletedRun: string;
  /** Whether any row reports a finished run (with or without its time). */
  readonly anyDone: boolean;
  /** Whether any row reports a run under way. */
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

/** The sum of the counts the rows report; `null` when none reports one. */
function total(counts: readonly (number | null)[]): number | null {
  const known = counts.filter((count): count is number => count !== null);
  return known.length === 0 ? null : known.reduce((sum, count) => sum + count, 0);
}

/** The latest time among the finished rows, or ''. */
function latestFinished(rows: readonly InventorySource[]): string {
  let latest = Number.NaN;
  for (const row of rows) {
    const at = instant(row.lastUpdated);
    if (row.lastUpdated === '' || Number.isNaN(at) || at <= latest) continue;
    latest = at;
  }
  return Number.isNaN(latest) ? '' : new Date(latest).toISOString();
}

/**
 * `sources` are the Sources tab's joined rows. The SOURCE COUNT is the
 * configured ones only; the counts and the last run cover every row, a
 * removed source's included (joined with no toolkit id): the graph keeps what
 * a removed source contributed, and the Statistics tab counts it. A status is
 * read as the Sources tab reads it (`sourceStatusView`), so a row the table
 * shows as Done is a finished run here too.
 */
export function headerSummary(sources: readonly InventorySource[], loaded: boolean): HeaderSummary {
  const configured = sources.filter((source) => source.toolkitId !== '').length;
  const rows = loaded ? sources : [];
  const finished = rows.filter((row) => sourceStatusView(row.status)?.kind === 'done');
  return {
    loaded,
    sources: configured,
    entities: total(rows.map((row) => row.entityCount)),
    relations: total(rows.map((row) => row.relationCount)),
    lastCompletedRun: latestFinished(finished),
    anyDone: finished.length > 0,
    running: rows.some((row) => sourceStatusView(row.status)?.busy === true),
  };
}

/** The toolkit row's description, or '' when it has none. */
export function toolkitDescription(toolkit: Readonly<Record<string, unknown>>): string {
  const value = toolkit['description'];
  return typeof value === 'string' ? value.trim() : '';
}
