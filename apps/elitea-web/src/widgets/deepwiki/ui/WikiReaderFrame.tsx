/**
 * The frame around one wiki page (issue 3984): the `Section › Page`
 * breadcrumb and the edit action above it, previous and next in reading order
 * below it, and the scroll to a deep link's heading.
 *
 * Rendering the page itself — mermaid, the quick fix, citations — is the
 * reader's (`WikiPageReader`; its redesign is W2, issue 3986).
 */
import { useRef } from 'react';

import ChevronLeftIcon from '@mui/icons-material/ChevronLeft';
import ChevronRightIcon from '@mui/icons-material/ChevronRight';
import EditOutlinedIcon from '@mui/icons-material/EditOutlined';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import type { WikiManifest } from '@/entities/wiki';
import { neighbours, WikiPageView, type WikiTree, type WikiTreePage } from '@/features/wiki-browser';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import { useHeadingAnchors } from '../lib/useHeadingAnchors';
import { WikiPageReader } from './WikiPageReader';

export interface WikiReaderFrameProps {
  readonly projectId: string;
  readonly wiki: WikiManifest;
  readonly tree: WikiTree;
  readonly page: WikiTreePage;
  readonly slug: string | null;
  readonly onOpen: (page: WikiTreePage) => void;
  readonly onEdit: (pageKey: string, markdown: string) => void;
}

const topSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1, marginBottom: 1 };
const crumbSx: SxProps<Theme> = { flex: 1, minWidth: 0, color: 'role.textMuted' };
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

function AnchoredReader({
  projectId,
  pageKey,
  markdown,
  slug,
}: {
  readonly projectId: string;
  readonly pageKey: string;
  readonly markdown: string;
  readonly slug: string | null;
}): React.JSX.Element {
  const ref = useRef<HTMLDivElement>(null);
  useHeadingAnchors(ref, pageKey, markdown, slug);
  return (
    <Box ref={ref}>
      <WikiPageReader projectId={projectId} pageKey={pageKey} markdown={markdown} />
    </Box>
  );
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

export function WikiReaderFrame({
  projectId,
  wiki,
  tree,
  page,
  slug,
  onOpen,
  onEdit,
}: WikiReaderFrameProps): React.JSX.Element {
  const section = sectionTitle(tree, page);
  return (
    <Box component="article" data-testid="wiki-reader" data-page-id={page.id}>
      <WikiPageView
        projectId={projectId}
        wiki={wiki}
        page={page.key}
        renderContent={(markdown, pageKey) => (
          <>
            <Box sx={topSx}>
              <Typography variant="bodySmall" sx={crumbSx} noWrap data-testid="wiki-breadcrumb">
                {section === '' ? pageTitle(page) : `${section} › ${pageTitle(page)}`}
              </Typography>
              <IconButton
                color="tertiary"
                aria-label={t('deepwiki.editor.open', 'Edit page')}
                onClick={() => {
                  onEdit(pageKey, markdown);
                }}
                data-testid="wiki-page-edit"
              >
                <EditOutlinedIcon fontSize="small" />
              </IconButton>
            </Box>
            <AnchoredReader projectId={projectId} pageKey={pageKey} markdown={markdown} slug={slug} />
          </>
        )}
      />
      <Pager tree={tree} page={page} onOpen={onOpen} />
    </Box>
  );
}
