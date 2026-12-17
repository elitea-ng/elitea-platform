/**
 * The comparison's pages (issue 3994 L2): what the newer version added,
 * removed and changed, each a button that shows its diff. Pages both versions
 * have word for word are counted in the summary, not listed.
 */
import Box from '@mui/material/Box';
import ButtonBase from '@mui/material/ButtonBase';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import type { PageStatus } from '../lib/compareVersions';
import type { ComparedPage } from '../model/useVersionCompare';

export interface ComparePageListProps {
  readonly pages: readonly ComparedPage[];
  readonly selectedId: string | null;
  readonly onSelect: (id: string) => void;
}

const listSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  gap: 0.5,
  maxHeight: '14rem',
  overflowY: 'auto',
  margin: 0,
  padding: 0,
  listStyle: 'none',
};

function rowSx(active: boolean): SxProps<Theme> {
  return (theme: Theme) => ({
    width: '100%',
    display: 'flex',
    justifyContent: 'space-between',
    gap: 1,
    paddingX: 1,
    paddingY: 0.5,
    textAlign: 'start',
    borderRadius: theme.vars.shape.radiusSm,
    color: theme.vars.palette.role.text,
    backgroundColor: active ? theme.vars.palette.role.selected : 'transparent',
    '&:hover': { backgroundColor: active ? theme.vars.palette.role.selected : theme.vars.palette.role.hover },
    '&:focus-visible': { outline: `0.125rem solid ${theme.vars.palette.role.primary}`, outlineOffset: '-0.125rem' },
  });
}

/** The word a status is shown as; `unchanged` is never listed. */
function statusLabel(status: PageStatus): string {
  switch (status) {
    case 'added':
      return t('deepwiki.compare.added', 'Added');
    case 'removed':
      return t('deepwiki.compare.removed', 'Removed');
    case 'changed':
      return t('deepwiki.compare.changed', 'Changed');
    case 'unreadable':
      return t('deepwiki.compare.unreadable', 'Could not be read');
    case 'pending':
      return t('deepwiki.compare.pending', 'Comparing…');
    case 'unchanged':
      return t('deepwiki.compare.unchanged', 'Unchanged');
  }
}

const STATUS_COLOR: Record<PageStatus, string> = {
  added: 'role.success',
  removed: 'role.danger',
  changed: 'role.warning',
  unreadable: 'role.textMuted',
  pending: 'role.textMuted',
  unchanged: 'role.textMuted',
};

export function ComparePageList({ pages, selectedId, onSelect }: ComparePageListProps): React.JSX.Element | null {
  const listed = pages.filter((page) => page.status !== 'unchanged' && page.status !== 'pending');
  if (listed.length === 0) return null;
  return (
    <Box component="ul" sx={listSx} aria-label={t('deepwiki.compare.pages', 'Pages that differ')} data-testid="wiki-compare-pages">
      {listed.map((page) => (
        <Box component="li" key={page.id}>
          <ButtonBase
            sx={rowSx(page.id === selectedId)}
            aria-current={page.id === selectedId ? 'true' : undefined}
            data-testid="wiki-compare-page"
            data-page-id={page.id}
            data-status={page.status}
            onClick={() => {
              onSelect(page.id);
            }}
          >
            <Typography variant="bodyMedium" noWrap sx={{ minWidth: 0 }}>
              {page.title}
            </Typography>
            <Typography variant="labelSmall" sx={{ color: STATUS_COLOR[page.status], flexShrink: 0 }}>
              {statusLabel(page.status)}
            </Typography>
          </ButtonBase>
        </Box>
      ))}
    </Box>
  );
}
