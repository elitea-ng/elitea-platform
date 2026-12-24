/**
 * The rows the palette draws (issue 4202), from what its sources hold and what
 * was typed. Nothing typed: the recent results, then every page the caller can
 * open, grouped by work view (never capped, issues 4615 and 4621). Something typed: the pages, tabs and
 * settings that match, then one group per entity list that answered, each
 * capped, with its "all results" row.
 */
import { t } from '@/shared/i18n';

import { rankMatches } from './adminPaletteMatch';
import { adminWorkViews } from './adminWorkViews';
import type { EntityGroupResult } from './useAdminPaletteEntities';
import { paletteGroupLabel, type PaletteEntry, type PaletteGroupId, type PaletteTarget } from './adminPaletteTypes';

/** Rows of a page, tab or settings group. */
const STATIC_ROWS = 6;

export type PaletteRow =
  | { readonly kind: 'entry'; readonly entry: PaletteEntry }
  | { readonly kind: 'all'; readonly group: PaletteGroupId; readonly label: string; readonly target: PaletteTarget };

export interface PaletteSection {
  readonly id: string;
  readonly label: string;
  readonly rows: readonly PaletteRow[];
}

export interface PaletteSources {
  /** What was typed, trimmed. */
  readonly query: string;
  readonly pages: readonly PaletteEntry[];
  readonly tabs: readonly PaletteEntry[];
  readonly settings: readonly PaletteEntry[];
  readonly entities: readonly EntityGroupResult[];
  readonly recent: readonly PaletteEntry[];
}

function entryRows(entries: readonly PaletteEntry[]): PaletteRow[] {
  return entries.map((entry) => ({ kind: 'entry', entry }));
}

/** The entries that match, best first, uncapped. */
export function matchedEntries(query: string, entries: readonly PaletteEntry[]): PaletteEntry[] {
  return rankMatches(query, entries, (entry) => ({ title: entry.label, extras: [entry.detail ?? '', ...(entry.extras ?? [])] }));
}

function matched(query: string, entries: readonly PaletteEntry[]): PaletteEntry[] {
  return matchedEntries(query, entries).slice(0, STATIC_ROWS);
}

function staticSection(group: 'pages' | 'tabs' | 'settings', query: string, entries: readonly PaletteEntry[]): PaletteSection[] {
  const found = matched(query, entries);
  return found.length === 0 ? [] : [{ id: group, label: paletteGroupLabel(group), rows: entryRows(found) }];
}

function entitySection(result: EntityGroupResult, query: string): PaletteSection[] {
  if (result.entries.length === 0) return [];
  const all: PaletteRow = {
    kind: 'all',
    group: result.group,
    label: t('pages.admin.palette.allResults', 'All {{group}} results for “{{query}}”', {
      group: paletteGroupLabel(result.group).toLowerCase(),
      // The term the list was asked for, so the label and the link agree.
      query: result.all.search?.['q'] ?? query,
    }),
    target: result.all,
  };
  return [{ id: result.group, label: paletteGroupLabel(result.group), rows: [...entryRows(result.entries), all] }];
}

/** The pages as one group per work view, in the view's menu order; a page with no view stays in "Pages". */
function pageSectionsByView(pages: readonly PaletteEntry[]): PaletteSection[] {
  const byKey = new Map(pages.map((entry) => [entry.key, entry] as const));
  const placed = new Set<string>();
  const sections: PaletteSection[] = adminWorkViews().flatMap((view) => {
    const rows = view.pages.flatMap((id) => {
      const entry = byKey.get(`page:${id}`);
      if (entry === undefined) return [];
      placed.add(entry.key);
      return [entry];
    });
    return rows.length === 0 ? [] : [{ id: `view-${view.id}`, label: view.label, rows: entryRows(rows) }];
  });
  const rest = pages.filter((entry) => !placed.has(entry.key));
  return rest.length === 0 ? sections : [...sections, { id: 'pages', label: paletteGroupLabel('pages'), rows: entryRows(rest) }];
}

/** Nothing typed: the recent rows, then every page not already among them, by work view. */
function untypedSections(sources: PaletteSources): PaletteSection[] {
  const recent: PaletteSection[] =
    sources.recent.length === 0
      ? []
      : [{ id: 'recent', label: t('pages.admin.palette.group.recent', 'Recent'), rows: entryRows(sources.recent) }];
  // A page in the recent group is listed there once: one row per page, so the
  // highlighted row is never ambiguous.
  const recentKeys = new Set(sources.recent.map((entry) => entry.key));
  return [...recent, ...pageSectionsByView(sources.pages.filter((entry) => !recentKeys.has(entry.key)))];
}

export function buildSections(sources: PaletteSources): PaletteSection[] {
  const { query } = sources;
  if (query === '') return untypedSections(sources);
  return [
    ...staticSection('pages', query, sources.pages),
    ...staticSection('tabs', query, sources.tabs),
    ...staticSection('settings', query, sources.settings),
    ...sources.entities.flatMap((result) => entitySection(result, query)),
  ];
}

/** Every row in draw order. */
export function flatRows(sections: readonly PaletteSection[]): PaletteRow[] {
  return sections.flatMap((section) => section.rows);
}

/** What a row is called. */
export function paletteRowTitle(row: PaletteRow): string {
  return row.kind === 'entry' ? row.entry.label : row.label;
}

/** The second line of a row, when it has one. */
export function paletteRowDetail(row: PaletteRow): string | undefined {
  return row.kind === 'entry' ? row.entry.detail : undefined;
}
