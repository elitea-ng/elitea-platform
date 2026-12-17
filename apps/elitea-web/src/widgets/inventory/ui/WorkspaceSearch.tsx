/**
 * The header's controls (#3972): one search for the whole workspace, Share
 * and Refresh.
 *
 * ONE SEARCH. It seeds the graph canvas (`get_subgraph` from its hits) and
 * narrows the entity list (`search_graph`), because both answer "show me the
 * part of the graph about X". It SUBMITS rather than filtering as you type:
 * every keystroke would be an invocation on the engine.
 *
 * SHARE copies the URL, which holds the whole view (`lib/inventoryView.ts`).
 * REFRESH drops every cached read of this inventory, so the next view reads
 * the graph again.
 */
import { useEffect, useState } from 'react';

import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import TextField from '@mui/material/TextField';
import Tooltip from '@mui/material/Tooltip';
import type { SxProps, Theme } from '@mui/material/styles';
import LinkIcon from '@mui/icons-material/Link';
import RefreshIcon from '@mui/icons-material/Refresh';

import { t } from '@/shared/i18n';
import { tryCopyToClipboard } from '@/shared/lib/clipboard';
import { BaseBtn } from '@/shared/ui/BaseBtn';

const formSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1, flexWrap: 'wrap' };
const inputSx: SxProps<Theme> = (theme) => ({ minWidth: theme.spacing(28) });

export interface WorkspaceSearchProps {
  readonly query: string;
  readonly onSearch: (query: string) => void;
  readonly onRefresh: () => void;
}

export function WorkspaceSearch({ query, onSearch, onRefresh }: WorkspaceSearchProps): React.JSX.Element {
  // The typed text is LOCAL until it is submitted, and follows the URL when
  // the URL moves (Back, a shared link).
  const [draft, setDraft] = useState(query);
  const [copied, setCopied] = useState(false);
  useEffect(() => {
    setDraft(query);
  }, [query]);

  const shareLabel = copied
    ? t('inventory.header.linkCopied', 'Link copied')
    : t('inventory.header.share', 'Copy a link to this view');
  return (
    <Box
      component="search"
      data-testid="inventory-search"
>
      <Box
        component="form"
        sx={formSx}
        onSubmit={(event) => {
          event.preventDefault();
          onSearch(draft.trim());
        }}
      >
      <TextField
        size="small"
        sx={inputSx}
        value={draft}
        label={t('inventory.graph.search', 'Search entities')}
        slotProps={{ htmlInput: { 'data-testid': 'inventory-search-input' } }}
        onChange={(event) => {
          setDraft(event.target.value);
        }}
      />
      <BaseBtn variant="secondary" size="small" type="submit" data-testid="inventory-search-submit">
        {t('inventory.graph.searchAction', 'Search')}
      </BaseBtn>
      <Tooltip title={shareLabel}>
        <IconButton
          size="small"
          aria-label={shareLabel}
          data-testid="inventory-share"
          onClick={() => {
            void tryCopyToClipboard(window.location.href).then(setCopied);
          }}
        >
          <LinkIcon fontSize="small" />
        </IconButton>
      </Tooltip>
      <Tooltip title={t('inventory.header.refresh', 'Read the graph again')}>
        <IconButton
          size="small"
          aria-label={t('inventory.header.refresh', 'Read the graph again')}
          data-testid="inventory-refresh"
          onClick={onRefresh}
        >
          <RefreshIcon fontSize="small" />
        </IconButton>
      </Tooltip>
      </Box>
    </Box>
  );
}
