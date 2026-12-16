/**
 * The workspace's left rail (issue 3984): the wiki's sections and pages with
 * their human titles, a filter, and full keyboard use.
 *
 * Replaces the flat list of file names and full paths. Keyboard: ↑/↓ move,
 * ←/→ collapse and expand, Enter opens (`lib/treeRows.ts`); `/` anywhere on
 * the page focuses the filter, except while typing in a field.
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';

import ChevronRightIcon from '@mui/icons-material/ChevronRight';
import ExpandMoreIcon from '@mui/icons-material/ExpandMore';
import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { SimpleSearchBar } from '@/shared/ui/SimpleSearchBar';
import { StatusDot } from '@/shared/ui/status-chip';

import { filterWikiTree } from '../lib/fuzzyMatch';
import { initialCollapsed, treeKeyAction, visibleRows, type TreeRow } from '../lib/treeRows';
import type { WikiTree, WikiTreePage } from '../lib/wikiTree';
import { isTypingTarget } from '../lib/typingTarget';

export interface WikiPageTreeProps {
  readonly tree: WikiTree;
  readonly activeId: string | null;
  readonly onOpen: (page: WikiTreePage) => void;
}

const railSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 1, minHeight: 0 };
const listSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 0.5, outline: 'none' };

function rowSx(active: boolean, nested: boolean): SxProps<Theme> {
  return (theme: Theme) => ({
    display: 'flex',
    alignItems: 'center',
    gap: 1,
    paddingY: 0.5,
    paddingRight: 1,
    paddingLeft: nested ? 4 : 1,
    borderRadius: theme.vars.shape.radiusSm,
    borderLeft: '0.125rem solid',
    borderLeftColor: active ? theme.vars.palette.role.primary : 'transparent',
    backgroundColor: active ? theme.vars.palette.role.selected : 'transparent',
    color: active ? theme.vars.palette.role.text : theme.vars.palette.role.textMuted,
    cursor: 'pointer',
    '&:hover': { backgroundColor: active ? theme.vars.palette.role.selected : theme.vars.palette.role.hover },
    '&:focus-visible': { outline: `0.125rem solid ${theme.vars.palette.role.primary}`, outlineOffset: '-0.125rem' },
  });
}

function pageLabel(page: WikiTreePage, overviewTitle: string): string {
  return page.overview ? overviewTitle : page.title;
}

interface RowProps {
  readonly row: TreeRow;
  readonly active: boolean;
  readonly focused: boolean;
  readonly overviewTitle: string;
  readonly onActivate: () => void;
  readonly onKeyDown: (event: React.KeyboardEvent) => void;
  readonly rowRef: (node: HTMLDivElement | null) => void;
}

function TreeRowItem({
  row,
  active,
  focused,
  overviewTitle,
  onActivate,
  onKeyDown,
  rowRef,
}: RowProps): React.JSX.Element {
  const common = { ref: rowRef, tabIndex: focused ? 0 : -1, onClick: onActivate, onKeyDown };
  if (row.kind === 'section') {
    return (
      <Box
        {...common}
        role="treeitem"
        aria-expanded={row.expanded}
        data-testid="wiki-tree-section"
        sx={rowSx(false, false)}
      >
        {row.expanded ? <ExpandMoreIcon fontSize="small" /> : <ChevronRightIcon fontSize="small" />}
        <Typography variant="labelMedium" sx={{ flex: 1, minWidth: 0 }} noWrap>
          {row.section.title}
        </Typography>
      </Box>
    );
  }
  const label = pageLabel(row.page, overviewTitle);
  return (
    <Box
      {...common}
      role="treeitem"
      aria-selected={active}
      aria-current={active ? 'page' : undefined}
      aria-label={row.page.failed ? t('deepwiki.tree.failedPage', '{{title}} (failed)', { title: label }) : label}
      data-testid="wiki-tree-page"
      data-page-id={row.page.id}
      sx={rowSx(active, row.nested)}
    >
      <Typography variant="bodySmall" sx={{ flex: 1, minWidth: 0 }} noWrap title={label}>
        {label}
      </Typography>
      {row.page.failed ? <StatusDot tone="warning" data-testid="wiki-tree-page-failed" /> : null}
    </Box>
  );
}

function rowKey(row: TreeRow): string {
  return row.kind === 'section' ? `section:${row.section.id}` : `page:${row.page.id}`;
}

/** `/` focuses the filter from anywhere on the page, unless the user is typing. */
function useSlashFocus(filter: React.RefObject<HTMLDivElement | null>): void {
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== '/' || event.metaKey || event.ctrlKey || event.altKey || isTypingTarget(event.target)) return;
      const input = filter.current?.querySelector('input');
      if (!input) return;
      event.preventDefault();
      input.focus();
    };
    window.addEventListener('keydown', onKey);
    return () => {
      window.removeEventListener('keydown', onKey);
    };
  }, [filter]);
}

/**
 * Which sections are collapsed. A page opened from outside the tree (Next,
 * `[`/`]`, a link) lives in a section that may be collapsed on a big wiki;
 * that section opens so the active row is visible and stays the tab stop.
 */
function useCollapsed(tree: WikiTree, activeId: string | null) {
  const [collapsed, setCollapsed] = useState<ReadonlySet<string>>(() => initialCollapsed(tree, activeId));
  const [seenActive, setSeenActive] = useState(activeId);
  if (activeId !== seenActive) {
    setSeenActive(activeId);
    const sectionId = tree.order.find((page) => page.id === activeId)?.sectionId ?? null;
    if (sectionId !== null && collapsed.has(sectionId)) {
      const next = new Set(collapsed);
      next.delete(sectionId);
      setCollapsed(next);
    }
  }
  const toggle = useCallback((sectionId: string, expand: boolean) => {
    setCollapsed((previous) => {
      const next = new Set(previous);
      if (expand) next.delete(sectionId);
      else next.add(sectionId);
      return next;
    });
  }, []);
  return [collapsed, toggle] as const;
}

export function WikiPageTree({ tree, activeId, onOpen }: WikiPageTreeProps): React.JSX.Element {
  const overviewTitle = t('deepwiki.tree.overview', 'Overview');
  const [query, setQuery] = useState('');
  const [collapsed, toggle] = useCollapsed(tree, activeId);
  const [focusIndex, setFocusIndex] = useState(-1);
  const filterRef = useRef<HTMLDivElement>(null);
  const rowRefs = useRef<(HTMLDivElement | null)[]>([]);
  useSlashFocus(filterRef);

  const filtering = query.trim() !== '';
  const shown = useMemo(() => filterWikiTree(tree, query, overviewTitle), [tree, query, overviewTitle]);
  const rows = useMemo(() => visibleRows(shown, filtering ? new Set() : collapsed), [shown, filtering, collapsed]);
  const activeIndex = rows.findIndex((row) => row.kind === 'page' && row.page.id === activeId);
  const tabStop = focusIndex >= 0 && focusIndex < rows.length ? focusIndex : Math.max(activeIndex, 0);

  const focusRow = useCallback((index: number) => {
    setFocusIndex(index);
    rowRefs.current[index]?.focus();
  }, []);

  const handleKey = (index: number) => (event: React.KeyboardEvent) => {
    const action = treeKeyAction(event.key, rows, index);
    if (action === null) return;
    event.preventDefault();
    event.stopPropagation();
    if (action.type === 'focus') focusRow(action.index);
    else if (action.type === 'toggle') toggle(action.sectionId, action.expand);
    else onOpen(action.page);
  };

  // ArrowDown in the filter moves into the list, as in a combobox.
  const onFilterKey = (event: React.KeyboardEvent) => {
    if (event.key !== 'ArrowDown' || rows.length === 0) return;
    event.preventDefault();
    focusRow(0);
  };

  return (
    <Box sx={railSx} data-testid="wiki-page-tree">
      <Box ref={filterRef} onKeyDown={onFilterKey}>
        <SimpleSearchBar
          value={query}
          onChange={setQuery}
          debounceMs={0}
          placeholder={t('deepwiki.tree.filter', 'Filter pages')}
          aria-label={t('deepwiki.tree.filter', 'Filter pages')}
          data-testid="wiki-tree-filter"
        />
      </Box>
      {rows.length === 0 ? (
        filtering ? (
          <Typography variant="bodySmall" sx={{ color: 'role.textMuted', paddingX: 1 }} data-testid="wiki-tree-no-match">
            {t('deepwiki.tree.noMatch', 'No page matches the filter.')}
          </Typography>
        ) : null
      ) : (
        <Box role="tree" aria-label={t('deepwiki.tree.label', 'Wiki pages')} sx={listSx}>
          {rows.map((row, index) => (
            <TreeRowItem
              key={rowKey(row)}
              row={row}
              active={index === activeIndex}
              focused={index === tabStop}
              overviewTitle={overviewTitle}
              onActivate={() => {
                setFocusIndex(index);
                if (row.kind === 'page') onOpen(row.page);
                else toggle(row.section.id, !row.expanded);
              }}
              onKeyDown={handleKey(index)}
              rowRef={(node) => {
                rowRefs.current[index] = node;
              }}
            />
          ))}
        </Box>
      )}
    </Box>
  );
}
