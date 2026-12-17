/**
 * The wiki search (issue 3988): page bodies fetched once, indexed in the
 * worker, queried as the user types.
 *
 * THE BODIES ARE THE READER'S. Each is read through the query cache under the
 * key the reader uses (`['deepwiki', 'page', …]`), so a page already open is
 * not fetched again, and a page the search read opens at once.
 *
 * ONLY THE OPEN VERSION. The wiki, `versionKey` and the page keys name it;
 * any change resets the index and reads that version's pages. So does a page
 * the index holds coming back with different text (an edit saved).
 *
 * LAZY. Nothing is fetched until the palette first opens (`active`). Pages are
 * read a few at a time and indexed as each arrives, so results stream in.
 */
import { useEffect, useRef, useState } from 'react';

import { useQueryClient, type QueryClient } from '@tanstack/react-query';

import { fetchWikiPage } from '@/entities/wiki';

import { pageSections, type SearchPage } from '../lib/pageSections';
import type { ContentHit } from '../lib/searchIndex';
import { createSearchClient, type SearchClient } from './searchClient';

/** What the search reads: one wiki version's pages. */
export interface WikiSearchSource {
  readonly projectId: string;
  readonly wikiId: string;
  /** Changes when another version opens. */
  readonly versionKey: string;
  readonly pages: readonly SearchPage[];
}

export interface IndexProgress {
  readonly done: number;
  readonly total: number;
}

/** Pages read at once: enough to fill a wiki quickly, few enough not to flood the bucket. */
const CONCURRENCY = 6;
const LIMIT = 30;

/** The reader's query key for a page body: the search reads through the same cache entry. */
function pageQueryKey(source: WikiSearchSource, key: string) {
  return ['deepwiki', 'page', source.projectId, source.wikiId, key] as const;
}

async function readPage(client: QueryClient, source: WikiSearchSource, page: SearchPage): Promise<string | null> {
  const data = await client.query({
    queryKey: pageQueryKey(source, page.key),
    queryFn: async () => ({ text: (await fetchWikiPage(source.projectId, source.wikiId, page.key)) ?? null }),
    // A body already in the cache is used as it is; one invalidated (a saved
    // edit, a finished generation) is read again.
    staleTime: Number.POSITIVE_INFINITY,
  });
  return data.text;
}

/** Read and index every page; `onPage(key, text)` after each. A page that cannot be read is skipped. */
async function indexPages(
  client: QueryClient,
  source: WikiSearchSource,
  search: SearchClient,
  live: () => boolean,
  onPage: (key: string, text: string | null) => void,
): Promise<void> {
  const queue = source.pages.filter((page) => !page.failed);
  const next = async (): Promise<void> => {
    const page = queue.shift();
    if (page === undefined || !live()) return;
    const text = await readPage(client, source, page).catch(() => null);
    if (!live()) return;
    if (text !== null) search.add(pageSections(page, text));
    onPage(page.key, text);
    await next();
  };
  await Promise.all(Array.from({ length: CONCURRENCY }, next));
}

/**
 * What the index was built from: the wiki, the version, and its page keys.
 * Another wiki or version, or a version whose page list changed, is a new index.
 */
function indexIdentity(source: WikiSearchSource): string {
  return [source.wikiId, source.versionKey, ...source.pages.map((page) => `${page.key}:${String(page.failed)}`)].join('\n');
}

/**
 * Counts the times a page this index holds came back from the server with
 * DIFFERENT text (an edit saved, a page regenerated): each is a reason to
 * rebuild. The index's own reads change nothing, so they never loop.
 */
function useChangedPages(source: WikiSearchSource, indexed: React.RefObject<Map<string, string | null>>): number {
  const client = useQueryClient();
  const [changes, setChanges] = useState(0);
  const { projectId, wikiId } = source;
  useEffect(
    () =>
      client.getQueryCache().subscribe((event) => {
        if (event.type !== 'updated' || event.action.type !== 'success') return;
        const [root, kind, project, wiki, key] = event.query.queryKey as readonly unknown[];
        if (root !== 'deepwiki' || kind !== 'page' || project !== projectId || wiki !== wikiId || typeof key !== 'string') return;
        if (!indexed.current.has(key)) return;
        const text = (event.query.state.data as { text?: string | null } | undefined)?.text ?? null;
        if (indexed.current.get(key) !== text) setChanges((count) => count + 1);
      }),
    [client, projectId, wikiId, indexed],
  );
  return changes;
}

function useIndex(source: WikiSearchSource, active: boolean) {
  const client = useQueryClient();
  const search = useRef<SearchClient | null>(null);
  const indexed = useRef(new Map<string, string | null>());
  const [progress, setProgress] = useState<IndexProgress>({ done: 0, total: 0 });
  const latest = useRef(source);
  latest.current = source;
  const identity = indexIdentity(source);
  const changes = useChangedPages(source, indexed);

  useEffect(() => {
    if (!active) return undefined;
    search.current ??= createSearchClient();
    const handle = search.current;
    const current = latest.current;
    let live = true;
    handle.reset();
    indexed.current = new Map();
    const total = current.pages.filter((page) => !page.failed).length;
    setProgress({ done: 0, total });
    void indexPages(client, current, handle, () => live, (key, text) => {
      indexed.current.set(key, text);
      setProgress((previous) => ({ done: Math.min(previous.done + 1, total), total }));
    });
    return () => {
      live = false;
    };
  }, [active, identity, changes, client]);

  useEffect(
    () => () => {
      search.current?.dispose();
      search.current = null;
    },
    [],
  );
  return { search, progress };
}

/**
 * The content hits for `text`, re-asked as pages arrive. Hits are kept with
 * the text they answer: until the current text's answer arrives there are
 * none, so a row from the previous query can never be opened.
 */
export function useWikiSearch(source: WikiSearchSource, active: boolean, text: string) {
  const { search, progress } = useIndex(source, active);
  const [answer, setAnswer] = useState<{ readonly text: string; readonly hits: readonly ContentHit[] } | null>(null);
  const asking = active && text.trim() !== '';
  useEffect(() => {
    const handle = search.current;
    if (!asking || handle === null) return undefined;
    let live = true;
    void handle.query(text, LIMIT).then((found) => {
      if (live && found !== null) setAnswer({ text, hits: found });
    });
    return () => {
      live = false;
    };
  }, [asking, text, progress.done, search]);
  return { hits: asking && answer?.text === text ? answer.hits : NO_HITS, progress };
}

const NO_HITS: readonly ContentHit[] = [];
