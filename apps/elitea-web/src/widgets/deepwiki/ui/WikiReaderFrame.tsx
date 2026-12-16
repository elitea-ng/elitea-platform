/**
 * The frame around one wiki page (issue 3984): the `Section › Page`
 * breadcrumb and the edit action above it, previous and next in reading order
 * below it, and the scroll to a deep link's heading.
 *
 * THE EDIT ACTION IS ALWAYS THERE (issue 3986), on a page without headings
 * too, and `e` opens it; after a save the row says when the page was edited.
 *
 * Rendering the page itself — mermaid, the quick fix, citations, the table of
 * contents — is the reader's (`WikiPageReader`).
 */
import { useCallback, useEffect, useRef } from 'react';

import { formatDistanceToNow } from 'date-fns';

import ChevronLeftIcon from '@mui/icons-material/ChevronLeft';
import ChevronRightIcon from '@mui/icons-material/ChevronRight';
import EditOutlinedIcon from '@mui/icons-material/EditOutlined';
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { wikiPageObjectKey, type WikiManifest } from '@/entities/wiki';
import {
  isTypingTarget,
  neighbours,
  WikiPageView,
  wikiLinkUrl,
  type WikiTree,
  type WikiTreePage,
} from '@/features/wiki-browser';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { StatusChip } from '@/shared/ui/status-chip';

import { wikiPageOfHref } from '../lib/citationMarkup';
import { useHeadingAnchors } from '../lib/useHeadingAnchors';
import { WikiPageReader } from './WikiPageReader';

export interface WikiReaderFrameProps {
  readonly projectId: string;
  readonly wiki: WikiManifest;
  readonly tree: WikiTree;
  readonly page: WikiTreePage;
  readonly slug: string | null;
  readonly onOpen: (page: WikiTreePage, slug?: string | null) => void;
  readonly onEdit: (pageKey: string, markdown: string) => void;
  /** The page last saved from the editor in this session, and when. */
  readonly edited?: { readonly pageKey: string; readonly at: Date } | undefined;
}

const topSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1, marginBottom: 1 };
const crumbSx: SxProps<Theme> = { flex: 1, minWidth: 0, color: 'role.textMuted' };
const errorSx: SxProps<Theme> = (theme: Theme) => ({
  margin: 0,
  marginTop: 1,
  whiteSpace: 'pre-wrap',
  fontFamily: theme.typography.fontFamilyMono,
});
const pagerSx: SxProps<Theme> = {
  display: 'flex',
  justifyContent: 'space-between',
  gap: 2,
  marginTop: 4,
  paddingTop: 2,
  borderTopWidth: '0.0625rem',
  borderTopStyle: 'solid',
  borderTopColor: 'role.border',
};

function sectionTitle(tree: WikiTree, page: WikiTreePage): string {
  if (page.sectionId === null) return '';
  return tree.sections.find((section) => section.id === page.sectionId)?.title ?? '';
}

function pageTitle(page: WikiTreePage): string {
  return page.overview ? t('deepwiki.tree.overview', 'Overview') : page.title;
}

/** The page in the tree a `<wiki_page: …>` chip names: by id, manifest key or title. */
function treePageNamed(tree: WikiTree, name: string): WikiTreePage | undefined {
  const wanted = name.trim().toLowerCase();
  return tree.order.find(
    (page) => page.id.toLowerCase() === wanted || page.key.toLowerCase() === wanted || page.title.toLowerCase() === wanted,
  );
}

interface AnchoredReaderProps {
  readonly projectId: string;
  readonly wiki: WikiManifest;
  readonly tree: WikiTree;
  readonly page: WikiTreePage;
  readonly pageKey: string;
  readonly markdown: string;
  readonly slug: string | null;
  readonly onOpen: WikiReaderFrameProps['onOpen'];
}

/**
 * A chip that names another wiki page opens it here, not by reloading the app.
 * Delegated from the page, because the chips are sanitised HTML rather than
 * React elements; they are links, so the keyboard reaches them as links.
 */
function useWikiPageChips(
  ref: React.RefObject<HTMLElement | null>,
  tree: WikiTree,
  onOpen: WikiReaderFrameProps['onOpen'],
): void {
  const latest = useRef({ tree, onOpen });
  latest.current = { tree, onOpen };
  useEffect(() => {
    const root = ref.current;
    if (root === null) return;
    const onClick = (event: MouseEvent) => {
      const chip = event.target instanceof Element ? event.target.closest('a[href^="?page="]') : null;
      const link = chip === null ? null : wikiPageOfHref(chip.getAttribute('href') ?? '');
      const target = link === null ? undefined : treePageNamed(latest.current.tree, link.page);
      if (link === null || target === undefined) return;
      event.preventDefault();
      latest.current.onOpen(target, link.slug);
    };
    root.addEventListener('click', onClick);
    return () => {
      root.removeEventListener('click', onClick);
    };
  }, [ref]);
}

function AnchoredReader({ projectId, wiki, tree, page, pageKey, markdown, slug, onOpen }: AnchoredReaderProps) {
  const ref = useRef<HTMLDivElement>(null);
  useHeadingAnchors(ref, pageKey, markdown, slug);
  useWikiPageChips(ref, tree, onOpen);
  const pageId = page.id;
  const linkFor = useCallback((heading: string) => wikiLinkUrl(window.location.href, { page: pageId, slug: heading }), [pageId]);
  return (
    <Box ref={ref}>
      <WikiPageReader
        projectId={projectId}
        pageKey={pageKey}
        markdown={markdown}
        wiki={wiki}
        linkFor={linkFor}
        onSelectSlug={(heading) => {
          onOpen(page, heading);
        }}
      />
    </Box>
  );
}

/** `e` opens the editor, anywhere on the page except where the user types. */
function useEditKey(onEdit: () => void): void {
  const latest = useRef(onEdit);
  latest.current = onEdit;
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== 'e' || event.metaKey || event.ctrlKey || event.altKey || isTypingTarget(event.target)) return;
      // A dialog over the page (the editor itself, a fix review) keeps its keys.
      if (event.target instanceof Element && event.target.closest('[role="dialog"]') !== null) return;
      event.preventDefault();
      latest.current();
    };
    window.addEventListener('keydown', onKey);
    return () => {
      window.removeEventListener('keydown', onKey);
    };
  }, []);
}

function Pager({
  tree,
  page,
  onOpen,
}: Pick<WikiReaderFrameProps, 'tree' | 'page' | 'onOpen'>): React.JSX.Element | null {
  const { previous, next } = neighbours(tree, page.id);
  if (previous === null && next === null) return null;
  return (
    <Box component="nav" aria-label={t('deepwiki.pager.label', 'Wiki pages')} sx={pagerSx}>
      {previous === null ? (
        <span />
      ) : (
        <BaseBtn
          variant="tertiary"
          size="small"
          startIcon={<ChevronLeftIcon fontSize="small" />}
          onClick={() => {
            onOpen(previous);
          }}
          data-testid="wiki-page-previous"
        >
          {t('deepwiki.pager.previous', 'Previous: {{title}}', { title: pageTitle(previous) })}
        </BaseBtn>
      )}
      {next === null ? null : (
        <BaseBtn
          variant="tertiary"
          size="small"
          endIcon={<ChevronRightIcon fontSize="small" />}
          onClick={() => {
            onOpen(next);
          }}
          data-testid="wiki-page-next"
        >
          {t('deepwiki.pager.next', 'Next: {{title}}', { title: pageTitle(next) })}
        </BaseBtn>
      )}
    </Box>
  );
}

/**
 * The error a v3 manifest records for a page that failed (issue 3985), if it
 * carries one. A v2 manifest lists keys only, so it never does.
 */
function failedPageError(wiki: WikiManifest, key: string): string | null {
  const pages: readonly unknown[] = wiki.pages ?? [];
  for (const entry of pages) {
    if (typeof entry !== 'object' || entry === null) continue;
    const { key: entryKey, error } = entry as { key?: unknown; error?: unknown };
    if (entryKey === key && typeof error === 'string' && error.trim() !== '') return error;
  }
  return null;
}

function FailedPage({ error }: { readonly error: string | null }): React.JSX.Element {
  return (
    <Alert severity="warning" data-testid="wiki-page-failed">
      {t('deepwiki.page.failedToGenerate', 'This page failed to generate.')}
      {error === null ? null : (
        <Typography component="pre" variant="bodySmall" sx={errorSx} data-testid="wiki-page-failed-error">
          {error}
        </Typography>
      )}
    </Alert>
  );
}

function PageTop({
  crumb,
  editedAt,
  onEdit,
}: {
  readonly crumb: string;
  readonly editedAt: Date | undefined;
  readonly onEdit: () => void;
}): React.JSX.Element {
  useEditKey(onEdit);
  return (
    <Box sx={topSx}>
      <Typography variant="bodySmall" sx={crumbSx} noWrap data-testid="wiki-breadcrumb">
        {crumb}
      </Typography>
      {editedAt === undefined ? null : (
        <StatusChip
          tone="success"
          label={t('deepwiki.editor.edited', 'Edited {{when}}', { when: formatDistanceToNow(editedAt, { addSuffix: true }) })}
          data-testid="wiki-page-edited"
        />
      )}
      <IconButton
        color="tertiary"
        aria-label={t('deepwiki.editor.open', 'Edit page')}
        aria-keyshortcuts="e"
        onClick={onEdit}
        data-testid="wiki-page-edit"
      >
        <EditOutlinedIcon fontSize="small" />
      </IconButton>
    </Box>
  );
}

export function WikiReaderFrame({
  projectId,
  wiki,
  tree,
  page,
  slug,
  onOpen,
  onEdit,
  edited,
}: WikiReaderFrameProps): React.JSX.Element {
  const section = sectionTitle(tree, page);
  const crumb = section === '' ? pageTitle(page) : `${section} › ${pageTitle(page)}`;
  if (page.failed) {
    // Not fetched: the engine wrote no body. The edit action stays, to write one.
    const pageKey = wikiPageObjectKey(wiki.wiki_id ?? '', page.key);
    return (
      <Box component="article" data-testid="wiki-reader" data-page-id={page.id}>
        <PageTop
          crumb={crumb}
          editedAt={edited?.pageKey === pageKey ? edited.at : undefined}
          onEdit={() => {
            onEdit(pageKey, '');
          }}
        />
        <FailedPage error={failedPageError(wiki, page.key)} />
        <Pager tree={tree} page={page} onOpen={onOpen} />
      </Box>
    );
  }
  return (
    <Box component="article" data-testid="wiki-reader" data-page-id={page.id}>
      <WikiPageView
        projectId={projectId}
        wiki={wiki}
        page={page.key}
        renderContent={(markdown, pageKey) => (
          <>
            <PageTop
              crumb={crumb}
              editedAt={edited?.pageKey === pageKey ? edited.at : undefined}
              onEdit={() => {
                onEdit(pageKey, markdown);
              }}
            />
            <AnchoredReader
              projectId={projectId}
              wiki={wiki}
              tree={tree}
              page={page}
              pageKey={pageKey}
              markdown={markdown}
              slug={slug}
              onOpen={onOpen}
            />
          </>
        )}
      />
      <Pager tree={tree} page={page} onOpen={onOpen} />
    </Box>
  );
}
