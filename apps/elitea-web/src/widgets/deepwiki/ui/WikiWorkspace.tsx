/**
 * The DeepWiki workspace (issue 3984): a header, the page tree on the left,
 * the page in the middle; generation, settings, chat and delete one click away
 * without pushing the page down.
 *
 *   ┌──────────────────────────────────────────────────────────────┐
 *   │ <wiki title>       [Search] [Ask] [Generate wiki|▾] ⋮        │
 *   │ owner/repo · main@1a2b3c4d · Generated … · 24 pages  Version │
 *   ├──────────────┬───────────────────────────────────────────────┤
 *   │ [Filter]     │ Section › Page                         [✎]    │
 *   │ ▾ Section A  │ …                                              │
 *   │   • Page ●   │ ‹ Previous: X                 Next: Y ›        │
 *   │ ┌Generating┐ │                                                │
 *   └──────────────┴───────────────────────────────────────────────┘
 *
 * ⌘K (or Search) opens the search palette (issue 3988). Generation lives in
 * the header's split button and, while a run is going, in a card at the foot
 * of the tree; with no wiki yet the reader pane is a hero that generates the
 * first one and shows its progress (issue 3989).
 *
 * Below 900px the tree moves into a drawer opened from the header; on a phone
 * Ask and Generate are icons. The page's own "On this page" is the reader's
 * (issue 3986): a rail beside the page from 1200px, a menu below that.
 *
 * KEPT from before: the toolkit's own controls stay mounted while the listing
 * reloads (a settings save changes the identity and reloads it), the two
 * different empty states, the remembered version, and a generation resumed
 * after a reload.
 */
import { useCallback, useMemo, useState } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';
import useMediaQuery from '@mui/material/useMediaQuery';

import type { RepositoryIdentity, ToolkitSettings } from '@/entities/wiki';
import { WikiPageTree, wikiLinkUrl, type WikiLink, type WikiTreePage } from '@/features/wiki-browser';
import { WikiSearchPalette } from '@/features/wiki-search';
import { t } from '@/shared/i18n';
import { tryCopyToClipboard } from '@/shared/lib/clipboard';
import { AnimatedLoadingText } from '@/shared/ui/AnimatedLoadingText';
import { BannerMessage } from '@/shared/ui/BannerMessage';
import { NoResultsMessage } from '@/shared/ui/NoResultsMessage';

import { generationSourceLabel } from '../lib/generationParameters';
import { isAccessRefusal, isRestrictedManifest } from '../lib/wikiAccess';
import { WikiAskContext, type WikiAskContextValue } from '../model/askContext';
import { WHOLE_WIKI, type WikiChatScope } from '../model/chatScope';
import { attachablePages, chatTargetFor } from '../model/chatTarget';
import { useGenerationRun, type GenerationRun } from '../model/useGenerationRun';
import { usePeekBridge } from '../model/readerActions';
import { useWikiChatDock } from '../model/useWikiChatDock';
import { useWikiWorkspace, type WikiLinkChange } from '../model/useWikiWorkspace';
import { searchWorkspaceOf, useWorkspaceSearch, type ChatDraft } from '../model/useWorkspaceSearch';
import { DeleteWikiDialog } from './DeleteWikiDialog';
import type { ReaderJump } from '../lib/readerJump';
import { GenerationConfirm, WikiGenerateButton } from './WikiGenerateButton';
import { WikiGenerationCard } from './WikiGenerationCard';
import { WikiReaderActions } from './WikiReaderActions';
import { WikiReaderFrame } from './WikiReaderFrame';
import { WikiHero, WikiRestricted } from './WikiReaderStates';
import type { SettingsModelPicker } from './WikiSettingsForm';
import { WikiWorkspaceHeader } from './WikiWorkspaceHeader';
import { TreeDrawer, TreeRail, WorkspaceDrawers, type Overlay, type WikiChatSlots } from './WikiWorkspaceParts';

export interface WikiWorkspaceProps {
  readonly projectId: string;
  readonly identity: RepositoryIdentity | null;
  readonly toolkitId?: string | undefined;
  readonly settings?: ToolkitSettings | undefined;
  /** The toolkit row as last read; the settings panel PUTs the whole of it back. */
  readonly toolkit?: Record<string, unknown> | undefined;
  /** The URL's `?page=…#slug`, when a route owns it. */
  readonly link?: WikiLink | undefined;
  readonly onLinkChange?: WikiLinkChange | undefined;
  /** What the page composes into the chat (issue 3990): the model picker, the full-height hand-off. */
  readonly chat?: WikiChatSlots | undefined;
  /** The page's chat-model picker for the settings form (issue 3994 L8). */
  readonly settingsModelPicker?: SettingsModelPicker | undefined;
}

/**
 * The app's page recipe: the page owns its height and its scroll containers,
 * because the shell's <main> supplies neither and native scrollbars are
 * hidden app-wide — a column without `overflowY: 'auto'` could not scroll.
 */
const pageSx: SxProps<Theme> = { height: '100%', display: 'flex', flexDirection: 'column', minHeight: 0 };
const bodySx = {
  flex: 1,
  minHeight: 0,
  display: 'grid',
  gridTemplateColumns: { xs: 'minmax(0, 1fr)', md: '16rem minmax(0, 1fr)' },
  borderTopWidth: '0.0625rem',
  borderTopStyle: 'solid',
  borderTopColor: 'role.border',
} as const;
const readerSx = { overflowY: 'auto', paddingY: 3, paddingX: { xs: 2, sm: 4 }, minWidth: 0 } as const;

function ListingStatus({
  pending,
  failed,
}: {
  readonly pending: boolean;
  readonly failed: boolean;
}): React.JSX.Element | null {
  if (pending) return <AnimatedLoadingText text={t('deepwiki.loading', 'Loading wikis…')} />;
  if (!failed) return null;
  return (
    <BannerMessage
      variant="error"
      message={t('deepwiki.loadFailed', 'The wikis for this project could not be loaded.')}
    />
  );
}

type Workspace = ReturnType<typeof useWikiWorkspace>;

/** The generation as the reader pane shows it: the run, what it reads, and whether its card sits in the pane. */
interface PaneGeneration {
  readonly run: GenerationRun;
  readonly source: ReturnType<typeof generationSourceLabel>;
  /** No rail to hold the card (narrow screens): it heads the pane instead. */
  readonly inline: boolean;
}

interface ReaderColumnProps {
  readonly projectId: string;
  readonly ws: Workspace;
  /** No rail beside it: the column spans the grid. */
  readonly fullWidth: boolean;
  readonly deleteOpen: boolean;
  readonly onCloseDelete: () => void;
  readonly onOpen: (page: WikiTreePage, slug?: string | null) => void;
  readonly onEdit: (pageKey: string, markdown: string) => void;
  readonly edited: { readonly pageKey: string; readonly at: Date } | undefined;
  readonly generation: PaneGeneration;
  readonly jump: ReaderJump | undefined;
}

/** The caller may not read this wiki (ADR-0056 A5.3): a refused listing, or a wiki listed as restricted. */
function isRestricted(ws: Workspace): boolean {
  return isAccessRefusal(ws.query.error) || isRestrictedManifest(ws.open);
}

/** The pane's state before any page: loading, refused, failed, or no wiki yet. */
function PaneState({ ws, generation }: Pick<ReaderColumnProps, 'ws' | 'generation'>): React.JSX.Element | null {
  if (isRestricted(ws)) return <WikiRestricted />;
  if (ws.data !== undefined && ws.open === undefined) {
    return (
      <WikiHero run={generation.run} otherWikisExist={ws.data.allWikis.length > 0} source={generation.source} />
    );
  }
  return <ListingStatus pending={ws.query.isPending} failed={ws.query.isError} />;
}

/** The middle column: the listing's state, the empty states, the delete outcome, and the page. */
function ReaderColumn(props: ReaderColumnProps) {
  const { projectId, ws, fullWidth, generation } = props;
  const { open, activePage } = ws;
  const readable = open !== undefined && !isRestricted(ws);
  return (
    <Box sx={fullWidth ? [readerSx, { gridColumn: '1 / -1' }] : readerSx} data-testid="wiki-reader-column">
      <PaneState ws={ws} generation={generation} />
      {readable && generation.inline ? <WikiGenerationCard run={generation.run} /> : null}
      {open === undefined ? null : (
        <DeleteWikiDialog
          projectId={projectId}
          wiki={open}
          open={props.deleteOpen}
          onClose={props.onCloseDelete}
          onDeleted={ws.forgetVersion}
        />
      )}
      {readable && activePage === null ? (
        <Box data-testid="wiki-page-none">
          <NoResultsMessage
            title={t('deepwiki.page.noneTitle', 'No pages')}
            description={t('deepwiki.page.none', 'This wiki records no pages.')}
          />
        </Box>
      ) : null}
      {readable && activePage !== null ? (
        <WikiReaderFrame
          projectId={projectId}
          wiki={open}
          tree={ws.tree}
          page={activePage}
          slug={ws.slug}
          onOpen={props.onOpen}
          onEdit={props.onEdit}
          edited={props.edited}
          jump={props.jump}
        />
      ) : null}
    </Box>
  );
}

interface ActionsInput {
  readonly ws: Workspace;
  readonly hasToolkit: boolean;
  readonly canSettings: boolean;
  readonly canAsk: boolean;
  readonly narrow: boolean;
  readonly show: (overlay: Overlay) => void;
  /** Open the chat about the whole wiki (issue 3990). */
  readonly askWiki: () => void;
  readonly onSearch: (() => void) | undefined;
}

/** The header's handlers: one per control the toolkit and the open wiki allow. */
function headerActions({ ws, hasToolkit, canSettings, canAsk, narrow, show, askWiki, onSearch }: ActionsInput) {
  // Settings need the toolkit row as well as the toolkit: the save PUTs the whole row back.
  const pageId = ws.activePage?.id ?? null;
  const when = (allowed: boolean, run: () => void) => (allowed ? run : undefined);
  return {
    onSearch,
    onAsk: when(canAsk, askWiki),
    onSettings: when(hasToolkit && canSettings, () => {
      show('settings');
    }),
    onDelete: when(Boolean(ws.open?.wiki_id), () => {
      show('delete');
    }),
    onCopyLink: when(pageId !== null, () => {
      void tryCopyToClipboard(wikiLinkUrl(window.location.href, { page: pageId, slug: null }));
    }),
    onOpenTree: when(narrow && ws.open !== undefined, () => {
      show('tree');
    }),
  };
}

/**
 * The workspace's surfaces: which overlay is open (the docked chat on arrival
 * when the page asks, `?tab=ask`), the page in the editor.
 */
function useSurfaces(chatOnLoad: boolean) {
  const [overlay, setOverlay] = useState<Overlay>(chatOnLoad ? 'chat' : null);
  const [editing, setEditing] = useState<{ pageKey: string; markdown: string } | null>(null);
  const [edited, setEdited] = useState<{ pageKey: string; at: Date } | undefined>(undefined);
  return { overlay, setOverlay, editing, setEditing, edited, setEdited };
}

/** The docked chat's state (issue 3990), and what the reader's entry points reach it through. */
function useWorkspaceChat(
  setOverlay: (overlay: Overlay) => void,
  chatDocked: boolean,
  canChat: boolean,
  ws: Pick<Workspace, 'tree' | 'activePage'>,
) {
  const { tree } = ws;
  const dock = useWikiChatDock(
    useCallback(() => {
      setOverlay('chat');
    }, [setOverlay]),
    ws.activePage?.key ?? null,
  );
  const askContext = useMemo<WikiAskContextValue | null>(
    () => (canChat ? { ask: dock.ask, chatDocked } : null),
    [canChat, dock.ask, chatDocked],
  );
  // The search palette's Ask row goes through the same door; no row where the wiki has no chat.
  const fromSearch = canChat
    ? (draft: ChatDraft) => {
        dock.ask({ scope: searchScope(draft, tree), question: draft.text });
      }
    : undefined;
  // The docked panel's strip is kept clear, so the page beside it stays readable.
  const bodyStyle = chatDocked ? { ...bodySx, paddingRight: `${String(dock.width)}px` } : bodySx;
  return { dock, chatDocked, askContext, fromSearch, bodyStyle };
}

/** The search palette's Ask row, as a chat scope: its page when it was scoped to one, else the whole wiki. */
function searchScope(draft: ChatDraft, tree: Workspace['tree']): WikiChatScope {
  if (draft.pageKey === null) return WHOLE_WIKI;
  const page = tree.order.find((candidate) => candidate.key === draft.pageKey);
  return { kind: 'page', pageKey: draft.pageKey, page: page?.title ?? draft.pageKey };
}

export function WikiWorkspace(props: WikiWorkspaceProps): React.JSX.Element {
  const { projectId, toolkitId, settings, toolkit } = props;
  const ws = useWikiWorkspace(props);
  // Memoised: the picker keys on it.
  const contextPages = useMemo(() => attachablePages(ws.tree), [ws.tree]);
  const narrow = useMediaQuery((theme: Theme) => theme.breakpoints.down('md'));
  const compact = useMediaQuery((theme: Theme) => theme.breakpoints.down('sm'));
  const ui = useSurfaces(props.chat?.openOnLoad === true);
  const run = useGenerationRun({ projectId, toolkitId, settings, hasWiki: hasWikiOf(ws) });
  const chatTarget = chatTargetFor(projectId, toolkitId, settings, ws.open);
  const chat = useWorkspaceChat(ui.setOverlay, ui.overlay === 'chat' && !narrow, chatTarget !== null, ws);
  const peekBridge = usePeekBridge();
  const search = useWorkspaceSearch(searchWorkspaceOf(projectId, toolkitId, settings, ws), chat.fromSearch, peekBridge);
  const close = () => {
    ui.setOverlay(null);
  };
  const openPage = (page: WikiTreePage, slug: string | null = null) => {
    ui.setOverlay((current) => (current === 'tree' ? null : current));
    ws.openPage(page, slug);
  };
  const tree = (
    <WikiPageTree key={ws.selectedVersionId} tree={ws.tree} activeId={ws.activePage?.id ?? null} onOpen={openPage} />
  );
  const actions = headerActions({
    ws,
    hasToolkit: toolkitId !== undefined && settings !== undefined,
    canSettings: toolkit !== undefined,
    canAsk: chatTarget !== null,
    narrow,
    show: ui.setOverlay,
    askWiki: () => {
      chat.dock.ask({ scope: WHOLE_WIKI });
    },
    onSearch: search.available ? search.openSearch : undefined,
  });
  const card = <WikiGenerationCard run={run} />;

  return (
    <Box sx={pageSx} data-testid="wiki-workspace">
      <WikiWorkspaceHeader
        projectId={projectId}
        wiki={ws.open}
        tree={ws.tree}
        versions={ws.versions}
        selectedVersionId={ws.selectedVersionId}
        onSelectVersion={ws.selectVersion}
        actions={{ ...actions, compact, generate: <HeaderGenerate run={run} compact={compact} /> }}
      />
      <WikiReaderActions projectId={projectId} settings={settings} wiki={ws.open} versions={ws.versions} run={run} bridge={peekBridge}>
        <Box sx={chat.bodyStyle}>
          {narrow || ws.open === undefined ? null : <TreeRail footer={card}>{tree}</TreeRail>}
          <WikiAskContext.Provider value={chat.askContext}>
          <ReaderColumn
            projectId={projectId}
            ws={ws}
            fullWidth={ws.open === undefined && !narrow}
            deleteOpen={ui.overlay === 'delete'}
            onCloseDelete={close}
            onOpen={openPage}
            onEdit={(pageKey, markdown) => {
              ui.setEditing({ pageKey, markdown });
            }}
            edited={ui.edited}
            generation={{ run, source: generationSourceLabel(settings, props.identity), inline: narrow }}
            jump={search.readerJump}
          />
          </WikiAskContext.Provider>
        </Box>
      </WikiReaderActions>
      {narrow ? (
        <TreeDrawer open={ui.overlay === 'tree'} onClose={close}>
          {tree}
        </TreeDrawer>
      ) : null}
      <WorkspaceDrawers
        projectId={projectId}
        toolkitId={toolkitId}
        settings={settings}
        toolkit={toolkit}
        overlay={ui.overlay}
        onClose={close}
        chat={{
          target: chatTarget,
          contextPages,
          scope: chat.dock.scope,
          onClearScope: chat.dock.clearScope,
          prefill: chat.dock.prefill,
          onDockedWidth: chat.dock.onWidth,
          slots: props.chat,
          manifest: ws.open,
        }}
        editing={ui.editing}
        onCloseEditor={() => {
          ui.setEditing(null);
        }}
        onSaved={(pageKey) => {
          ui.setEdited({ pageKey, at: new Date() });
        }}
        settingsModelPicker={props.settingsModelPicker}
      />
      <WikiSearchPalette {...search.palette} />
      <GenerationConfirm run={run} />
    </Box>
  );
}

/** Over a wiki only: with no wiki the hero holds the one Generate. */
function HeaderGenerate({ run, compact }: { readonly run: GenerationRun; readonly compact: boolean }) {
  return run.hasWiki === true ? <WikiGenerateButton run={run} compact={compact} /> : null;
}

/** Unknown (`undefined`) until the listing loads: Generate then waits, see `useGenerationRun`. */
function hasWikiOf(ws: Workspace): boolean | undefined {
  return ws.data === undefined ? undefined : ws.open !== undefined;
}
