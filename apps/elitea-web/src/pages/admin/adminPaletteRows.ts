/**
 * The rows the palette draws (issue 4202), from what its sources hold and what
 * was typed: the recent results while nothing is typed, else the pages, tabs
 * and settings that match, then one group per entity list that answered, each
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

function matched(query: string, entries: readonly PaletteEntry[]): PaletteEntry[] {
  return rankMatches(query, entries, (entry) => ({ title: entry.label, extras: [entry.detail ?? '', ...(entry.extras ?? [])] })).slice(
    0,
    STATIC_ROWS,
  );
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

export function buildSections(sources: PaletteSources): PaletteSection[] {
  const { query } = sources;
  if (query === '') {
    if (sources.recent.length === 0) return [];
    return [{ id: 'recent', label: t('pages.admin.palette.group.recent', 'Recent'), rows: entryRows(sources.recent) }];
  }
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
