/**
 * The pinned "Open Kill switch" link at the foot of the menu, in every work
 * view, for a person whose capability document opens that page. It is a link
 * to the page and does nothing else: stopping an agent is still done on the
 * page, behind the page's own gate. Collapsed, it is a red icon with a tooltip
 * and the same accessible name.
 */
import type { ReactNode } from 'react';

import { Link } from '@tanstack/react-router';

import StopCircleOutlinedIcon from '@mui/icons-material/StopCircleOutlined';
import ListItemButton from '@mui/material/ListItemButton';
import ListItemIcon from '@mui/material/ListItemIcon';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import type { Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

import { focusRing } from './AdminNavChrome';

export const KILL_SWITCH_PATH = '/kill-switch';

export interface AdminNavKillSwitchProps {
  readonly collapsed: boolean;
  readonly active: boolean;
}

export function AdminNavKillSwitch({ collapsed, active }: AdminNavKillSwitchProps): ReactNode {
  const label = t('pages.admin.nav.openKillSwitch', 'Open Kill switch');
  return (
    <Tooltip title={collapsed ? label : ''} placement="right" enterDelay={500} enterNextDelay={500}>
      <ListItemButton
        component={Link}
        to={KILL_SWITCH_PATH}
        data-testid="admin-nav-open-kill-switch"
        aria-label={label}
        aria-current={active ? 'page' : undefined}
        sx={(theme: Theme) => ({
          margin: '0.5rem 0.75rem 0',
          padding: '0.5rem',
          height: '2rem',
          flexGrow: 0,
          flexShrink: 0,
          boxSizing: 'border-box',
          borderRadius: theme.vars.shape.radiusMd,
          border: `0.0625rem solid ${theme.vars.palette.role.danger}`,
          justifyContent: collapsed ? 'center' : 'flex-start',
          color: theme.vars.palette.role.danger,
          '&:hover': { background: theme.vars.palette.background.button.drawerMenu.hover },
          ...focusRing(theme),
        })}
      >
        <ListItemIcon
          sx={{ color: 'inherit', minWidth: '1rem', width: '1rem', height: '1rem', marginRight: collapsed ? 0 : '0.5rem' }}
        >
          <StopCircleOutlinedIcon sx={{ width: '1rem', height: '1rem' }} />
        </ListItemIcon>
        {collapsed ? null : (
          <Typography variant="labelSmall" sx={{ color: 'inherit', whiteSpace: 'nowrap' }}>
            {label}
          </Typography>
        )}
      </ListItemButton>
    </Tooltip>
  );
}
