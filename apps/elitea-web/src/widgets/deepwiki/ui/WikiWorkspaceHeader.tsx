/**
 * The DeepWiki workspace header (issue 3984): the wiki's title, the REAL meta
 * line from the manifest, the version picker, and the actions.
 *
 *   <wiki title>                     [Search ⌘K] [Ask] [Generate wiki|▾] ⋮
 *   owner/repo · main@1a2b3c4d · Generated 3 hours ago · 24 pages (1 failed)  Version ▾
 *
 * The legacy header was wrong twice: its "Last indexed" was always today, and
 * its "5/5" chip counted free generation slots, not pages. The slots are a
 * sentence in the Generate button's popover (issue 3989), and nowhere else.
 */
import { formatDistanceToNow } from 'date-fns';

import ForumOutlinedIcon from '@mui/icons-material/ForumOutlined';
import MenuIcon from '@mui/icons-material/Menu';
import SearchIcon from '@mui/icons-material/Search';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import type { SxProps, Theme } from '@mui/material/styles';

import type { WikiManifest } from '@/entities/wiki';
import { shortSha, type versionOptions, type WikiTree } from '@/features/wiki-browser';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { PageHeader } from '@/shared/ui/page-frame';

import { WikiHeaderMenu, type WikiHeaderMenuActions } from './WikiHeaderMenu';
import { WikiVersionControls } from './WikiVersionControls';

type VersionOption = ReturnType<typeof versionOptions>[number];

/** The header's controls. An absent handler hides its control. */
interface WikiHeaderActions extends WikiHeaderMenuActions {
  readonly onAsk?: (() => void) | undefined;
  /** Opens the wiki search (issue 3988); ⌘K does the same. */
  readonly onSearch?: (() => void) | undefined;
  /** The Generate split button (issue 3989), composed by the workspace. */
  readonly generate?: React.ReactNode;
  /** Narrow screens: the page tree is a drawer opened from here. */
  readonly onOpenTree?: (() => void) | undefined;
  /** Phones: Ask and Generate as icons. */
  readonly compact: boolean;
}

export interface WikiWorkspaceHeaderProps {
  /** The project the versions are read from, for "Compare with…" (issue 3994 L2). */
  readonly projectId: string;
  readonly wiki: WikiManifest | undefined;
  readonly tree: WikiTree;
  readonly versions: readonly VersionOption[];
  readonly selectedVersionId: string | undefined;
  readonly onSelectVersion: (wiki: WikiManifest) => void;
  readonly actions: WikiHeaderActions;
}

const headerSx: SxProps<Theme> = {
  flexShrink: 0,
  display: 'flex',
  alignItems: 'flex-start',
  gap: 1,
  paddingTop: 2,
  paddingX: 3,
  paddingBottom: 1.5,
};
const actionsSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1 };
const metaSx: SxProps<Theme> = { display: 'inline-flex', alignItems: 'center', flexWrap: 'wrap', columnGap: 1 };

/** `Generated about 3 hours ago`, or nothing for a manifest with no readable time. */
function generatedPart(createdAt: string | undefined): string | null {
  const ms = createdAt === undefined ? Number.NaN : Date.parse(createdAt);
  if (Number.isNaN(ms)) return null;
  return t('deepwiki.header.generated', 'Generated {{when}}', { when: formatDistanceToNow(ms, { addSuffix: true }) });
}

function pagesPart(tree: WikiTree): string {
  const pages = tree.order.filter((page) => !page.overview);
  const failed = pages.filter((page) => page.failed).length;
  const count = pages.length;
  const total =
    count === 1 ? t('deepwiki.header.onePage', '1 page') : t('deepwiki.header.pages', '{{count}} pages', { count });
  return failed === 0 ? total : t('deepwiki.header.withFailed', '{{total}} ({{failed}} failed)', { total, failed });
}

/** `repo · branch@sha8 · Generated … · N pages (k failed)`: only the parts the manifest has. */
function metaLine(wiki: WikiManifest, tree: WikiTree): string {
  const sha = shortSha(wiki);
  const branch = wiki.branch ?? '';
  const ref = branch !== '' && sha !== '' ? `${branch}@${sha}` : branch || sha;
  return [wiki.repository ?? '', ref, generatedPart(wiki.created_at) ?? '', pagesPart(tree)]
    .filter((part) => part !== '')
    .join(' · ');
}

function AskAction({ onAsk, compact }: Pick<WikiHeaderActions, 'onAsk' | 'compact'>): React.JSX.Element | null {
  if (onAsk === undefined) return null;
  // The name carries the whole sentence; the visible word is part of it.
  const label = t('deepwiki.openChat', 'Ask about this repository');
  return compact ? (
    <IconButton color="tertiary" aria-label={label} onClick={onAsk} data-testid="wiki-ask">
      <ForumOutlinedIcon fontSize="small" />
    </IconButton>
  ) : (
    <BaseBtn variant="secondary" size="small" aria-label={label} onClick={onAsk} data-testid="wiki-ask">
      {t('deepwiki.header.ask', 'Ask')}
    </BaseBtn>
  );
}

function SearchAction({ onSearch, compact }: Pick<WikiHeaderActions, 'onSearch' | 'compact'>): React.JSX.Element | null {
  if (onSearch === undefined) return null;
  const label = t('deepwiki.search.title', 'Search this wiki');
  const common = { 'aria-label': label, 'aria-keyshortcuts': 'Meta+K Control+K', onClick: onSearch, 'data-testid': 'wiki-search-open' };
  return compact ? (
    <IconButton color="tertiary" {...common}>
      <SearchIcon fontSize="small" />
    </IconButton>
  ) : (
    <BaseBtn variant="tertiary" size="small" startIcon={<SearchIcon fontSize="small" />} {...common}>
      {t('deepwiki.header.search', 'Search')}
    </BaseBtn>
  );
}

export function WikiWorkspaceHeader({
  projectId,
  wiki,
  tree,
  versions,
  selectedVersionId,
  onSelectVersion,
  actions,
}: WikiWorkspaceHeaderProps): React.JSX.Element {
  const title = wiki?.wiki_title || wiki?.wiki_id || t('deepwiki.title', 'Wiki');
  const subtitle =
    wiki === undefined ? null : (
      <Box component="span" sx={metaSx}>
        <span data-testid="wiki-header-meta">{metaLine(wiki, tree)}</span>
        <WikiVersionControls
          projectId={projectId}
          versions={versions}
          selectedVersionId={selectedVersionId}
          onSelectVersion={onSelectVersion}
        />
      </Box>
    );
  return (
    <Box sx={headerSx} data-testid="wiki-header">
      {actions.onOpenTree === undefined ? null : (
        <IconButton
          color="tertiary"
          aria-label={t('deepwiki.tree.open', 'Show pages')}
          onClick={actions.onOpenTree}
          data-testid="wiki-tree-toggle"
        >
          <MenuIcon fontSize="small" />
        </IconButton>
      )}
      <Box sx={{ flex: 1, minWidth: 0 }}>
        <PageHeader
          title={<span data-testid="wiki-header-title">{title}</span>}
          subtitle={subtitle}
          actions={
            <Box sx={actionsSx}>
              <SearchAction onSearch={actions.onSearch} compact={actions.compact} />
              <AskAction onAsk={actions.onAsk} compact={actions.compact} />
              {actions.generate}
              <WikiHeaderMenu {...actions} />
            </Box>
          }
        />
      </Box>
    </Box>
  );
}
