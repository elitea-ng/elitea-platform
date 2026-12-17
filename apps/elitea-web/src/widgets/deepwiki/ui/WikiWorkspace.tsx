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
import { useMemo, useState } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';
import useMediaQuery from '@mui/material/useMediaQuery';

import { chatPinsFor, type RepositoryIdentity, type ToolkitSettings, type WikiManifest } from '@/entities/wiki';
import { WikiPageTree, wikiLinkUrl, type WikiLink, type WikiTreePage } from '@/features/wiki-browser';
import { WikiSearchPalette } from '@/features/wiki-search';
import { t } from '@/shared/i18n';
import { tryCopyToClipboard } from '@/shared/lib/clipboard';
import { AnimatedLoadingText } from '@/shared/ui/AnimatedLoadingText';
import { BannerMessage } from '@/shared/ui/BannerMessage';
import { NoResultsMessage } from '@/shared/ui/NoResultsMessage';

import type { WikiChatTarget } from '../api/wikiChatApi';
import { generationSourceLabel } from '../lib/generationParameters';
import { isAccessRefusal, isRestrictedManifest } from '../lib/wikiAccess';
import { useGenerationRun, type GenerationRun } from '../model/useGenerationRun';
import { useWikiWorkspace, type WikiLinkChange } from '../model/useWikiWorkspace';
import { useWorkspaceSearch, type ChatDraft } from '../model/useWorkspaceSearch';
import { DeleteWikiDialog } from './DeleteWikiDialog';
import type { ReaderJump } from '../lib/readerJump';
import { GenerationConfirm, WikiGenerateButton } from './WikiGenerateButton';
import { WikiGenerationCard } from './WikiGenerationCard';
import { WikiReaderActions } from './WikiReaderActions';
import { WikiReaderFrame } from './WikiReaderFrame';
import { WikiHero, WikiRestricted } from './WikiReaderStates';
import { WikiWorkspaceHeader } from './WikiWorkspaceHeader';
import { TreeDrawer, TreeRail, WorkspaceDrawers, type Overlay } from './WikiWorkspaceParts';

/** The provider's toolkit name — the SPI addresses it lowercased. */
const WIKI_TOOLKIT_NAME = 'wikis';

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
}

/**
 * The app's page recipe: the page owns its height and its scroll containers,
 * because the shell's <main> supplies neither and native scrollbars are
 * hidden app-wide — a column without `overflowY: 'auto'` could not scroll.
 */
const pageSx: SxProps<Theme> = { height: '100%', display: 'flex', flexDirection: 'column', minHeight: 0 };
const bodySx: SxProps<Theme> = {
  flex: 1,
  minHeight: 0,
  display: 'grid',
  gridTemplateColumns: { xs: 'minmax(0, 1fr)', md: '16rem minmax(0, 1fr)' },
  borderTopWidth: '0.0625rem',
  borderTopStyle: 'solid',
  borderTopColor: 'role.border',
};
const readerSx = { overflowY: 'auto', paddingY: 3, paddingX: { xs: 2, sm: 4 }, minWidth: 0 } as const;

/**
 * The chat is pinned to the OPEN wiki's own identifiers (`chatPinsFor`), never
 * to the toolkit's repository name: the override is a cache key, and a bare
 * repository name is a key nothing was indexed under.
 */
function chatTargetFor(
  projectId: string,
  toolkitId: string | undefined,
  settings: ToolkitSettings | undefined,
  open: WikiManifest | undefined,
): WikiChatTarget | null {
  if (toolkitId === undefined || settings === undefined) return null;
  return {
    projectId: Number(projectId),
    toolkitId: Number(toolkitId),
    toolkitName: WIKI_TOOLKIT_NAME,
    toolkitType: WIKI_TOOLKIT_NAME,
    settings,
    ...chatPinsFor(open),
    // The VERSION pin for an attachment: the open manifest's own id, so a
    // page attached to a question resolves against the version being read.
    ...(open?.wiki_version_id ? { wikiVersionId: open.wiki_version_id } : {}),
  };
}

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
  readonly onSearch: (() => void) | undefined;
}

/** The header's handlers: one per control the toolkit and the open wiki allow. */
function headerActions({ ws, hasToolkit, canSettings, canAsk, narrow, show, onSearch }: ActionsInput) {
  // Settings need the toolkit row as well as the toolkit: the save PUTs the whole row back.
  const pageId = ws.activePage?.id ?? null;
  const when = (allowed: boolean, run: () => void) => (allowed ? run : undefined);
  return {
    onSearch,
    onAsk: when(canAsk, () => {
      show('chat');
    }),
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

/** The workspace's surfaces: which overlay is open, the page in the editor, the chat's handed-over question. */
function useSurfaces() {
  const [overlay, setOverlay] = useState<Overlay>(null);
  const [editing, setEditing] = useState<{ pageKey: string; markdown: string } | null>(null);
  const [edited, setEdited] = useState<{ pageKey: string; at: Date } | undefined>(undefined);
  const [chatDraft, setChatDraft] = useState<ChatDraft | null>(null);
  return { overlay, setOverlay, editing, setEditing, edited, setEdited, chatDraft, setChatDraft };
}

export function WikiWorkspace(props: WikiWorkspaceProps): React.JSX.Element {
  const { projectId, toolkitId, settings, toolkit } = props;
  const ws = useWikiWorkspace(props);
  // The pages a question can attach, titled as the tree shows them. A FAILED
  // page is left out (#3985): its object is empty, so attaching it would
  // ground an answer in a page it never saw. Memoised: the picker keys on it.
  const contextPages = useMemo(
    () => ws.tree.order.filter((page) => !page.failed).map((page) => ({ id: page.key, title: page.title })),
    [ws.tree],
  );
  const narrow = useMediaQuery((theme: Theme) => theme.breakpoints.down('md'));
  const compact = useMediaQuery((theme: Theme) => theme.breakpoints.down('sm'));
  const ui = useSurfaces();
  const run = useGenerationRun({ projectId, toolkitId, settings, hasWiki: hasWikiOf(ws) });
  const chatTarget = chatTargetFor(projectId, toolkitId, settings, ws.open);
  const search = useWorkspaceSearch(
    {
      projectId,
      wikiId: ws.open?.wiki_id,
      versionId: ws.selectedVersionId,
      tree: ws.tree,
      activePage: ws.activePage,
      slug: ws.slug,
      openPage: ws.openPage,
    },
    chatTarget === null
      ? undefined
      : (draft) => {
          ui.setChatDraft(draft);
          ui.setOverlay('chat');
        },
  );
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
    onSearch: search.available ? search.openSearch : undefined,
  });
  const card = <WikiGenerationCard run={run} />;

  return (
    <Box sx={pageSx} data-testid="wiki-workspace">
      <WikiWorkspaceHeader
        wiki={ws.open}
        tree={ws.tree}
        versions={ws.versions}
        selectedVersionId={ws.selectedVersionId}
        onSelectVersion={ws.selectVersion}
        actions={{ ...actions, compact, generate: <HeaderGenerate run={run} compact={compact} /> }}
      />
      <WikiReaderActions projectId={projectId} settings={settings} wiki={ws.open} newest={isNewestOpen(ws)} run={run}>
        <Box sx={bodySx}>
          {narrow || ws.open === undefined ? null : <TreeRail footer={card}>{tree}</TreeRail>}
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
        chatTarget={chatTarget}
        contextPages={contextPages}
        manifest={ws.open}
        editing={ui.editing}
        onCloseEditor={() => {
          ui.setEditing(null);
        }}
        onSaved={(pageKey) => {
          ui.setEdited({ pageKey, at: new Date() });
        }}
        chatDraft={ui.chatDraft}
        activePageKey={activePageKeyOf(ws)}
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

/** The open version is the wiki's newest: only its pages can be regenerated (issue 3994 L7). */
function isNewestOpen(ws: Workspace): boolean {
  return ws.versions[0]?.id === ws.selectedVersionId;
}

function activePageKeyOf(ws: Workspace): string | null {
  return ws.activePage?.key ?? null;
}

/** Unknown (`undefined`) until the listing loads: Generate then waits, see `useGenerationRun`. */
function hasWikiOf(ws: Workspace): boolean | undefined {
  return ws.data === undefined ? undefined : ws.open !== undefined;
}
