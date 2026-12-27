/**
 * An answer of the console assistant on the screen: the parts `blocksOf` read
 * (`./answerContainment`), each drawn by a fixed element. There is no
 * `dangerouslySetInnerHTML` and no `img`, `iframe` or `style` of the answer
 * here: the only address an element of an answer can carry is the `href` of a
 * link to a page of the console.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Link from '@mui/material/Link';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { blocksOf, type Block, type Inline } from './answerContainment';
import { knownConsoleRoutes } from './knownRoutes';

interface AnswerViewProps {
  readonly text: string;
  /** Opens a page of the console in this window, so the panel stays open. */
  readonly onNavigate: (to: string) => void;
}

function note(inline: Inline): string {
  if (inline.kind === 'image') {
    return inline.alt === ''
      ? t('pages.admin.assistant.answer.image', 'Image not shown')
      : t('pages.admin.assistant.answer.imageAlt', 'Image not shown: {{alt}}', { alt: inline.alt });
  }
  return t('pages.admin.assistant.answer.embedded', 'Embedded content not shown');
}

function InlineView({
  inline,
  onNavigate,
}: {
  readonly inline: Inline;
  readonly onNavigate: (to: string) => void;
}): ReactNode {
  switch (inline.kind) {
    case 'text':
      return inline.text;
    case 'strong':
      return <strong>{inline.text}</strong>;
    case 'code':
      return (
        <Box component="code" sx={{ fontFamily: 'monospace', overflowWrap: 'anywhere' }}>
          {inline.text}
        </Box>
      );
    case 'link':
      return (
        <Link
          href={inline.to}
          onClick={(event) => {
            if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey) return;
            event.preventDefault();
            onNavigate(inline.to);
          }}
        >
          {inline.label}
        </Link>
      );
    case 'image':
    case 'embedded':
      return (
        <Box component="em" data-testid="assistant-answer-note">
          [{note(inline)}]
        </Box>
      );
  }
}

function Inlines({
  inlines,
  onNavigate,
}: {
  readonly inlines: readonly Inline[];
  readonly onNavigate: (to: string) => void;
}): ReactNode {
  return inlines.map((inline, index) => <InlineView key={index} inline={inline} onNavigate={onNavigate} />);
}

function BlockView({
  block,
  onNavigate,
}: {
  readonly block: Block;
  readonly onNavigate: (to: string) => void;
}): ReactNode {
  switch (block.kind) {
    case 'heading':
      return (
        <Typography variant="headingSmall" component="p">
          <Inlines inlines={block.inlines} onNavigate={onNavigate} />
        </Typography>
      );
    case 'paragraph':
      return (
        <Typography variant="bodyMedium" component="p" sx={{ overflowWrap: 'anywhere', whiteSpace: 'pre-wrap' }}>
          <Inlines inlines={block.inlines} onNavigate={onNavigate} />
        </Typography>
      );
    case 'list':
      return (
        <Box component={block.ordered ? 'ol' : 'ul'} sx={{ margin: 0, paddingInlineStart: 3 }}>
          {block.items.map((item, index) => (
            <Typography key={index} variant="bodyMedium" component="li" sx={{ overflowWrap: 'anywhere' }}>
              <Inlines inlines={item} onNavigate={onNavigate} />
            </Typography>
          ))}
        </Box>
      );
    case 'code':
      return (
        <Box component="pre" sx={{ margin: 0, overflowX: 'auto', fontFamily: 'monospace', fontSize: 'inherit' }}>
          {block.text}
        </Box>
      );
  }
}

export function AnswerView({ text, onNavigate }: AnswerViewProps): ReactNode {
  const blocks = blocksOf(text, knownConsoleRoutes());
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }} data-testid="assistant-answer">
      {blocks.map((block, index) => (
        <BlockView key={index} block={block} onNavigate={onNavigate} />
      ))}
    </Box>
  );
}
