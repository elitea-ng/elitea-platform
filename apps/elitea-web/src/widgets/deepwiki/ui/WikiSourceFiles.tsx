/**
 * "Relevant source files (N)" under the page title (issue 3986): the distinct
 * files the page cites, in order of first citation, each a chip that opens
 * the file on the code host at the wiki's commit. Collapsed by default; a page
 * that cites nothing shows nothing.
 */
import { useId, useState } from 'react';

import ExpandMoreIcon from '@mui/icons-material/ExpandMore';
import Box from '@mui/material/Box';
import Collapse from '@mui/material/Collapse';
import type { SxProps, Theme } from '@mui/material/styles';

import type { parseWikiDocument } from '@/entities/wiki';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import type { CitationSource } from '../lib/citationMarkup';
import { WikiCitationChip } from './WikiCitationChip';

type PageSource = ReturnType<typeof parseWikiDocument>['pageSources'][number];

const listSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', gap: 1, paddingY: 1, listStyle: 'none', margin: 0, paddingInlineStart: 0 };

function iconSx(open: boolean): SxProps<Theme> {
  return { transform: open ? 'rotate(180deg)' : 'none' };
}

export function WikiSourceFiles({
  sources,
  wiki,
}: {
  readonly sources: readonly PageSource[];
  readonly wiki: CitationSource;
}): React.JSX.Element | null {
  const [open, setOpen] = useState(false);
  const listId = useId();
  if (sources.length === 0) return null;
  return (
    <Box sx={{ marginBottom: 2 }} data-testid="wiki-source-files">
      <BaseBtn
        variant="tertiary"
        size="small"
        aria-expanded={open}
        aria-controls={listId}
        endIcon={<ExpandMoreIcon fontSize="small" sx={iconSx(open)} />}
        onClick={() => {
          setOpen((value) => !value);
        }}
        data-testid="wiki-source-files-toggle"
      >
        {t('deepwiki.sources.title', 'Relevant source files ({{count}})', { count: sources.length })}
      </BaseBtn>
      <Collapse in={open}>
        <Box component="ul" id={listId} sx={listSx}>
          {sources.map((source) => (
            <Box component="li" key={`${source.source}:${source.path}`} sx={{ maxWidth: '100%' }}>
              <WikiCitationChip citation={{ kind: 'file', source: source.source, path: source.path }} wiki={wiki} />
            </Box>
          ))}
        </Box>
      </Collapse>
    </Box>
  );
}
