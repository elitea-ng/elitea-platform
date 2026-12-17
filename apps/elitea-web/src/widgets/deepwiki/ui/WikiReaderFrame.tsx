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
import { useCallback, useEffect, useMemo, useRef } from 'react';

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
import { currentLocale, t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { StatusChip } from '@/shared/ui/status-chip';

import { wikiPageOfHref } from '../lib/citationMarkup';
import { pageSuggestedQuestions } from '../lib/suggestedQuestions';
import { useCodePeekChips } from '../lib/useCodePeekChips';
import { useHeadingAnchors } from '../lib/useHeadingAnchors';
import { useTermHighlight } from '../lib/useTermHighlight';
import { anchoredSx, READER_ATTRIBUTE, type ReaderJump } from '../lib/readerJump';
import { RegeneratePageButton } from './RegeneratePageButton';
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
  /** A jump from the search palette (issue 3988): flash the heading, highlight the words. */
  readonly jump?: ReaderJump | undefined;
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
  readonly jump: ReaderJump | undefined;
}

const NO_WORDS: readonly string[] = [];

/** A click the browser should keep: another button, or a modifier (new tab, new window, download). */
function isBrowserClick(event: MouseEvent): boolean {
  return event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey;
}

/**
 * A chip that names another wiki page opens it here, not by reloading the app.
 * Delegated from the page, because the chips are sanitised HTML rather than
 * React elements; they are links, so the keyboard reaches them as links.
 *
 * A modified click is the browser's (a new tab opens the same `?page=` link).
 * A chip naming a page this wiki does not have goes nowhere: following its
 * href would reload the app onto a page that is not there.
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
      if (event.defaultPrevented || isBrowserClick(event)) return;
      const chip = event.target instanceof Element ? event.target.closest('a[href^="?page="]') : null;
      if (chip === null) return;
      event.preventDefault();
      const link = wikiPageOfHref(chip.getAttribute('href') ?? '');
      const target = link === null ? undefined : treePageNamed(latest.current.tree, link.page);
      if (link !== null && target !== undefined) latest.current.onOpen(target, link.slug);
    };
    root.addEventListener('click', onClick);
    return () => {
      root.removeEventListener('click', onClick);
    };
  }, [ref]);
}

function AnchoredReader({ projectId, wiki, tree, page, pageKey, markdown, slug, onOpen, jump }: AnchoredReaderProps) {
  const ref = useRef<HTMLDivElement>(null);
  useHeadingAnchors(ref, pageKey, markdown, slug, jump?.nonce ?? null);
  useTermHighlight(ref, jump?.words ?? NO_WORDS, markdown);
  useWikiPageChips(ref, tree, onOpen);
  useCodePeekChips(ref, markdown, wiki);
  const pageId = page.id;
  const linkFor = useCallback((heading: string) => wikiLinkUrl(window.location.href, { page: pageId, slug: heading }), [pageId]);
  // The manifest entry is what the chat attaches for a page scope (issue 3990).
  const askPage = useMemo(() => ({ pageKey: page.key, page: pageTitle(page) }), [page]);
  const questions = useMemo(() => pageSuggestedQuestions(wiki, page.key), [wiki, page.key]);
  return (
    <Box ref={ref} sx={anchoredSx}>
      <WikiPageReader
        projectId={projectId}
        pageKey={pageKey}
        markdown={markdown}
        wiki={wiki}
        linkFor={linkFor}
        askPage={askPage}
        questions={questions}
        onSelectSlug={(heading) => {
          onOpen(page, heading);
        }}
      />
    </Box>
  );
}

/**
 * Whether a key pressed with focus on `target` is the reader's: focus on
 * nothing (the body) or inside the reader. Focus anywhere else — a menu, a
 * drawer, the tree, a dialog, all portaled outside the reader — keeps its
 * keys, so `e` there type-ahead-selects or does nothing rather than editing.
 */
function isReaderTarget(target: EventTarget | null, reader: HTMLElement | null): boolean {
  if (!(target instanceof Node) || reader === null) return false;
  const { body, documentElement } = reader.ownerDocument;
  if (target === body || target === documentElement) return true;
  if (!reader.contains(target)) return false;
  // A dialog inside the reader (a fix review rendered in place) keeps its keys too.
  return !(target instanceof Element && target.closest('[role="dialog"]') !== null);
}

/** `e` opens the editor, from the reader or with nothing focused, except where the user types. */
function useEditKey(reader: React.RefObject<HTMLElement | null>, onEdit: () => void): void {
  const latest = useRef(onEdit);
  latest.current = onEdit;
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== 'e' || event.metaKey || event.ctrlKey || event.altKey || isTypingTarget(event.target)) return;
      if (!isReaderTarget(event.target, reader.current)) return;
      event.preventDefault();
      latest.current();
    };
    window.addEventListener('keydown', onKey);
    return () => {
      window.removeEventListener('keydown', onKey);
    };
  }, [reader]);
}

/**
 * When the page was saved, as a clock time in the app's language. Absolute,
 * not "2 minutes ago": a relative time would need a timer to stay true.
 */
function editedLabel(at: Date): string {
  const sameDay = at.toDateString() === new Date().toDateString();
  const when = new Intl.DateTimeFormat(currentLocale(), sameDay ? { timeStyle: 'short' } : { dateStyle: 'medium', timeStyle: 'short' }).format(at);
  return t('deepwiki.editor.edited', 'Edited {{when}}', { when });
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

function FailedPage({ error, pageKey }: { readonly error: string | null; readonly pageKey: string }): React.JSX.Element {
  return (
    <Alert severity="warning" data-testid="wiki-page-failed" action={<RegeneratePageButton pageKey={pageKey} failed />}>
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
  reader,
  crumb,
  pageKey,
  editedAt,
  onEdit,
}: {
  readonly reader: React.RefObject<HTMLElement | null>;
  readonly pageKey: string;
  readonly crumb: string;
  readonly editedAt: Date | undefined;
  readonly onEdit: () => void;
}): React.JSX.Element {
  useEditKey(reader, onEdit);
  return (
    <Box sx={topSx}>
      <Typography variant="bodySmall" sx={crumbSx} noWrap data-testid="wiki-breadcrumb">
        {crumb}
      </Typography>
      {editedAt === undefined ? null : (
        <StatusChip
          tone="success"
          label={editedLabel(editedAt)}
          data-testid="wiki-page-edited"
        />
      )}
      <RegeneratePageButton pageKey={pageKey} />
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
  jump,
}: WikiReaderFrameProps): React.JSX.Element {
  const section = sectionTitle(tree, page);
  const crumb = section === '' ? pageTitle(page) : `${section} › ${pageTitle(page)}`;
  const readerRef = useRef<HTMLElement>(null);
  if (page.failed) {
    // Not fetched: the engine wrote no body. The edit action stays, to write one.
    const pageKey = wikiPageObjectKey(wiki.wiki_id ?? '', page.key);
    return (
      <Box component="article" ref={readerRef} {...{ [READER_ATTRIBUTE]: '' }} data-testid="wiki-reader" data-page-id={page.id}>
        <PageTop
          reader={readerRef}
          crumb={crumb}
          pageKey={pageKey}
          editedAt={edited?.pageKey === pageKey ? edited.at : undefined}
          onEdit={() => {
            onEdit(pageKey, '');
          }}
        />
        <FailedPage error={failedPageError(wiki, page.key)} pageKey={pageKey} />
        <Pager tree={tree} page={page} onOpen={onOpen} />
      </Box>
    );
  }
  return (
    <Box component="article" ref={readerRef} {...{ [READER_ATTRIBUTE]: '' }} data-testid="wiki-reader" data-page-id={page.id}>
      <WikiPageView
        projectId={projectId}
        wiki={wiki}
        page={page.key}
        renderContent={(markdown, pageKey) => (
          <>
            <PageTop
              reader={readerRef}
              crumb={crumb}
              pageKey={pageKey}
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
              jump={jump}
            />
          </>
        )}
      />
      <Pager tree={tree} page={page} onOpen={onOpen} />
    </Box>
  );
}
