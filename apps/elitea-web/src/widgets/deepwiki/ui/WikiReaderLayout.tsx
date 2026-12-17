/**
 * The page and its "On this page" (issue 3986).
 *
 *   ┌──────────────────────────────────┬──────────────┐
 *   │ # Title                          │ On this page │
 *   │ Relevant source files (4) ▾      │ │ Overview    │
 *   │ …                                │ │ Routing     │
 *   └──────────────────────────────────┴──────────────┘
 *
 * From 1200px the contents is a rail beside the page, held in view while the
 * page scrolls; below that it is the "On this page ▾" menu above the page.
 * The text keeps a reading measure of about 72 characters.
 */
import { useCallback, useMemo, useRef } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';
import useMediaQuery from '@mui/material/useMediaQuery';

import type { parseWikiDocument } from '@/entities/wiki';

import type { CitationSource } from '../lib/citationMarkup';
import { headingIn } from '../lib/useHeadingAnchors';
import { useScrollSpy } from '../lib/useScrollSpy';
import { WikiPageBlocks } from './WikiPageBlocks';
import { WikiSourceFiles } from './WikiSourceFiles';
import { tocEntries, WikiTocMenu, WikiTocRail } from './WikiToc';

type WikiDocument = ReturnType<typeof parseWikiDocument>;

const gridSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'grid',
  gridTemplateColumns: `minmax(0, 1fr) ${theme.spacing(28)}`,
  columnGap: theme.spacing(4),
  alignItems: 'start',
});
const articleSx: SxProps<Theme> = { maxWidth: '72ch', minWidth: 0 };
const railSx: SxProps<Theme> = {
  position: 'sticky',
  top: 0,
  maxHeight: '100vh',
  overflowY: 'auto',
  paddingY: 1,
};
const menuSx: SxProps<Theme> = { display: 'flex', justifyContent: 'flex-end', marginBottom: 1 };

export interface WikiReaderLayoutProps {
  readonly doc: WikiDocument;
  readonly wiki: CitationSource;
  readonly linkFor: (slug: string) => string;
  readonly onSelectSlug?: ((slug: string) => void) | undefined;
  readonly renderDiagram: (code: string, position: number) => React.ReactNode;
}

export function WikiReaderLayout({ doc, wiki, linkFor, onSelectSlug, renderDiagram }: WikiReaderLayoutProps): React.JSX.Element {
  const wide = useMediaQuery((theme: Theme) => theme.breakpoints.up('lg'));
  const entries = useMemo(() => tocEntries(doc.headings), [doc.headings]);
  const slugs = useMemo(() => entries.map((entry) => entry.slug), [entries]);
  const articleRef = useRef<HTMLDivElement>(null);
  const [active, setActive] = useScrollSpy(articleRef, slugs);
  const select = useCallback(
    (slug: string) => {
      const root = articleRef.current;
      const heading = root === null ? null : headingIn(root, slug);
      if (typeof heading?.scrollIntoView === 'function') heading.scrollIntoView({ block: 'start' });
      setActive(slug);
      onSelectSlug?.(slug);
    },
    [onSelectSlug, setActive],
  );

  const article = (
    <Box ref={articleRef} sx={articleSx} data-testid="wiki-page-article">
      {wide ? null : (
        <Box sx={menuSx}>
          <WikiTocMenu entries={entries} active={active} onSelect={select} />
        </Box>
      )}
      <WikiPageBlocks
        doc={doc}
        wiki={wiki}
        linkFor={linkFor}
        renderDiagram={renderDiagram}
        sources={<WikiSourceFiles sources={doc.pageSources} wiki={wiki} />}
      />
    </Box>
  );
  if (!wide) return article;
  return (
    <Box sx={gridSx}>
      {article}
      <Box sx={railSx}>
        <WikiTocRail entries={entries} active={active} onSelect={select} />
      </Box>
    </Box>
  );
}
