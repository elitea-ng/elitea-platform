/**
 * The rows the palette draws (issue 4202), from what its sources hold and what
 * was typed. Nothing typed: the recent results, then every page the caller can
 * open (never capped, issue 4615). Something typed: the pages, tabs and
 * settings that match, then one group per entity list that answered, each
 * capped, with its "all results" row.
 */
import { t } from '@/shared/i18n';

import { rankMatches } from './adminPaletteMatch';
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

/** Nothing typed: the recent rows, then every page not already among them. */
function untypedSections(sources: PaletteSources): PaletteSection[] {
  const recent: PaletteSection[] =
    sources.recent.length === 0
      ? []
      : [{ id: 'recent', label: t('pages.admin.palette.group.recent', 'Recent'), rows: entryRows(sources.recent) }];
  // A page in the recent group is listed there once: one row per page, so the
  // highlighted row is never ambiguous.
  const recentKeys = new Set(sources.recent.map((entry) => entry.key));
  const pages = sources.pages.filter((entry) => !recentKeys.has(entry.key));
  const all: PaletteSection[] =
    pages.length === 0 ? [] : [{ id: 'pages', label: paletteGroupLabel('pages'), rows: entryRows(pages) }];
  return [...recent, ...all];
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

/** The index of each section's first row. */
export function groupStarts(sections: readonly PaletteSection[]): number[] {
  let at = 0;
  return sections.map((section) => {
    const start = at;
    at += section.rows.length;
    return start;
  });
}
