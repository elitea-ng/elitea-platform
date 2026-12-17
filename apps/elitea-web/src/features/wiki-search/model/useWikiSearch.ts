/**
 * The wiki search (issue 3988): page bodies fetched once, indexed in the
 * worker, queried as the user types.
 *
 * THE BODIES ARE THE READER'S. Each is read through the query cache under the
 * key the reader uses (`['deepwiki', 'page', …]`), so a page already open is
 * not fetched again, and a page the search read opens at once.
 *
 * ONLY THE OPEN VERSION. `versionKey` names it; a different version resets
 * the index and reads that version's pages.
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

async function readPage(client: QueryClient, source: WikiSearchSource, page: SearchPage): Promise<string | null> {
  const data = await client.query({
    queryKey: ['deepwiki', 'page', source.projectId, source.wikiId, page.key],
    queryFn: async () => ({ text: (await fetchWikiPage(source.projectId, source.wikiId, page.key)) ?? null }),
  });
  return data.text;
}

/** Read and index every page; `onPage` after each. A page that cannot be read is skipped. */
async function indexPages(
  client: QueryClient,
  source: WikiSearchSource,
  search: SearchClient,
  live: () => boolean,
  onPage: () => void,
): Promise<void> {
  const queue = source.pages.filter((page) => !page.failed);
  const next = async (): Promise<void> => {
    const page = queue.shift();
    if (page === undefined || !live()) return;
    const text = await readPage(client, source, page).catch(() => null);
    if (!live()) return;
    if (text !== null) search.add(pageSections(page, text));
    onPage();
    await next();
  };
  await Promise.all(Array.from({ length: CONCURRENCY }, next));
}

function useIndex(source: WikiSearchSource, active: boolean) {
  const client = useQueryClient();
  const search = useRef<SearchClient | null>(null);
  const [progress, setProgress] = useState<IndexProgress>({ done: 0, total: 0 });
  const latest = useRef(source);
  latest.current = source;
  const { versionKey } = source;

  useEffect(() => {
    if (!active) return undefined;
    search.current ??= createSearchClient();
    const handle = search.current;
    const current = latest.current;
    let live = true;
    handle.reset();
    const total = current.pages.filter((page) => !page.failed).length;
    setProgress({ done: 0, total });
    void indexPages(client, current, handle, () => live, () => {
      setProgress((previous) => ({ done: Math.min(previous.done + 1, total), total }));
    });
    return () => {
      live = false;
    };
  }, [active, versionKey, client]);

  useEffect(
    () => () => {
      search.current?.dispose();
      search.current = null;
    },
    [],
  );
  return { search, progress };
}

/** The content hits for `text`, re-asked as pages arrive. */
export function useWikiSearch(source: WikiSearchSource, active: boolean, text: string) {
  const { search, progress } = useIndex(source, active);
  const [hits, setHits] = useState<readonly ContentHit[]>([]);
  const asking = active && text.trim() !== '';
  useEffect(() => {
    const handle = search.current;
    if (!asking || handle === null) return undefined;
    let live = true;
    void handle.query(text, LIMIT).then((found) => {
      if (live && found !== null) setHits(found);
    });
    return () => {
      live = false;
    };
  }, [asking, text, progress.done, search]);
  return { hits: asking ? hits : NO_HITS, progress };
}

const NO_HITS: readonly ContentHit[] = [];
