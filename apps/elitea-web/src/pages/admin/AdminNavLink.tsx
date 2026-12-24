/**
 * One row of the admin nav: a real anchor (tab-reachable, openable in a new
 * tab) drawn as a list button. Pages, Home, the work views and the pinned Kill
 * switch link share it, so they look and behave alike. The active row carries `aria-current`, so it is
 * announced and not merely tinted. Collapsed, the row is its icon with the label
 * in a tooltip, which is also its accessible name.
 */
import type { ComponentType, MouseEvent, ReactNode } from 'react';

import { Link, useRouter } from '@tanstack/react-router';

import Box from '@mui/material/Box';
import ListItemButton from '@mui/material/ListItemButton';
import ListItemIcon from '@mui/material/ListItemIcon';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import type { SvgIconProps } from '@mui/material/SvgIcon';
import type { Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { visuallyHidden } from '@/shared/lib/visuallyHidden';

import { focusRing } from './AdminNavChrome';

export interface AdminNavLinkProps {
  readonly to: string;
  /** `item-users`, `view-agents`: names the row's test ids, `admin-nav-<name>`, `admin-nav-tag-<name>`, `admin-nav-count-<name>`. */
  readonly name: string;
  readonly label: string;
  readonly icon: ComponentType<SvgIconProps>;
  readonly active: boolean;
  readonly collapsed: boolean;
  /** What `aria-current` says when the row is active: a page, or a chosen view. */
  readonly current?: 'page' | 'true';
  /** A short tag after the label, such as "Read only". */
  readonly tag?: string | undefined;
  /** A number at the end of the row, such as the pages a view holds. */
  readonly count?: number;
  /** A red row with an edge, for the pinned Kill switch link. */
  readonly danger?: boolean;
}

function rowColour(theme: Theme, active: boolean, danger: boolean): string {
  if (danger) return theme.vars.palette.role.danger;
  return active ? theme.vars.palette.role.text : theme.vars.palette.text.metrics;
}

function rowSx(theme: Theme, { active, collapsed, danger }: { active: boolean; collapsed: boolean; danger: boolean }) {
  return {
    padding: 1,
    height: '2rem',
    // MUI's own ListItemButton root sets `flex-grow: 1`: it is built for a row
    // inside a List. Here the rows sit in a COLUMN, and on the column's main
    // axis that grow makes every row absorb a share of the leftover height, so
    // `height: '2rem'` above would never hold.
    flexGrow: 0,
    flexShrink: 0,
    borderRadius: theme.vars.shape.radiusMd,
    boxSizing: 'border-box',
    justifyContent: collapsed ? 'center' : 'flex-start',
    color: rowColour(theme, active, danger),
    ...(danger && { marginTop: 1, marginX: 1.5, border: `0.0625rem solid ${theme.vars.palette.role.danger}` }),
    '&:hover': { background: theme.vars.palette.background.button.drawerMenu.hover },
    '&.Mui-selected': { background: theme.vars.palette.background.button.drawerMenu.selected },
    '&.Mui-selected:hover': { background: theme.vars.palette.background.button.drawerMenu.hover },
    ...focusRing(theme),
  } as const;
}

/** The number is a count of pages: the name says so, and the tooltip shows it when collapsed. */
function pageCountLabel(count: number | undefined): string | undefined {
  return count === undefined ? undefined : t('pages.admin.home.view.pages', '{{count}} pages', { count });
}

function rowName(label: string, tag: string | undefined, countLabel: string | undefined): string {
  return [tag === undefined ? label : `${label} (${tag})`, countLabel].filter(Boolean).join(', ');
}

export function AdminNavLink({
  to,
  name,
  label,
  icon: Icon,
  active,
  collapsed,
  current = 'page',
  tag,
  count,
  danger = false,
}: AdminNavLinkProps): ReactNode {
  const router = useRouter();
  // The router calls a link to the open page `page` by itself. A view row is not the page (it
  // only leads to one), so it is a plain anchor that navigates through the router.
  const target =
    current === 'true'
      ? {
          component: 'a' as const,
          href: router.buildLocation({ to }).href,
          onClick: (event: MouseEvent<HTMLElement>) => {
            if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
            event.preventDefault();
            void router.navigate({ to });
          },
        }
      : { component: Link, to };
  const countLabel = pageCountLabel(count);
  const accessibleName = rowName(label, tag, countLabel);
  return (
    <Tooltip title={collapsed ? accessibleName : ''} placement="right" enterDelay={500} enterNextDelay={500}>
      <ListItemButton
        {...target}
        data-testid={`admin-nav-${name}`}
        selected={active}
        // Expanded, the name is the row's own text (the count is spelled out, hidden, below).
        aria-label={collapsed ? accessibleName : undefined}
        // Announced, not merely tinted. The reference conveys "active" through
        // colour alone.
        aria-current={active ? current : undefined}
        sx={(theme: Theme) => rowSx(theme, { active, collapsed, danger })}
      >
        <ListItemIcon
          sx={{
            color: 'inherit',
            minWidth: '1rem',
            width: '1rem',
            height: '1rem',
            marginRight: collapsed ? 0 : 1,
          }}
        >
          <Icon sx={{ width: '1rem', height: '1rem' }} />
        </ListItemIcon>
        {!collapsed && (
          <>
            <Typography
              variant="labelSmall"
              sx={{ color: 'inherit', whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis', flex: 1 }}
            >
              {label}
            </Typography>
            {tag === undefined ? null : (
              <Typography
                variant="labelSmall"
                data-testid={`admin-nav-tag-${name}`}
                sx={(theme: Theme) => ({ color: theme.vars.palette.text.metrics, whiteSpace: 'nowrap', marginLeft: 1 })}
              >
                {tag}
              </Typography>
            )}
            {count === undefined ? null : (
              <>
                <Typography
                  variant="labelSmall"
                  data-testid={`admin-nav-count-${name}`}
                  aria-hidden
                  sx={(theme: Theme) => ({ color: theme.vars.palette.text.metrics, marginLeft: 1 })}
                >
                  {count}
                </Typography>
                {' '}
                <Box component="span" sx={visuallyHidden}>
                  {countLabel}
                </Box>
              </>
            )}
          </>
        )}
      </ListItemButton>
    </Tooltip>
  );
}
