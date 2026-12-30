/**
 * A wiki page's blocks, rendered from the document model (issue 3986): text
 * with its citation markers as chips and its headings anchored, code with the
 * file it came from as a chip in its header, and diagrams through the
 * caller's `renderDiagram` (the reader adds the viewport and the quick fix).
 *
 * The page's sources go under its title — the H1, which the model keeps as a
 * block of its own — or first, for a page that has no title.
 */
import { memo, useMemo } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import type { parseWikiDocument } from '@/entities/wiki';
import { Markdown, type MarkdownHeadingAnchors } from '@/shared/ui/Markdown';
import { toneInk, toneSoftFill } from '@/shared/ui/status-chip';

import { partsToMarkdown, type CitationSource } from '../lib/citationMarkup';
import { WikiCitationChip } from './WikiCitationChip';

type WikiDocument = ReturnType<typeof parseWikiDocument>;
type Block = WikiDocument['blocks'][number];

/** The inline chip of `citationMarkup` (a `<cite>`): the status chip's measures, in theme roles. */
const citationSx = (theme: Theme) => ({
  '& cite': {
    ...theme.typography.labelSmall,
    display: 'inline-block',
    maxWidth: '100%',
    overflow: 'hidden',
    textOverflow: 'ellipsis',
    whiteSpace: 'nowrap',
    verticalAlign: 'middle',
    fontStyle: 'normal',
    paddingInline: theme.spacing(1),
    borderRadius: theme.vars.shape.radiusSm,
    background: theme.vars.palette.role.hover,
    color: theme.vars.palette.role.textMuted,
  },
  '& a:has(> cite)': { textDecoration: 'none', borderRadius: theme.vars.shape.radiusSm },
  // The soft fill and the word of the info tone (`shared/ui/status-chip/tone.ts`), as the chip above a code block has.
  '& a > cite': { background: toneSoftFill(theme, 'info'), color: toneInk(theme, 'info') },
  '& a:hover > cite': { textDecoration: 'underline' },
  '& a:has(> cite):focus-visible': {
    outline: `0.125rem solid ${theme.vars.palette.focus.ring}`,
    outlineOffset: '0.0625rem',
  },
});

const codeHeaderSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1, marginTop: 2, marginBottom: -1 };

/** A fence that no backtick run in the code can close early. */
function fenced(lang: string, code: string): string {
  const longest = Math.max(0, ...(code.match(/`+/g) ?? []).map((run) => run.length));
  const fence = '`'.repeat(Math.max(3, longest + 1));
  return `${fence}${lang}\n${code}\n${fence}`;
}

const TextBlock = memo(function TextBlock({
  block,
  wiki,
  linkFor,
  onAsk,
}: {
  readonly block: Extract<Block, { kind: 'text' }>;
  readonly wiki: CitationSource;
  readonly linkFor: (slug: string) => string;
  readonly onAsk: ((slug: string) => void) | undefined;
}): React.JSX.Element {
  const markdown = useMemo(() => partsToMarkdown(block.parts, wiki), [block.parts, wiki]);
  const anchors = useMemo<MarkdownHeadingAnchors>(
    () => ({ ids: block.slugs, linkFor, onAsk }),
    [block.slugs, linkFor, onAsk],
  );
  return (
    <Markdown headingAnchors={anchors} copyableCode sx={citationSx}>
      {markdown}
    </Markdown>
  );
});

function CodeBlock({
  block,
  wiki,
}: {
  readonly block: Extract<Block, { kind: 'code' }>;
  readonly wiki: CitationSource;
}): React.JSX.Element {
  return (
    <Box data-testid="wiki-code-block">
      {block.citation === undefined ? null : (
        <Box sx={codeHeaderSx} data-testid="wiki-code-source">
          <WikiCitationChip citation={block.citation} wiki={wiki} />
        </Box>
      )}
      <Markdown copyableCode>{fenced(block.lang, block.code)}</Markdown>
    </Box>
  );
}

export interface WikiPageBlocksProps {
  readonly doc: WikiDocument;
  readonly wiki: CitationSource;
  /** The shareable link of a heading, for its "copy link" button. */
  readonly linkFor: (slug: string) => string;
  /** A ```mermaid block, by its position among the page's blocks. */
  readonly renderDiagram: (code: string, position: number) => React.ReactNode;
  /** Shown under the page title. */
  readonly sources: React.ReactNode;
  /** A heading's "Ask" action (issue 3990); no action without it. */
  readonly onAskSection?: ((slug: string) => void) | undefined;
}

/** The block the page's sources follow: the title's, or none (they go first). */
function titleBlock(doc: WikiDocument): number {
  const title = doc.headings[0];
  if (title?.depth !== 1) return -1;
  return doc.blocks.findIndex((block) => block.kind === 'text' && block.slugs[0] === title.slug);
}

export function WikiPageBlocks({
  doc,
  wiki,
  linkFor,
  renderDiagram,
  sources,
  onAskSection,
}: WikiPageBlocksProps): React.JSX.Element {
  const after = titleBlock(doc);
  return (
    <>
      {after < 0 ? sources : null}
      {doc.blocks.map((block, position) => {
        // Blocks have no identity of their own; a page is re-parsed on every
        // change and position is what tells two identical blocks apart.
        const key = `${block.kind}-${String(position)}`;
        const rendered =
          block.kind === 'text' ? (
            <TextBlock key={key} block={block} wiki={wiki} linkFor={linkFor} onAsk={onAskSection} />
          ) : block.kind === 'code' ? (
            <CodeBlock key={key} block={block} wiki={wiki} />
          ) : (
            <Box key={key}>{renderDiagram(block.code, position)}</Box>
          );
        return position === after ? (
          <Box key={key} data-testid="wiki-page-title-block">
            {rendered}
            {sources}
          </Box>
        ) : (
          rendered
        );
      })}
    </>
  );
}
