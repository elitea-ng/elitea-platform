/**
 * The page tree of the open wiki version (issue 3984).
 *
 * One extra read at most: the version's structure file, for titles and order.
 * The listing the version was found in already carries the object sizes (a
 * failed page is an empty object) and the structure file's key. Until the
 * structure answers — or when there is none, as on wikis seeded without one —
 * the tree is built from the manifest's keys alone, so the rail never waits
 * on it to show something.
 */
import { useMemo } from 'react';

import { useQuery } from '@tanstack/react-query';

import { fetchWikiStructure, type WikiManifest } from '@/entities/wiki';

import { buildWikiTree, type WikiTree } from '../lib/wikiTree';
import { readStructure, structureKeyFor } from '../lib/wikiStructure';
import type { ProjectId } from '@elitea/client-core/ids';

interface ListedObject {
  readonly key: string;
  readonly size_bytes: number;
}

export function useWikiTree(
  projectId: ProjectId,
  wiki: WikiManifest | undefined,
  objects: readonly ListedObject[],
): WikiTree {
  const wikiId = wiki?.wiki_id ?? '';
  const structureKey = useMemo(
    () =>
      structureKeyFor(
        objects.map((object) => object.key),
        wikiId,
        wiki?.created_at,
      ),
    [objects, wikiId, wiki?.created_at],
  );
  const structure = useQuery({
    queryKey: ['deepwiki', 'structure', String(projectId), structureKey],
    enabled: structureKey !== null,
    // The file is written once per run and never changes under its key.
    staleTime: Infinity,
    queryFn: async () => readStructure(await fetchWikiStructure(projectId, structureKey ?? '')),
  });
  const sizes = useMemo(() => new Map(objects.map((object) => [object.key, object.size_bytes])), [objects]);
  const pages = wiki?.pages;
  return useMemo(
    () => buildWikiTree({ wikiId, pages: pages ?? [], sizes, structure: structure.data ?? null }),
    [wikiId, pages, sizes, structure.data],
  );
}
