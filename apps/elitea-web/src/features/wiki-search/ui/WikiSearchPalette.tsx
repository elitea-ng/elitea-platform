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
 * Search runs in the browser over the open version's pages (a server-side
 * search over the E2 index comes later). Search navigates; the last row hands
 * the question to Ask, which answers.
 */
import { useEffect, useRef, useState } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';
import { SimpleSearchBar } from '@/shared/ui/SimpleSearchBar';

import { searchKeyAction, searchRows, type SearchRow } from '../lib/searchRows';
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
}

/** ⌘ on Apple keyboards, Ctrl elsewhere. */
function modLabel(): string {
  const platform = typeof navigator === 'undefined' ? '' : navigator.userAgent;
  return /Mac|iPhone|iPad/.test(platform) ? '⌘' : 'Ctrl+';
}

function Progress({ progress }: { readonly progress: IndexProgress }): React.JSX.Element | null {
  if (progress.total === 0 || progress.done >= progress.total) return null;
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

function targetOf(row: SearchRow): WikiSearchTarget | null {
  if (row.kind === 'page') return { pageId: row.page.id, slug: null, words: [] };
  if (row.kind === 'content') return { pageId: row.hit.pageId, slug: row.hit.slug, words: row.hit.words };
  return null;
}

/** The palette's query and highlighted row; both start over each time it opens. */
function usePaletteState(open: boolean) {
  const [query, setQuery] = useState('');
  const [active, setActive] = useState(0);
  const [wasOpen, setWasOpen] = useState(open);
  // Opened once, indexed for good: closing keeps the index for the next open.
  const [everOpened, setEverOpened] = useState(open);
  if (open !== wasOpen) {
    setWasOpen(open);
    if (open) {
      setQuery('');
      setActive(0);
      setEverOpened(true);
    }
  }
  return { query, setQuery, active, setActive, everOpened };
}

export function WikiSearchPalette({ open, onClose, source, scopeTitle, onOpenResult, onAsk }: WikiSearchPaletteProps) {
  const inputRef = useRef<HTMLInputElement>(null);
  const { query, setQuery, active, setActive, everOpened } = usePaletteState(open);
  const { hits, progress } = useWikiSearch(source, everOpened, query);
  const rows = searchRows(source.pages, hits, query, onAsk !== undefined);
  const current = Math.min(active, Math.max(rows.length - 1, 0));

  useEffect(() => {
    // After the dialog's own focus trap settles on it.
    if (open) queueMicrotask(() => inputRef.current?.focus());
  }, [open]);

  const choose = (row: SearchRow) => {
    const target = targetOf(row);
    onClose();
    if (target === null) onAsk?.(query.trim());
    else onOpenResult(target);
  };

  const onKeyDown = (event: React.KeyboardEvent) => {
    const action = searchKeyAction({ ...event, isComposing: event.nativeEvent.isComposing }, rows, current);
    if (action === null) return;
    event.preventDefault();
    if (action.type === 'move') setActive(action.index);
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
              setActive(0);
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
            onHover={setActive}
            onChoose={choose}
          />
          <Progress progress={progress} />
        </Box>
      }
    />
  );
}
