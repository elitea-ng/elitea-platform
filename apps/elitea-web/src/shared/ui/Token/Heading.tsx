/**
 * A markdown heading, with an optional anchor (issue 3986).
 *
 * OFF BY DEFAULT, AND THE OFF PATH IS THE OLD MARKUP: a heading without an
 * `anchor` is the same `Typography` it always was — no id, no button — so a
 * `Markdown` consumer that does not opt in renders unchanged.
 *
 * With an anchor the heading gets the id (assigned by the CALLER, who sees the
 * whole document; a run of markdown cannot number a page's headings itself),
 * and, when the caller gives a link, a "copy link" button that shows on hover
 * and whenever focus is inside the heading, so a keyboard user reaches it too.
 */
import type { ReactNode } from 'react';
import { useEffect, useRef, useState } from 'react';

import CheckIcon from '@mui/icons-material/Check';
import ForumOutlinedIcon from '@mui/icons-material/ForumOutlined';
import LinkIcon from '@mui/icons-material/Link';
import IconButton from '@mui/material/IconButton';
import type { Theme } from '@mui/material/styles';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { handleCopy } from '@/shared/lib/clipboard';

import { DefaultMarkdown } from '../DefaultMarkdown';

/** A heading's anchor: its id, the URL "copy link" copies, and its "Ask" action (no button without one). */
export interface HeadingAnchor {
  readonly id: string;
  readonly link?: string | undefined;
  readonly onAsk?: ((id: string) => void) | undefined;
}

const HEADING_VARIANT = {
  1: 'headingLarge',
  2: 'headingMedium',
} as const;

/** Depth 3-6 collapse to `headingSmall` — the theme has three heading rungs, the baseline's CSS had six. */
function headingVariant(depth: number): 'headingLarge' | 'headingMedium' | 'headingSmall' {
  return HEADING_VARIANT[depth as 1 | 2] ?? 'headingSmall';
}

function headingTag(depth: number): 'h1' | 'h2' | 'h3' | 'h4' | 'h5' | 'h6' {
  const clamped = Math.min(Math.max(Math.trunc(depth), 1), 6);
  return `h${clamped}` as 'h1' | 'h2' | 'h3' | 'h4' | 'h5' | 'h6';
}

function headingSx(theme: Theme) {
  return {
    borderBottom: `0.0625rem solid ${theme.vars.palette.border.lines}`,
    paddingBottom: '0.4em',
    marginTop: '1.2em',
    marginBottom: '0.4em',
  };
}

/** The anchored heading: room above it when scrolled to, and the copy button revealed on hover or focus. */
function anchoredSx(theme: Theme) {
  return {
    ...headingSx(theme),
    scrollMarginTop: theme.spacing(2),
    '& [data-heading-copy]': { opacity: 0, marginInlineStart: theme.spacing(0.5), color: theme.vars.palette.role.textMuted },
    // The actions sit in a zero-height box on the heading's line: a button
    // taller than the line (an H1's icon inherits its size) must not make the
    // heading taller than its text (issue 3990: each heading grew by 28px).
    '& [data-heading-actions]': { display: 'inline-flex', alignItems: 'center', height: 0, verticalAlign: 'middle' },
    '&:hover [data-heading-copy], &:focus-within [data-heading-copy]': { opacity: 1 },
  };
}

const COPIED_RESET_MS = 2000;

/** "Ask" about this section (issue 3990): shown with the copy button, on hover or focus. */
function AskButton({ id, onAsk }: { readonly id: string; readonly onAsk: (id: string) => void }): ReactNode {
  const label = t('shared.ui.markdown.askHeading', 'Ask about this section');
  return (
    <Tooltip title={label}>
      <IconButton
        size="small"
        aria-label={label}
        data-heading-copy=""
        data-testid="markdown-heading-ask"
        onClick={() => {
          onAsk(id);
        }}
      >
        <ForumOutlinedIcon fontSize="inherit" />
      </IconButton>
    </Tooltip>
  );
}

function CopyLinkButton({ link }: { readonly link: string }): ReactNode {
  const [copied, setCopied] = useState(false);
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  useEffect(
    () => () => {
      if (timer.current !== null) clearTimeout(timer.current);
    },
    [],
  );
  const label = copied
    ? t('shared.ui.markdown.linkCopied', 'Link copied')
    : t('shared.ui.markdown.copyHeadingLink', 'Copy link to this section');
  return (
    <Tooltip title={label}>
      <IconButton
        size="small"
        aria-label={label}
        data-heading-copy=""
        data-testid="markdown-heading-copy-link"
        onClick={() => {
          handleCopy(link)
            .then(() => {
              setCopied(true);
              if (timer.current !== null) clearTimeout(timer.current);
              timer.current = setTimeout(() => {
                setCopied(false);
              }, COPIED_RESET_MS);
            })
            .catch(() => {
              // Nothing was copied, so the button does not say it was.
            });
        }}
      >
        {copied ? <CheckIcon fontSize="inherit" /> : <LinkIcon fontSize="inherit" />}
      </IconButton>
    </Tooltip>
  );
}

export function Heading({
  depth,
  text,
  renderHtml,
  anchor,
}: {
  readonly depth: number;
  readonly text: string;
  readonly renderHtml: boolean;
  readonly anchor?: HeadingAnchor | undefined;
}): ReactNode {
  const content = (
    <DefaultMarkdown
      markdown={text}
      inline
      renderHtml={renderHtml}
    />
  );
  if (anchor === undefined) {
    return (
      <Typography
        component={headingTag(depth)}
        variant={headingVariant(depth)}
        sx={headingSx}
      >
        {content}
      </Typography>
    );
  }
  return (
    <Typography
      component={headingTag(depth)}
      variant={headingVariant(depth)}
      sx={anchoredSx}
      id={anchor.id}
    >
      {content}
      {anchor.link === undefined && anchor.onAsk === undefined ? null : (
        <span data-heading-actions="">
          {anchor.link === undefined ? null : <CopyLinkButton link={anchor.link} />}
          {anchor.onAsk === undefined ? null : <AskButton id={anchor.id} onAsk={anchor.onAsk} />}
        </span>
      )}
    </Typography>
  );
}
