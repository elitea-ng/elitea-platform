/**
 * The visible way into the command palette (issue 4202): a row at the head of
 * the nav that opens it, with the shortcut beside it. Mod+K and `/` are the
 * keyboard ways, and a keyboard-only or screen-reader user has this one too.
 */
import type { ReactNode } from 'react';

import SearchIcon from '@mui/icons-material/Search';
import Box from '@mui/material/Box';
import ButtonBase from '@mui/material/ButtonBase';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import type { Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

import { focusRing } from './AdminNavChrome';
import { paletteModLabel } from './AdminPalette';

export interface AdminNavSearchButtonProps {
  readonly collapsed: boolean;
  readonly onOpen: () => void;
}

export function AdminNavSearchButton({ collapsed, onOpen }: AdminNavSearchButtonProps): ReactNode {
  const label = t('pages.admin.palette.button', 'Search');
  const shortcut = `${paletteModLabel()}K`;
  return (
    <Tooltip title={collapsed ? `${label} ${shortcut}` : ''} placement="right" enterDelay={500} enterNextDelay={500}>
      <ButtonBase
        data-testid="admin-nav-search"
        // The accessible name is the visible text (WCAG 2.5.3, axe
        // label-content-name-mismatch): the expanded row names itself from its
        // own content, "Search" and the shortcut; only the collapsed rail, which
        // shows the icon alone, carries a label.
        aria-label={collapsed ? label : undefined}
        aria-keyshortcuts="Control+K Meta+K"
        aria-haspopup="dialog"
        onClick={onOpen}
        sx={(theme: Theme) => ({
          padding: 1,
          height: '2rem',
          width: '100%',
          display: 'flex',
          alignItems: 'center',
          flexGrow: 0,
          flexShrink: 0,
          borderRadius: theme.vars.shape.radiusMd,
          boxSizing: 'border-box',
          justifyContent: collapsed ? 'center' : 'flex-start',
          color: theme.vars.palette.text.metrics,
          '&:hover': { background: theme.vars.palette.background.button.drawerMenu.hover },
          ...focusRing(theme),
        })}
      >
        <Box sx={{ display: 'flex', width: '1rem', height: '1rem', marginRight: collapsed ? 0 : 1 }}>
          <SearchIcon aria-hidden sx={{ width: '1rem', height: '1rem' }} />
        </Box>
        {collapsed ? null : (
          <>
            <Typography variant="labelSmall" sx={{ color: 'inherit', flex: 1, whiteSpace: 'nowrap' }}>
              {label}
            </Typography>
            <Typography variant="labelSmall" sx={{ color: 'role.textMuted', whiteSpace: 'nowrap' }}>
              {shortcut}
            </Typography>
          </>
        )}
      </ButtonBase>
    </Tooltip>
  );
}
