/**
 * The wiki search palette (issue 3988): ⌘K or the header's Search opens it
 * over the workspace.
 *
 *   ┌ Search this wiki ──────────────────────────────┐
 *   │ 🔍 router                                       │
 *   │ Pages                                           │
 *   │   Router · Architecture                         │
 *   │ In content                                      │
 *   │   Components › Request handling                 │
 *   │   … the [router] matches each path …            │
 *   │ 💬 Ask: router                                  │
 *   │ Indexing pages… 12 of 40                        │
 *   └─────────────────────────────────────────────────┘
 *
 * Search runs in the browser over the open version's pages, keystroke by
 * keystroke. Once typing pauses, the server is asked too (issue 3994 L3/L4):
 * the wiki's section index (by meaning as well as words) and the code's
 * symbols; their rows join under their own labels, after the local ones.
 * Search navigates; the last row hands the question to Ask, which answers.
 */
import { useEffect, useRef, useState } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';
import { SimpleSearchBar } from '@/shared/ui/SimpleSearchBar';

import type { WikiSymbolHit } from '../lib/remoteHits';
import { tokenize } from '../lib/searchText';
import { rowKey, searchKeyAction, searchRows, type SearchRow } from '../lib/searchRows';
import { useRemoteSearch, type RemoteSearchSource } from '../model/useRemoteSearch';
import { useWikiSearch, type IndexProgress, type WikiSearchSource } from '../model/useWikiSearch';
import { SearchResults } from './SearchResults';

/** Where a chosen result goes: a page, and the heading and words to land on. */
export interface WikiSearchTarget {
  readonly pageId: string;
  readonly slug: string | null;
  readonly words: readonly string[];
}

export interface WikiSearchPaletteProps {
  readonly open: boolean;
  readonly onClose: () => void;
  readonly source: WikiSearchSource;
  /** The page an Ask is scoped to (the palette was opened from it); null for the whole wiki. */
  readonly scopeTitle: string | null;
  readonly onOpenResult: (target: WikiSearchTarget) => void;
  /** Hands the query to the wiki chat; undefined where the wiki has no chat (no Ask row then). */
  readonly onAsk: ((query: string) => void) | undefined;
  /** The wiki's toolkit, for the server searches (issue 3994 L3/L4); undefined, the palette searches locally only. */
  readonly remote?: RemoteSearchSource | undefined;
  /** Opens a symbol the server found. */
  readonly onOpenSymbol?: ((hit: WikiSymbolHit) => void) | undefined;
}

/** ⌘ on Apple keyboards, Ctrl elsewhere. */
function modLabel(): string {
  const platform = typeof navigator === 'undefined' ? '' : navigator.userAgent;
  return /Mac|iPhone|iPad/.test(platform) ? '⌘' : 'Ctrl+';
}

function Progress({ progress, searching }: { readonly progress: IndexProgress; readonly searching: boolean }): React.JSX.Element | null {
  if (progress.total === 0 || progress.done >= progress.total) {
    return searching ? (
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} aria-live="polite" data-testid="wiki-search-remote-progress">
        {t('deepwiki.search.searchingServer', 'Searching the wiki index…')}
      </Typography>
    ) : null;
  }
  return (
    <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} aria-live="polite" data-testid="wiki-search-progress">
      {t('deepwiki.search.indexing', 'Indexing pages… {{done}} of {{total}}', {
        done: progress.done,
        total: progress.total,
      })}
    </Typography>
  );
}

function Hints(): React.JSX.Element {
  return (
    <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
      {t('deepwiki.search.hints', '↑↓ to move · Enter to open · {{mod}}Enter to ask · Esc to close', { mod: modLabel() })}
    </Typography>
  );
}

/**
 * The words a server section is highlighted with: the query's own words,
 * folded as the local index folds them. The server ranks by meaning as well,
 * so a word may not be on the page at all; the reader marks the ones that are.
 */
function targetOf(row: SearchRow, query: string): WikiSearchTarget | null {
  if (row.kind === 'page') return { pageId: row.page.id, slug: null, words: [] };
  if (row.kind === 'content') return { pageId: row.hit.pageId, slug: row.hit.slug, words: row.hit.words };
  if (row.kind === 'server') return { pageId: row.hit.pageId, slug: row.hit.slug, words: tokenize(query) };
  return null;
}

interface ActiveRow {
  readonly index: number;
  /** Set once the user moves: the row to keep highlighted wherever it moves to. */
  readonly key: string | null;
}

const FIRST_ROW: ActiveRow = { index: 0, key: null };

/** The highlighted row's index in `rows`: the chosen row where it is now, else the index, kept in range. */
function activeIndex(rows: readonly SearchRow[], active: ActiveRow): number {
  if (active.key !== null) {
    const at = rows.findIndex((row, index) => rowKey(row, index) === active.key);
    if (at >= 0) return at;
  }
  return Math.min(active.index, Math.max(rows.length - 1, 0));
}

/** The palette's query and highlighted row; both start over each time it opens. */
function usePaletteState(open: boolean) {
  const [query, setQuery] = useState('');
  // The highlighted row by index AND identity: server rows arrive after the
  // local ones, and a row the user moved to must stay highlighted when they do.
  const [active, setActive] = useState<ActiveRow>(FIRST_ROW);
  const [wasOpen, setWasOpen] = useState(open);
  // Opened once, indexed for good: closing keeps the index for the next open.
  const [everOpened, setEverOpened] = useState(open);
  if (open !== wasOpen) {
    setWasOpen(open);
    if (open) {
      setQuery('');
      setActive(FIRST_ROW);
      setEverOpened(true);
    }
  }
  return { query, setQuery, active, setActive, everOpened };
}

export function WikiSearchPalette(props: WikiSearchPaletteProps) {
  const { open, onClose, source, scopeTitle, onOpenResult, onAsk, remote, onOpenSymbol } = props;
  const inputRef = useRef<HTMLInputElement>(null);
  const { query, setQuery, active, setActive, everOpened } = usePaletteState(open);
  const { hits, progress } = useWikiSearch(source, everOpened, query);
  const server = useRemoteSearch(remote, open, query);
  const rows = searchRows(source.pages, hits, query, onAsk !== undefined, server.hits);
  const current = activeIndex(rows, active);
  const moveTo = (index: number) => {
    const row = rows[index];
    setActive({ index, key: row === undefined ? null : rowKey(row, index) });
  };

  useEffect(() => {
    // After the dialog's own focus trap settles on it.
    if (open) queueMicrotask(() => inputRef.current?.focus());
  }, [open]);

  const choose = (row: SearchRow) => {
    onClose();
    if (row.kind === 'symbol') {
      onOpenSymbol?.(row.hit);
      return;
    }
    const target = targetOf(row, query);
    if (target === null) onAsk?.(query.trim());
    else onOpenResult(target);
  };

  const onKeyDown = (event: React.KeyboardEvent) => {
    const action = searchKeyAction({ ...event, isComposing: event.nativeEvent.isComposing }, rows, current);
    if (action === null) return;
    event.preventDefault();
    if (action.type === 'move') moveTo(action.index);
    else if (action.type === 'open') choose(action.row);
    else {
      onClose();
      onAsk?.(query.trim());
    }
  };

  return (
    <BaseModal
      open={open}
      onClose={onClose}
      title={t('deepwiki.search.title', 'Search this wiki')}
      data-testid="wiki-search-palette"
      actions={{ node: <Hints /> }}
      content={
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1, minWidth: { sm: '32rem' } }} onKeyDown={onKeyDown}>
          <SimpleSearchBar
            value={query}
            onChange={(value) => {
              setQuery(value);
              setActive(FIRST_ROW);
            }}
            debounceMs={0}
            inputRef={inputRef}
            placeholder={t('deepwiki.search.placeholder', 'Search pages and content')}
            aria-label={t('deepwiki.search.title', 'Search this wiki')}
            data-testid="wiki-search-input"
          />
          <SearchResults
            rows={rows}
            active={current}
            query={query.trim()}
            scopeTitle={scopeTitle}
            onHover={moveTo}
            onChoose={choose}
            latencyMs={server.latencyMs}
          />
          <Progress progress={progress} searching={server.searching} />
        </Box>
      }
    />
  );
}
