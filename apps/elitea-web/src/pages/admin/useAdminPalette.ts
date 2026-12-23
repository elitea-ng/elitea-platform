/**
 * The state of the admin command palette (issue 4202): what was typed, the
 * rows it finds, the highlighted row, and what choosing a row does.
 *
 * It composes three sources and asks none of them for more than the
 * capability document opens: pages and tabs (no request), Configuration and
 * Agent rules settings (one request, only for a caller whose document
 * opens either page), and the entity lists (`./useAdminPaletteEntities`).
 */
import { useMemo, useState } from 'react';

import { useRouter } from '@tanstack/react-router';

import { useDebounce } from '@/shared/lib/useDebounce';

import { announceAdminDeepLink } from './adminDeepLink';
import { adminUiUserId } from './adminUiConfig';
import type { AdminConsoleNavArea, ConsoleItemLevel } from './adminConsoleAreas';
import { visibleAccessTabs } from './accessTabs';
import { ADMIN_ITEM } from './adminItemIds';
import { paletteKeyAction } from './adminPaletteKeys';
import { readRecent, rememberRecent } from './adminPaletteRecent';
import { buildSections, flatRows, groupStarts, matchedEntries, type PaletteRow, type PaletteSection } from './adminPaletteRows';
import { closedPageEntries, itemIsOpen, pageEntries, settingEntries, tabEntries } from './adminPaletteStatic';
import { ENTITY_GROUPS, type PaletteTarget } from './adminPaletteTypes';
import { useAdminConfigSections } from './api/adminConfigurationApi';
import type { HoldsAction } from './breakGlassPermissions';
import { useAdminPaletteEntities } from './useAdminPaletteEntities';

/** How long typing pauses before the lists are asked. */
const ENTITY_DEBOUNCE_MS = 250;
/** Characters before the lists are asked. */
const ENTITY_MIN_CHARS = 2;

export interface AdminPaletteArgs {
  readonly open: boolean;
  readonly onClose: () => void;
  /** The areas the document opens (`visibleConsoleNavAreas`). */
  readonly areas: readonly AdminConsoleNavArea[];
  readonly itemLevel: ConsoleItemLevel;
  readonly holds: HoldsAction;
}

export interface AdminPaletteModel {
  readonly query: string;
  readonly setQuery: (value: string) => void;
  readonly sections: readonly PaletteSection[];
  readonly rowCount: number;
  /** Pages the query also matches that the caller's roles do not open. */
  readonly closedMatches: number;
  readonly active: number;
  readonly setActive: (index: number) => void;
  readonly pending: boolean;
  readonly choose: (row: PaletteRow, newTab: boolean) => void;
  readonly onKeyDown: (event: React.KeyboardEvent) => void;
}

/** A row's identity across answers: the highlighted row stays put when rows arrive before it. */
export function paletteRowKey(row: PaletteRow): string {
  return row.kind === 'entry' ? row.entry.key : `all:${row.group}`;
}

/** The query and highlighted row; both start over each time the palette opens. */
function usePaletteInput(open: boolean) {
  const [query, setQuery] = useState('');
  const [activeKey, setActiveKey] = useState<string | null>(null);
  const [wasOpen, setWasOpen] = useState(open);
  if (open !== wasOpen) {
    setWasOpen(open);
    if (open) {
      setQuery('');
      setActiveKey(null);
    }
  }
  return { query, setQuery, activeKey, setActiveKey };
}

function useNavigateTo() {
  const router = useRouter();
  return (target: PaletteTarget, newTab: boolean): void => {
    const search = target.search ?? {};
    const location = { to: target.to, search, ...(target.hash === undefined ? {} : { hash: target.hash }) } as never;
    if (newTab) {
      const query = new URLSearchParams(search).toString();
      const base = router.options.basepath ?? '';
      const href = `${base === '/' ? '' : base}${target.to}${query === '' ? '' : `?${query}`}${target.hash === undefined ? '' : `#${target.hash}`}`;
      window.open(href, '_blank', 'noopener,noreferrer');
      return;
    }
    // A page already open does not remount for a new search: tell it.
    void router.navigate(location).then(() => announceAdminDeepLink({ q: search['q'] ?? '', hash: target.hash ?? '' }));
  };
}

/** How many pages the query matches that the document does not open. */
function closedMatchCount(query: string, itemLevel: AdminPaletteArgs['itemLevel']): number {
  return query === '' ? 0 : matchedEntries(query, closedPageEntries(itemLevel)).length;
}

export function useAdminPalette({ open, onClose, areas, itemLevel, holds }: AdminPaletteArgs): AdminPaletteModel {
  const { query, setQuery, activeKey, setActiveKey } = usePaletteInput(open);
  const trimmed = query.trim();
  const settled = useDebounce(trimmed, ENTITY_DEBOUNCE_MS);
  const term = trimmed.length >= ENTITY_MIN_CHARS && settled.length >= ENTITY_MIN_CHARS ? settled : '';
  const navigateTo = useNavigateTo();
  const userId = adminUiUserId();

  const wantsSections = open && (itemIsOpen(itemLevel, ADMIN_ITEM.configuration) || itemIsOpen(itemLevel, ADMIN_ITEM.agentPolicies));
  const sectionsQuery = useAdminConfigSections({ enabled: wantsSections });
  const entities = useAdminPaletteEntities({ open, term, itemLevel, holds });
  // Read again each time the palette opens: another tab may have chosen since.
  const stored = useMemo(() => (open ? readRecent(userId) : []), [open, userId]);
  const pages = pageEntries(areas);
  const tabs = tabEntries(areas, itemLevel, holds);
  const settings = wantsSections ? settingEntries(sectionsQuery.data, itemLevel) : [];
  const live = new Set([...pages, ...tabs, ...settings].map((entry) => entry.key));
  const accessTabs = visibleAccessTabs(holds);
  // A recent row is offered only while what opened it still does: a page, tab or
  // setting must be among today's entries, an entity needs its page (and Access tab).
  const recent = stored.filter((entry) => {
    if (!itemIsOpen(itemLevel, entry.gate)) return false;
    if (entry.group === 'roles' || entry.group === 'tokens') return accessTabs.includes(entry.group);
    return (ENTITY_GROUPS as readonly string[]).includes(entry.group) || live.has(entry.key);
  });

  const sections = buildSections({
    query: trimmed,
    pages,
    tabs,
    settings,
    entities,
    recent,
  });
  const rows = flatRows(sections);
  const closedMatches = closedMatchCount(trimmed, itemLevel);
  const starts = groupStarts(sections);
  const found = activeKey === null ? -1 : rows.findIndex((row) => paletteRowKey(row) === activeKey);
  const active = found >= 0 ? found : 0;

  const setActive = (index: number): void => {
    const row = rows[index];
    setActiveKey(row === undefined ? null : paletteRowKey(row));
  };
  const choose = (row: PaletteRow, newTab: boolean): void => {
    if (row.kind === 'entry') rememberRecent(userId, row.entry);
    onClose();
    navigateTo(row.kind === 'entry' ? row.entry.target : row.target, newTab);
  };
  const onKeyDown = (event: React.KeyboardEvent): void => {
    const action = paletteKeyAction({ ...event, isComposing: event.nativeEvent.isComposing }, rows.length, active, starts);
    if (action === null) return;
    event.preventDefault();
    if (action.type === 'move') {
      setActive(action.index);
      return;
    }
    const row = rows[action.index];
    if (row !== undefined) choose(row, action.newTab);
  };

  // Typing has paused on a term the lists have not been asked for yet.
  const debouncing = trimmed.length >= ENTITY_MIN_CHARS && term !== trimmed;
  const pending = debouncing || entities.some((group) => group.pending) || (wantsSections && sectionsQuery.isFetching);

  return {
    query,
    setQuery,
    sections,
    rowCount: rows.length,
    closedMatches,
    active,
    setActive,
    pending,
    choose,
    onKeyDown,
  };
}
