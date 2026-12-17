/**
 * The DeepWiki workspace's state (issue 3984): which version is open, its page
 * tree, which page is open and at which heading.
 *
 * THE VERSION CHOICE IS STORED, not the manifest: a manifest is a snapshot of
 * one listing, and holding it across a refetch would keep opening an object
 * that may no longer be in the bucket. The id is re-resolved against every
 * listing (`openVersion`), which is also what makes a stale one fall back on
 * its own: to the newest version.
 *
 * THE PAGE AND HEADING ARE THE URL'S (`?page=<id>#<slug>`) when the route
 * hands them in, so a link can be shared and Back walks the pages read. With
 * no route above it (a test, a desktop shell) they are plain state.
 */
import { useCallback, useEffect, useMemo, useState } from 'react';

import type { RepositoryIdentity, WikiManifest } from '@/entities/wiki';
import {
  EMPTY_WIKI_LINK,
  isTypingTarget,
  neighbours,
  openVersion,
  useWikiList,
  useWikiTree,
  versionId,
  versionOptions,
  type WikiLink,
  type WikiTree,
  type WikiTreePage,
} from '@/features/wiki-browser';
import { hasBackendCapability } from '@/shared/config/backendCapabilities';

import { createWikiVersionStorage } from '../lib/wikiVersionStorage';

/**
 * The bucket a version choice is remembered under when this page is rendered
 * for no toolkit at all. Every route reaches here with one; the sentinel keeps
 * a toolkit-less render's choice apart from every toolkit's.
 */
const NO_TOOLKIT = 'none';

/** A link change: the route pushes it as a history entry, so Back returns to the page before. */
export type WikiLinkChange = (link: WikiLink) => void;

export interface WikiWorkspaceInput {
  readonly projectId: string;
  readonly identity: RepositoryIdentity | null;
  readonly toolkitId?: string | undefined;
  readonly link?: WikiLink | undefined;
  readonly onLinkChange?: WikiLinkChange | undefined;
}

function useLink(link: WikiLink | undefined, onLinkChange: WikiLinkChange | undefined): [WikiLink, WikiLinkChange] {
  const [local, setLocal] = useState<WikiLink>(EMPTY_WIKI_LINK);
  const setLocalLink = useCallback<WikiLinkChange>((next) => {
    setLocal(next);
  }, []);
  if (link !== undefined && onLinkChange !== undefined) return [link, onLinkChange];
  return [local, setLocalLink];
}

/** The open page: the link's, by id or by manifest key, else the first in reading order. */
function activePageOf(tree: WikiTree, page: string | null): WikiTreePage | null {
  if (page !== null) {
    const found = tree.order.find((candidate) => candidate.id === page || candidate.key === page);
    if (found !== undefined) return found;
  }
  return tree.order[0] ?? null;
}

/** `[` and `]` page back and forward anywhere on the page, except while typing. */
function usePagingKeys(tree: WikiTree, activeId: string | null, openPage: (page: WikiTreePage) => void): void {
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if ((event.key !== '[' && event.key !== ']') || event.metaKey || event.ctrlKey || event.altKey) return;
      if (isTypingTarget(event.target)) return;
      const { previous, next } = neighbours(tree, activeId);
      const target = event.key === '[' ? previous : next;
      if (target === null) return;
      event.preventDefault();
      openPage(target);
    };
    window.addEventListener('keydown', onKey);
    return () => {
      window.removeEventListener('keydown', onKey);
    };
  }, [tree, activeId, openPage]);
}

/**
 * The toolkit's wikis and the version open: the remembered choice, else the
 * newest. Shared by the reader and the full-height chat page (issue 3990),
 * so both ask about the same version.
 */
export function useOpenWiki(projectId: string, identity: RepositoryIdentity | null, toolkitId: string | undefined) {
  const versionStorage = useMemo(
    () => createWikiVersionStorage(projectId, toolkitId ?? NO_TOOLKIT),
    [projectId, toolkitId],
  );
  // Read on every render rather than seeded into `useState` once: a route
  // that swaps `toolkitId` under the same component would otherwise go on
  // using the previous toolkit's choice. `null` means "nothing chosen in this
  // session", and the stored value answers for it.
  const [chosen, setChosen] = useState<string | null>(null);
  const query = useWikiList(projectId, identity, { enabled: hasBackendCapability('deepwiki') });
  // The toolkit controls stay mounted while the listing loads: saving new
  // settings changes the identity, so the listing is pending again, and an
  // early return there unmounted the settings panel and its "saved" notice.
  const data = query.isSuccess ? query.data : undefined;
  const open: WikiManifest | undefined = openVersion(data?.wikis, chosen ?? versionStorage.load());
  const tree = useWikiTree(projectId, open, data?.objects ?? EMPTY_OBJECTS);
  return { query, data, open, tree, versionStorage, setChosen };
}

export function useWikiWorkspace({ projectId, identity, toolkitId, link, onLinkChange }: WikiWorkspaceInput) {
  const { query, data, open, tree, versionStorage, setChosen } = useOpenWiki(projectId, identity, toolkitId);
  const versions = useMemo(() => versionOptions(data?.wikis ?? []), [data?.wikis]);

  const [current, setLink] = useLink(link, onLinkChange);
  const activePage = activePageOf(tree, current.page);
  const openPage = useCallback(
    (page: WikiTreePage, slug: string | null = null) => {
      setLink({ page: page.id, slug });
    },
    [setLink],
  );
  usePagingKeys(tree, activePage?.id ?? null, openPage);

  return {
    query,
    data,
    open,
    versions,
    selectedVersionId: open === undefined ? undefined : versionId(open),
    selectVersion: (wiki: WikiManifest) => {
      const id = versionId(wiki);
      setChosen(id === '' ? null : id);
      if (id !== '') versionStorage.save(id);
    },
    /** What a delete leaves behind is not a choice: forgotten, or it would be re-selected by a regenerated wiki. */
    forgetVersion: () => {
      setChosen(null);
      versionStorage.clear();
    },
    tree,
    activePage,
    slug: current.slug,
    openPage,
  };
}

const EMPTY_OBJECTS: never[] = [];
