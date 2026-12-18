/**
 * A cited source as a chip (issue 3986): above a code block, and in the
 * page's "Relevant source files". Inside page text the same chip is written as
 * HTML (`citationMarkup`), because text renders through `Markdown`.
 *
 * The chip is the status family's (`StatusChip`, ADR-0062): code in the info
 * tone, a document in the neutral one. With a link it opens the code host at
 * the wiki's commit in a new tab; without one it is a plain label. Where the
 * reader offers the code peek (issue 3994 L1) a plain click opens the cited
 * range there instead; a modified click still opens the code host.
 */
import CodeOutlinedIcon from '@mui/icons-material/CodeOutlined';
import DescriptionOutlinedIcon from '@mui/icons-material/DescriptionOutlined';
import Box from '@mui/material/Box';
import Link from '@mui/material/Link';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { StatusChip } from '@/shared/ui/status-chip';

import { citationHref, citationLabel, type CitationSource, type WikiCitation } from '../lib/citationMarkup';
import { useReaderActions } from '../model/readerActions';

const linkSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'inline-flex',
  maxWidth: '100%',
  borderRadius: theme.vars.shape.radiusLg,
  '&:focus-visible': { outline: `0.125rem solid ${theme.vars.palette.focus.ring}`, outlineOffset: '0.125rem' },
});

/** A click the browser keeps: another button, or a modifier (a new tab opens the code host). */
function isBrowserClick(event: React.MouseEvent): boolean {
  return event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey;
}

export function WikiCitationChip({
  citation,
  wiki,
}: {
  readonly citation: WikiCitation;
  readonly wiki: CitationSource;
}): React.JSX.Element {
  const label = citationLabel(citation);
  const href = citationHref(citation, wiki);
  const { peek } = useReaderActions();
  const document = citation.kind === 'file' && citation.source === 'document';
  const chip = (
    <StatusChip
      variant="chip"
      tone={document ? 'neutral' : 'info'}
      icon={document ? <DescriptionOutlinedIcon /> : <CodeOutlinedIcon />}
      label={href === null ? label : `${label} ↗`}
    />
  );
  if (href === null) {
    return (
      <Box component="span" sx={{ display: 'inline-flex', maxWidth: '100%' }} title={label} data-testid="wiki-citation-chip">
        {chip}
      </Box>
    );
  }
  return (
    <Link
      href={href}
      target="_blank"
      rel="noopener noreferrer"
      underline="none"
      sx={linkSx}
      title={t('deepwiki.citation.open', 'Open {{source}} on the code host', { source: label })}
      onClick={(event: React.MouseEvent) => {
        if (peek === undefined || isBrowserClick(event)) return;
        event.preventDefault();
        peek(citation);
      }}
      data-testid="wiki-citation-chip"
    >
      {chip}
    </Link>
  );
}
