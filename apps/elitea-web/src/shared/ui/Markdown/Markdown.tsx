import type { ReactNode } from 'react';
import { memo, useMemo } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';
import { marked, type MarkedToken } from 'marked';

import { combineSx } from '../lib/combineSx';
import { spokenOverlapWithin, stampTokenPositions, type SpokenRange } from '../lib/spokenRange';
import { splitStreamingMarkdown } from '../lib/streamingMarkdown';
import { Token } from '../Token';

/** @public shared/ui component API — consumed once a features/widgets/pages caller exists (none does yet in this pass). */
export interface MarkdownProps {
  children: string;
  /** When `false`, literal HTML written in `children` is dropped instead of rendered. Defaults to `true`. */
  renderHtml?: boolean;
  sx?: SxProps<Theme>;
  'data-testid'?: string;
  /**
   * The word currently being read aloud, as an offset range into `children`
   * (issue #625 item 1). Omit while text-to-speech is idle — nothing
   * highlights. Only the TOP-LEVEL token whose span contains it highlights;
   * see `isPlainTextToken` for which token types support it.
   */
  spokenRange?: SpokenRange | undefined;
  /**
   * Give every fenced code block a copy button that puts the block's raw
   * text on the clipboard (issue #3969). Off by default: without it a code
   * block is the plain `<pre><code>` it always was.
   */
  copyableCode?: boolean;
}

function tokenSpokenSlice(
  spokenRange: SpokenRange | undefined,
  startPos: number,
  rawLength: number,
): SpokenRange | undefined {
  const overlap = spokenOverlapWithin(spokenRange, startPos, rawLength);
  return overlap ? { start: startPos + overlap.start, end: startPos + overlap.end } : undefined;
}

interface MemoizedTokenProps {
  readonly token: MarkedToken;
  readonly renderHtml: boolean;
  readonly startPos: number;
  readonly tokenSpokenRange: SpokenRange | undefined;
  readonly copyableCode: boolean;
}

const MemoizedToken = memo(
  function MemoizedToken({ token, renderHtml, startPos, tokenSpokenRange, copyableCode }: MemoizedTokenProps): ReactNode {
    return (
      <Token
        token={token}
        renderHtml={renderHtml}
        spokenRange={tokenSpokenRange}
        startPos={startPos}
        copyableCode={copyableCode}
      />
    );
  },
  (prev, next) =>
    prev.renderHtml === next.renderHtml &&
    prev.copyableCode === next.copyableCode &&
    prev.startPos === next.startPos &&
    prev.token.type === next.token.type &&
    prev.token.raw === next.token.raw &&
    prev.tokenSpokenRange?.start === next.tokenSpokenRange?.start &&
    prev.tokenSpokenRange?.end === next.tokenSpokenRange?.end,
);

interface BlocksProps {
  readonly source: string;
  readonly renderHtml: boolean;
  readonly spokenRange: SpokenRange | undefined;
  readonly copyableCode: boolean;
}

const CompletedMarkdownBlocks = memo(function CompletedMarkdownBlocks({
  source,
  renderHtml,
  spokenRange,
  copyableCode,
}: BlocksProps): ReactNode {
  const stamped = useMemo(
    () => (source ? stampTokenPositions(marked.lexer(source) as MarkedToken[]) : []),
    [source],
  );
  if (stamped.length === 0) return null;
  return stamped.map(({ token, startPos }) => (
    <MemoizedToken
      key={startPos}
      token={token}
      renderHtml={renderHtml}
      startPos={startPos}
      tokenSpokenRange={tokenSpokenSlice(spokenRange, startPos, token.raw.length)}
      copyableCode={copyableCode}
    />
  ));
});

function TrailingMarkdownBlock({
  source,
  baseOffset,
  renderHtml,
  spokenRange,
  copyableCode,
}: BlocksProps & { readonly baseOffset: number }): ReactNode {
  const stamped = useMemo(
    () => (source ? stampTokenPositions(marked.lexer(source) as MarkedToken[]) : []),
    [source],
  );
  if (stamped.length === 0) return null;
  return stamped.map(({ token, startPos }) => {
    const absStart = baseOffset + startPos;
    return (
      <Token
        key={absStart}
        token={token}
        renderHtml={renderHtml}
        spokenRange={tokenSpokenSlice(spokenRange, absStart, token.raw.length)}
        startPos={absStart}
        copyableCode={copyableCode}
      />
    );
  });
}

/**
 * Lexes `children` into a `marked` block-token tree and renders each token
 * through `Token`, splitting completed leading blocks from the trailing live
 * streaming block so streaming 4KB+ responses avoid $O(M^2)$ re-lexing and
 * re-sanitization of prior blocks. Every rendered HTML leaf still passes
 * through `DefaultMarkdown` -> `sanitizeMarkdownHtml` (DOMPurify).
 *
 * `whiteSpace: 'pre-wrap'` cascading to every descendant (matching the
 * baseline's `Markdown.jsx` container styles exactly) is what makes a
 * single source newline read as a visual line break WITHOUT marked's
 * `breaks: true` option converting it to a literal `<br>` — this app
 * renders live-streaming AI responses where the raw text arrives
 * incrementally, and rewriting `\n` to `<br>` server-side-style would fight
 * that streaming re-render.
 */
export function Markdown({
  children,
  renderHtml = true,
  sx,
  'data-testid': dataTestId,
  spokenRange,
  copyableCode = false,
}: MarkdownProps): ReactNode {
  const { completedSource, trailingSource } = useMemo(
    () => splitStreamingMarkdown(children),
    [children],
  );
  const completedSpokenRange = useMemo(
    () => (spokenRange && spokenRange.start < completedSource.length ? spokenRange : undefined),
    [completedSource.length, spokenRange],
  );
  const trailingSpokenRange = useMemo(
    () => (spokenRange && spokenRange.end > completedSource.length ? spokenRange : undefined),
    [completedSource.length, spokenRange],
  );

  return (
    <Box
      data-testid={dataTestId}
      sx={combineSx(
        {
          // Long-form prose (typography spec §1): `bodyMedium` size, inherited,
          // at a 1.6 unitless leading that `p` and `li` inherit. Markdown
          // headings keep their own variant's leading.
          lineHeight: 1.6,
          whiteSpace: 'pre-wrap',
          '& *': { whiteSpace: 'inherit' },
          '& pre, & code': { whiteSpace: 'pre-wrap' },
          '& p': { margin: '0 0 0.8em' },
          '& p:last-child': { marginBottom: 0 },
        },
        sx,
      )}
    >
      <CompletedMarkdownBlocks
        source={completedSource}
        renderHtml={renderHtml}
        spokenRange={completedSpokenRange}
        copyableCode={copyableCode}
      />
      <TrailingMarkdownBlock
        source={trailingSource}
        baseOffset={completedSource.length}
        renderHtml={renderHtml}
        spokenRange={trailingSpokenRange}
        copyableCode={copyableCode}
      />
    </Box>
  );
}
