/**
 * The DeepWiki workspace (issue 3984): a header, the page tree on the left,
 * the page in the middle; generation, settings, chat and delete one click away
 * without pushing the page down.
 *
 *   ┌──────────────────────────────────────────────────────────────┐
 *   │ <wiki title>                          [Ask] [Generate] ⋮     │
 *   │ owner/repo · main@1a2b3c4d · Generated … · 24 pages  Version │
 *   ├──────────────┬───────────────────────────────────────────────┤
 *   │ [Filter]     │ Section › Page                         [✎]    │
 *   │ ▾ Section A  │ …                                              │
 *   │   • Page ●   │ ‹ Previous: X                 Next: Y ›        │
 *   └──────────────┴───────────────────────────────────────────────┘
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
import { WikiEmptyState, WikiPageTree, wikiLinkUrl, type WikiLink, type WikiTreePage } from '@/features/wiki-browser';
import { t } from '@/shared/i18n';
import { tryCopyToClipboard } from '@/shared/lib/clipboard';
import { AnimatedLoadingText } from '@/shared/ui/AnimatedLoadingText';
import { BannerMessage } from '@/shared/ui/BannerMessage';
import { NoResultsMessage } from '@/shared/ui/NoResultsMessage';

import type { WikiChatTarget } from '../api/wikiChatApi';
import { createGenerationStorage } from '../lib/generationStorage';
import { useWikiWorkspace, type WikiLinkChange } from '../model/useWikiWorkspace';
import { DeleteWikiDialog } from './DeleteWikiDialog';
import { WikiReaderFrame } from './WikiReaderFrame';
import { WikiWorkspaceHeader } from './WikiWorkspaceHeader';
import { GenerationArea, TreeDrawer, WorkspaceDrawers, type Overlay } from './WikiWorkspaceParts';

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
const railSx: SxProps<Theme> = {
  overflowY: 'auto',
  paddingY: 2,
  paddingX: 1.5,
  borderRightWidth: '0.0625rem',
  borderRightStyle: 'solid',
  borderRightColor: 'role.border',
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

/**
 * Whether the generation panel is shown. It opens by itself when there is no
 * wiki yet (Generate is then the only thing to do) and when a run was stored
 * before a reload (its progress is what the user came back for), and once
 * open it stays open until the user closes it: a run that completes must not
 * hide its own log.
 */
function useGenerateOpen(projectId: string, toolkitId: string | undefined, hasWiki: boolean | undefined) {
  const [open, setOpen] = useState(
    () => toolkitId !== undefined && createGenerationStorage(projectId, toolkitId).load() !== null,
  );
  const [opened, setOpened] = useState(open);
  if (hasWiki === false && !opened) {
    setOpened(true);
    setOpen(true);
  }
  return [open, setOpen] as const;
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
}

/** The middle column: the listing's state, the empty states, the delete outcome, and the page. */
function ReaderColumn({ projectId, ws, fullWidth, deleteOpen, onCloseDelete, onOpen, onEdit, edited }: ReaderColumnProps) {
  const { open, activePage } = ws;
  return (
    <Box sx={fullWidth ? [readerSx, { gridColumn: '1 / -1' }] : readerSx} data-testid="wiki-reader-column">
      <ListingStatus pending={ws.query.isPending} failed={ws.query.isError} />
      {ws.data !== undefined && open === undefined ? (
        <WikiEmptyState otherWikisExist={ws.data.allWikis.length > 0} />
      ) : null}
      {open === undefined ? null : (
        <DeleteWikiDialog
          projectId={projectId}
          wiki={open}
          open={deleteOpen}
          onClose={onCloseDelete}
          onDeleted={ws.forgetVersion}
        />
      )}
      {open !== undefined && activePage === null ? (
        <Box data-testid="wiki-page-none">
          <NoResultsMessage
            title={t('deepwiki.page.noneTitle', 'No pages')}
            description={t('deepwiki.page.none', 'This wiki records no pages.')}
          />
        </Box>
      ) : null}
      {open !== undefined && activePage !== null ? (
        <WikiReaderFrame
          projectId={projectId}
          wiki={open}
          tree={ws.tree}
          page={activePage}
          slug={ws.slug}
          onOpen={onOpen}
          onEdit={onEdit}
          edited={edited}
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
  readonly toggleGenerate: () => void;
}

/** The header's handlers: one per control the toolkit and the open wiki allow. */
function headerActions({ ws, hasToolkit, canSettings, canAsk, narrow, show, toggleGenerate }: ActionsInput) {
  // Settings need the toolkit row as well as the toolkit: the save PUTs the whole row back.
  const pageId = ws.activePage?.id ?? null;
  const when = (allowed: boolean, run: () => void) => (allowed ? run : undefined);
  return {
    onAsk: when(canAsk, () => {
      show('chat');
    }),
    onGenerate: when(hasToolkit, toggleGenerate),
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
  const [overlay, setOverlay] = useState<Overlay>(null);
  const [editing, setEditing] = useState<{ pageKey: string; markdown: string } | null>(null);
  const [edited, setEdited] = useState<{ pageKey: string; at: Date } | undefined>(undefined);
  const hasWiki = hasWikiOf(ws);
  const [generateOpen, setGenerateOpen] = useGenerateOpen(projectId, toolkitId, hasWiki);
  const chatTarget = chatTargetFor(projectId, toolkitId, settings, ws.open);
  const close = () => {
    setOverlay(null);
  };
  const openPage = (page: WikiTreePage, slug: string | null = null) => {
    setOverlay((current) => (current === 'tree' ? null : current));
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
    show: setOverlay,
    toggleGenerate: () => {
      setGenerateOpen((value) => !value);
    },
  });

  return (
    <Box sx={pageSx} data-testid="wiki-workspace">
      <WikiWorkspaceHeader
        wiki={ws.open}
        tree={ws.tree}
        versions={ws.versions}
        selectedVersionId={ws.selectedVersionId}
        onSelectVersion={ws.selectVersion}
        actions={{ ...actions, compact, generateOpen }}
      />
      <GenerationArea
        projectId={projectId}
        toolkitId={toolkitId}
        settings={settings}
        hasWiki={hasWiki}
        open={generateOpen}
      />
      <Box sx={bodySx}>
        {narrow || ws.open === undefined ? null : <Box sx={railSx}>{tree}</Box>}
        <ReaderColumn
          projectId={projectId}
          ws={ws}
          fullWidth={ws.open === undefined && !narrow}
          deleteOpen={overlay === 'delete'}
          onCloseDelete={close}
          onOpen={openPage}
          onEdit={(pageKey, markdown) => {
            setEditing({ pageKey, markdown });
          }}
          edited={edited}
        />
      </Box>
      {narrow ? (
        <TreeDrawer open={overlay === 'tree'} onClose={close}>
          {tree}
        </TreeDrawer>
      ) : null}
      <WorkspaceDrawers
        projectId={projectId}
        toolkitId={toolkitId}
        settings={settings}
        toolkit={toolkit}
        overlay={overlay}
        onClose={close}
        chatTarget={chatTarget}
        contextPages={contextPages}
        manifest={ws.open}
        editing={editing}
        onCloseEditor={() => {
          setEditing(null);
        }}
        onSaved={(pageKey) => {
          setEdited({ pageKey, at: new Date() });
        }}
      />
    </Box>
  );
}


/** Unknown (`undefined`) until the listing loads, see `WikiGenerationPanel`'s `hasWiki`. */
function hasWikiOf(ws: Workspace): boolean | undefined {
  return ws.data === undefined ? undefined : ws.open !== undefined;
}
