/**
 * The workspace's side of the wiki search (issue 3988): ⌘K and the header's
 * Search open the palette over the open version's pages; a result opens its
 * page at its heading, which flashes, with the searched words highlighted
 * until the next navigation; the Ask row hands the query to the wiki chat.
 *
 * SCOPE. The palette opened from inside the page being read is scoped to
 * that page: its Ask attaches the page (the scope chip itself lands with C1,
 * issue 3990). "Inside" is where focus is; with nothing focused (a click on
 * the page's text focuses nothing), it is where the last click landed.
 * Opened anywhere else, Ask is about the whole wiki.
 *
 * SERVER HITS (issue 3994 L3/L4). With a toolkit, the palette also asks the
 * wiki's section index and its symbol search (`remoteSearchSource`); a symbol
 * opens its code (`openSymbol`).
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';

import type { ToolkitSettings, WikiManifest } from '@/entities/wiki';
import type { WikiTree, WikiTreePage } from '@/features/wiki-browser';
import { useSearchShortcut, type SearchPage, type WikiSearchTarget, type WikiSymbolHit } from '@/features/wiki-search';
import { t } from '@/shared/i18n';

import type { ReaderJump } from '../lib/readerJump';
import { READER_ATTRIBUTE } from '../lib/readerJump';
import { openSymbol, remoteSearchSource } from '../lib/searchTargets';
import type { PeekBridge } from './readerActions';

/** What the workspace needs to know to search and to jump. */
export interface SearchWorkspace {
  readonly projectId: string;
  readonly wikiId: string | undefined;
  readonly versionId: string | undefined;
  readonly tree: WikiTree;
  readonly activePage: WikiTreePage | null;
  readonly slug: string | null;
  readonly openPage: (page: WikiTreePage, slug?: string | null) => void;
  /** The wiki's toolkit and the open manifest, for the server searches; absent, the search is local only. */
  readonly toolkitId?: string | undefined;
  readonly settings?: ToolkitSettings | undefined;
  readonly manifest?: WikiManifest | undefined;
  /** Whether the open version is the newest: the server's index is that version's only. */
  readonly latest?: boolean | undefined;
}

/** The workspace state the search reads (`useWikiWorkspace`'s, narrowed). */
interface WorkspaceState {
  readonly open: WikiManifest | undefined;
  readonly selectedVersionId: string | undefined;
  readonly versions: readonly { readonly wiki: WikiManifest }[];
  readonly tree: WikiTree;
  readonly activePage: WikiTreePage | null;
  readonly slug: string | null;
  readonly openPage: (page: WikiTreePage, slug?: string | null) => void;
}

/**
 * The search's view of the workspace. `latest`: the open version is the
 * newest, the only one the server's search index holds (issue 3994 L3/L4).
 */
export function searchWorkspaceOf(
  projectId: string,
  toolkitId: string | undefined,
  settings: ToolkitSettings | undefined,
  ws: WorkspaceState,
): SearchWorkspace {
  return {
    projectId,
    wikiId: ws.open?.wiki_id,
    versionId: ws.selectedVersionId,
    tree: ws.tree,
    activePage: ws.activePage,
    slug: ws.slug,
    openPage: ws.openPage,
    toolkitId,
    settings,
    manifest: ws.open,
    latest: ws.open !== undefined && ws.versions[0]?.wiki === ws.open,
  };
}

/** A question for the wiki chat: the text to prefill, and the page to attach when scoped. */
export interface ChatDraft {
  readonly text: string;
  readonly pageKey: string | null;
  readonly nonce: number;
}

interface Jump extends ReaderJump {
  readonly pageId: string;
  readonly slug: string | null;
}

function isInReader(target: EventTarget | null): boolean {
  return target instanceof Element && target.closest(`[${READER_ATTRIBUTE}]`) !== null;
}

/**
 * Whether ⌘K came from inside the page being read: focus there, or, with
 * nothing focused, the last click there.
 */
function useInReader(): (target: EventTarget | null) => boolean {
  const lastClickInReader = useRef(false);
  useEffect(() => {
    const onPointer = (event: PointerEvent) => {
      lastClickInReader.current = isInReader(event.target);
    };
    document.addEventListener('pointerdown', onPointer, true);
    return () => {
      document.removeEventListener('pointerdown', onPointer, true);
    };
  }, []);
  return useCallback((target) => {
    const nothingFocused = target === null || target === document.body || target === document.documentElement;
    return nothingFocused ? lastClickInReader.current : isInReader(target);
  }, []);
}

function searchPages(tree: WikiTree): SearchPage[] {
  const sections = new Map(tree.sections.map((section) => [section.id, section.title]));
  return tree.order.map((page) => ({
    id: page.id,
    key: page.key,
    title: page.overview ? t('deepwiki.tree.overview', 'Overview') : page.title,
    sectionTitle: page.sectionId === null ? '' : (sections.get(page.sectionId) ?? ''),
    failed: page.failed,
  }));
}

/** `onAsk` is undefined where the wiki has no chat: the palette then offers no Ask. */
export function useWorkspaceSearch(
  ws: SearchWorkspace,
  onAsk: ((draft: ChatDraft) => void) | undefined,
  peek?: PeekBridge,
) {
  const [open, setOpen] = useState(false);
  const [scoped, setScoped] = useState(false);
  const [jump, setJump] = useState<Jump | null>(null);
  const available = ws.wikiId !== undefined;
  const inReader = useInReader();
  useSearchShortcut((event) => {
    // From the host's menu there is no key event: focus says where the user is.
    setScoped(inReader(event === null ? document.activeElement : event.target));
    setOpen(true);
  }, available);

  const pages = useMemo(() => searchPages(ws.tree), [ws.tree]);
  const source = useMemo(
    () => ({ projectId: ws.projectId, wikiId: ws.wikiId ?? '', versionKey: ws.versionId ?? '', pages }),
    [ws.projectId, ws.wikiId, ws.versionId, pages],
  );
  const remote = useMemo(
    () => remoteSearchSource(ws.projectId, ws.toolkitId, ws.settings, ws.manifest, { key: ws.versionId ?? '', latest: ws.latest === true }),
    [ws.projectId, ws.toolkitId, ws.settings, ws.manifest, ws.versionId, ws.latest],
  );
  const scopePage = scoped ? ws.activePage : null;
  const { openPage } = ws;
  const onOpenResult = useCallback(
    (target: WikiSearchTarget) => {
      const page = ws.tree.order.find((candidate) => candidate.id === target.pageId);
      if (page === undefined) return;
      openPage(page, target.slug);
      setJump({ pageId: page.id, slug: target.slug, words: target.words, nonce: Date.now() });
    },
    [ws.tree, openPage],
  );
  // The jump holds while the reader stays where it landed; any navigation ends it.
  const here = jump !== null && ws.activePage?.id === jump.pageId && ws.slug === jump.slug;

  return {
    available,
    openSearch: () => {
      setScoped(false);
      setOpen(true);
    },
    readerJump: here ? { nonce: jump.nonce, words: jump.words } : undefined,
    palette: {
      open,
      onClose: () => {
        setOpen(false);
      },
      source,
      remote,
      onOpenSymbol: (hit: WikiSymbolHit) => {
        openSymbol(hit, ws.manifest, peek?.current);
      },
      // The title the tree shows (the README is "Overview").
      scopeTitle: scopePage === null ? null : (pages.find((page) => page.id === scopePage.id)?.title ?? scopePage.title),
      onOpenResult,
      onAsk:
        onAsk === undefined
          ? undefined
          : (query: string) => {
              onAsk({ text: query, pageKey: scopePage?.key ?? null, nonce: Date.now() });
            },
    },
  };
}
