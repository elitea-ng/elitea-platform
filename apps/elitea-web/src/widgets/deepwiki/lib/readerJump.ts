/**
 * A search result opened in the reader (issue 3988): the heading it lands on
 * flashes, and the searched words stay highlighted in the page.
 */
import { keyframes, type SxProps, type Theme } from '@mui/material/styles';

import { FLASH_ATTRIBUTE } from './useHeadingAnchors';
import { TERM_HIGHLIGHT } from './useTermHighlight';

/**
 * Marks the reader's page: ⌘K pressed inside it scopes Ask to that page. A
 * product attribute, not a test id, so the scope never depends on test hooks.
 */
export const READER_ATTRIBUTE = 'data-wiki-reader';

/** A search result opened in the reader; the nonce makes choosing it again a new jump. */
export interface ReaderJump {
  readonly nonce: number;
  readonly words: readonly string[];
}

const flashIn = keyframes`
  from { background-color: var(--wiki-flash); }
  to { background-color: transparent; }
`;

/** The flash on a heading reached from search, and the searched words' highlight (issue 3988). */
export const anchoredSx: SxProps<Theme> = (theme: Theme) => ({
  '--wiki-flash': theme.vars.palette.role.selected,
  [`& [${FLASH_ATTRIBUTE}]`]: {
    animation: `${flashIn} 1.5s ease-out`,
    borderRadius: theme.vars.shape.radiusSm,
    '@media (prefers-reduced-motion: reduce)': { animation: 'none' },
  },
  [`& ::highlight(${TERM_HIGHLIGHT})`]: {
    backgroundColor: theme.vars.palette.role.selected,
    color: theme.vars.palette.role.text,
  },
});

