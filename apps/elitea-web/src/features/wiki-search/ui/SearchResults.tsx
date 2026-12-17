/**
 * The palette's result list (issue 3988): pages, then content hits with their
 * heading path and a marked snippet, then what the server found (issue 3994
 * L3/L4: index sections and code symbols, each group labelled), then the
 * hand-off to Ask.
 *
 * NATIVE ELEMENTS: a list of buttons, so every row is reachable and named
 * without ARIA roles. The arrow keys move a highlight from the search field
 * (`aria-current` marks it); Tab reaches the rows as buttons.
 */
import { useEffect, useRef } from 'react';

import ArticleOutlinedIcon from '@mui/icons-material/ArticleOutlined';
import ForumOutlinedIcon from '@mui/icons-material/ForumOutlined';
import SubjectIcon from '@mui/icons-material/Subject';
import Box from '@mui/material/Box';
import ButtonBase from '@mui/material/ButtonBase';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import type { SearchRow } from '../lib/searchRows';
import type { SnippetPart } from '../lib/snippet';
import { ServerRowBody, SymbolRowBody } from './RemoteRowBody';

export interface SearchResultsProps {
  readonly rows: readonly SearchRow[];
  readonly active: number;
  readonly query: string;
  /** The page an Ask is scoped to, when the palette was opened from one. */
  readonly scopeTitle: string | null;
  readonly onHover: (index: number) => void;
  readonly onChoose: (row: SearchRow) => void;
  /** How long the server's last answer took, for the group label's data attribute (issue 3994 L3). */
  readonly latencyMs?: number | undefined;
}

const listSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  gap: 0.5,
  maxHeight: '60vh',
  overflowY: 'auto',
  margin: 0,
  padding: 0,
  listStyle: 'none',
};
const groupSx: SxProps<Theme> = { color: 'role.textMuted', paddingX: 1, paddingTop: 1 };
const markSx: SxProps<Theme> = (theme: Theme) => ({
  backgroundColor: theme.vars.palette.role.selected,
  color: theme.vars.palette.role.text,
  borderRadius: theme.vars.shape.radiusSm,
});

function rowSx(active: boolean): SxProps<Theme> {
  return (theme: Theme) => ({
    width: '100%',
    display: 'flex',
    alignItems: 'flex-start',
    justifyContent: 'flex-start',
    gap: 1,
    paddingX: 1,
    paddingY: 1,
    textAlign: 'start',
    borderRadius: theme.vars.shape.radiusSm,
    color: theme.vars.palette.role.text,
    backgroundColor: active ? theme.vars.palette.role.selected : 'transparent',
    '&:hover': { backgroundColor: active ? theme.vars.palette.role.selected : theme.vars.palette.role.hover },
    '&:focus-visible': { outline: `0.125rem solid ${theme.vars.palette.role.primary}`, outlineOffset: '-0.125rem' },
  });
}

function Snippet({ parts }: { readonly parts: readonly SnippetPart[] }): React.JSX.Element {
  return (
    <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="wiki-search-snippet">
      {parts.map((part, index) =>
        part.mark ? (
          <Box component="mark" key={index} sx={markSx}>
            {part.text}
          </Box>
        ) : (
          <span key={index}>{part.text}</span>
        ),
      )}
    </Typography>
  );
}

function RowBody({ row, query, scopeTitle }: { readonly row: SearchRow; readonly query: string; readonly scopeTitle: string | null }) {
  if (row.kind === 'page') {
    return (
      <>
        <ArticleOutlinedIcon fontSize="small" aria-hidden />
        <Box sx={{ minWidth: 0 }}>
          <Typography variant="bodyMedium" noWrap>
            {row.page.title}
          </Typography>
          {row.page.sectionTitle === '' ? null : (
            <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} noWrap>
              {row.page.sectionTitle}
            </Typography>
          )}
        </Box>
      </>
    );
  }
  if (row.kind === 'server') return <ServerRowBody hit={row.hit} pageTitle={row.pageTitle} />;
  if (row.kind === 'symbol') return <SymbolRowBody hit={row.hit} />;
  if (row.kind === 'content') {
    const path = [row.hit.pageTitle, ...row.hit.path].join(' › ');
    return (
      <>
        <SubjectIcon fontSize="small" aria-hidden />
        <Box sx={{ minWidth: 0 }}>
          <Typography variant="labelMedium" noWrap data-testid="wiki-search-path">
            {path}
          </Typography>
          <Snippet parts={row.hit.snippet} />
        </Box>
      </>
    );
  }
  return (
    <>
      <ForumOutlinedIcon fontSize="small" aria-hidden />
      <Typography variant="bodyMedium" sx={{ minWidth: 0 }} noWrap>
        {scopeTitle === null
          ? t('deepwiki.search.ask', 'Ask: {{query}}', { query })
          : t('deepwiki.search.askPage', 'Ask about {{page}}: {{query}}', { page: scopeTitle, query })}
      </Typography>
    </>
  );
}

const TEST_IDS = {
  page: 'wiki-search-page-result',
  content: 'wiki-search-content-result',
  server: 'wiki-search-server-result',
  symbol: 'wiki-search-symbol-result',
  ask: 'wiki-search-ask',
} as const;

const GROUPS: readonly (readonly [SearchRow['kind'], () => string])[] = [
  ['page', () => t('deepwiki.search.pages', 'Pages')],
  ['content', () => t('deepwiki.search.content', 'In content')],
  ['server', () => t('deepwiki.search.server', 'From the search index')],
  ['symbol', () => t('deepwiki.search.symbols', 'Symbols')],
];

/** Each group's first row index, so its label is rendered above it. */
function groupStarts(rows: readonly SearchRow[]): Map<number, { readonly kind: SearchRow['kind']; readonly label: string }> {
  const starts = new Map<number, { readonly kind: SearchRow['kind']; readonly label: string }>();
  for (const [kind, label] of GROUPS) {
    const first = rows.findIndex((row) => row.kind === kind);
    if (first >= 0) starts.set(first, { kind, label: label() });
  }
  return starts;
}

/** A group's label above its first row; a server group carries how long the server took to answer. */
function GroupLabel({
  group,
  latencyMs,
}: {
  readonly group: { readonly kind: SearchRow['kind']; readonly label: string } | undefined;
  readonly latencyMs: number | undefined;
}): React.JSX.Element | null {
  if (group === undefined) return null;
  const timed = (group.kind === 'server' || group.kind === 'symbol') && latencyMs !== undefined;
  return (
    <Typography
      variant="labelSmall"
      component="div"
      sx={groupSx}
      data-testid={`wiki-search-group-${group.kind}`}
      {...(timed ? { 'data-latency-ms': String(latencyMs) } : {})}
    >
      {group.label}
    </Typography>
  );
}

export function SearchResults({ rows, active, query, scopeTitle, onHover, onChoose, latencyMs }: SearchResultsProps) {
  const starts = groupStarts(rows);
  const listRef = useRef<HTMLUListElement>(null);
  useEffect(() => {
    // Focus stays in the search field, so nothing else brings the highlight into view.
    listRef.current?.querySelector('[data-active="true"]')?.scrollIntoView?.({ block: 'nearest' });
  }, [active, rows.length]);
  if (rows.length === 0) return null;
  return (
    <Box component="ul" ref={listRef} aria-label={t('deepwiki.search.results', 'Search results')} sx={listSx} data-testid="wiki-search-results">
      {rows.map((row, index) => (
        <Box component="li" key={rowKey(row, index)}>
          <GroupLabel group={starts.get(index)} latencyMs={latencyMs} />
          <ButtonBase
            aria-current={index === active ? 'true' : undefined}
            data-testid={TEST_IDS[row.kind]}
            data-active={index === active ? 'true' : undefined}
            sx={rowSx(index === active)}
            onMouseMove={() => {
              onHover(index);
            }}
            onFocus={() => {
              onHover(index);
            }}
            onClick={() => {
              onChoose(row);
            }}
          >
            <RowBody row={row} query={query} scopeTitle={scopeTitle} />
          </ButtonBase>
        </Box>
      ))}
    </Box>
  );
}

function rowKey(row: SearchRow, index: number): string {
  if (row.kind === 'page') return `page:${row.page.id}`;
  if (row.kind === 'content') return `content:${row.hit.pageId}#${row.hit.slug ?? ''}:${String(index)}`;
  if (row.kind === 'server') return `server:${row.hit.pageId}#${row.hit.slug ?? ''}`;
  if (row.kind === 'symbol') return `symbol:${row.hit.marker}:${row.hit.name}:${String(index)}`;
  return 'ask';
}
