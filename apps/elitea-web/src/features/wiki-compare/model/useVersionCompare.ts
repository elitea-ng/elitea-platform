/**
 * Two versions compared (issue 3994 L2): the pages, each page's status, and
 * the two bodies of any page.
 *
 * THE BODIES ARE THE READER'S. Each is read through the query cache under the
 * key the reader and the search use (`['deepwiki', 'page', …]`, data
 * `{ text }`), so a page already read is not fetched again, and a page the
 * comparison read opens at once in the reader. A body never changes under its
 * versioned key, so nothing here refetches it.
 *
 * Only the pages BOTH versions have are read up front: their status needs
 * both bodies. A page one version added or removed is read when it is chosen.
 *
 * A FEW AT A TIME. The reads open `CONCURRENCY` at once, the next as each
 * settles: a wiki of hundreds of pages must not put hundreds of requests on
 * the artifacts route together. A failed read is not retried; the page is
 * listed as one that could not be read.
 */
import { useEffect, useMemo, useState } from 'react';

import { useQueries } from '@tanstack/react-query';

import { fetchWikiPage, type WikiManifest } from '@/entities/wiki';

import { orderVersions, pageStatus, pairPages, versionPages, type PagePair, type PageStatus } from '../lib/compareVersions';

/** One page of the comparison with its status. */
export interface ComparedPage extends PagePair {
  readonly status: PageStatus;
}

const CONCURRENCY = 6;

function bodyKey(projectId: string, wikiId: string, key: string) {
  return ['deepwiki', 'page', projectId, wikiId, key] as const;
}

/** The keys to read now: both sides of every page the two versions share, and the chosen page's. */
function keysToRead(pairs: readonly PagePair[], selected: PagePair | undefined): string[] {
  const keys = new Set<string>();
  for (const pair of pairs) {
    if (pair.fromKey !== null && pair.toKey !== null) {
      keys.add(pair.fromKey);
      keys.add(pair.toKey);
    }
  }
  if (selected?.fromKey) keys.add(selected.fromKey);
  if (selected?.toKey) keys.add(selected.toKey);
  return [...keys];
}

export function useVersionCompare(
  projectId: string,
  open: WikiManifest,
  other: WikiManifest | undefined,
  selectedId: string | null,
) {
  const { from, to } = orderVersions(other ?? open, open);
  const wikiId = open.wiki_id ?? '';
  const pairs = useMemo(
    () => (other === undefined ? [] : pairPages(versionPages(from), versionPages(to))),
    [other, from, to],
  );
  const selected = pairs.find((pair) => pair.id === selectedId);
  const keys = keysToRead(pairs, selected);
  const [budget, setBudget] = useState(CONCURRENCY);
  const bodies = useQueries({
    queries: keys.map((key, index) => ({
      queryKey: bodyKey(projectId, wikiId, key),
      queryFn: async () => ({ text: (await fetchWikiPage(projectId, wikiId, key)) ?? null }),
      staleTime: Number.POSITIVE_INFINITY,
      retry: false,
      // The chosen page's own bodies are read at once, whatever the budget.
      enabled: wikiId !== '' && (index < budget || key === selected?.fromKey || key === selected?.toKey),
    })),
  });
  const text = new Map<string, string | null>();
  keys.forEach((key, index) => {
    const query = bodies[index];
    // A manifest with no wiki id names no object: nothing can be read.
    if (wikiId === '' || query?.isError) text.set(key, null);
    else if (query?.data !== undefined) text.set(key, query.data.text);
  });
  const settled = text.size;
  useEffect(() => {
    setBudget(settled + CONCURRENCY);
  }, [settled]);
  const read = (key: string | null) => (key === null ? undefined : text.get(key));
  const pages: ComparedPage[] = pairs.map((pair) => ({ ...pair, status: pageStatus(pair, read(pair.fromKey), read(pair.toKey)) }));
  return {
    from,
    to,
    pages,
    /** The chosen page's two bodies; '' for the side that does not have it. */
    bodies:
      selected === undefined
        ? null
        : { from: selected.fromKey === null ? '' : read(selected.fromKey), to: selected.toKey === null ? '' : read(selected.toKey) },
  };
}
