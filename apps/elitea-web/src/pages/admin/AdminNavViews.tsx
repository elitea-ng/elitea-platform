/**
 * The work-view switcher at the top of the menu: one row per view the caller
 * can open, with its icon, name and number of pages. Choosing a view opens the
 * page the person last had there in this session, else the view's first page.
 * It is a list of links, so the keyboard works as for pages and focus stays on
 * the chosen view when the page changes. A caller with one view gets none.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import { visuallyHidden } from '@/shared/lib/visuallyHidden';
import type { Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

import { AdminNavLink } from './AdminNavLink';
import type { AdminConsoleNavItem } from './adminConsoleAreas';
import { readLastPageOfWorkView } from './adminWorkViewMemory';
import type { OpenWorkView } from './adminWorkViews';

/** The page a view opens at: the last one the person had there, if still open, else the first. */
export function workViewTarget(view: OpenWorkView): AdminConsoleNavItem | undefined {
  const last = readLastPageOfWorkView(view.id);
  return view.items.find((entry) => entry.id === last) ?? view.items[0];
}

export interface AdminNavViewsProps {
  readonly views: readonly OpenWorkView[];
  readonly currentId: string;
  readonly collapsed: boolean;
}

export function AdminNavViews({ views, currentId, collapsed }: AdminNavViewsProps): ReactNode {
  return (
    <Box
      component="section"
      aria-labelledby="admin-nav-views-label"
      data-testid="admin-nav-views"
      sx={{ display: 'flex', flexDirection: 'column', gap: 0.5, paddingTop: 1, paddingX: 1.5 }}
    >
      <Box
        id="admin-nav-views-label"
        component="h2"
        sx={(theme: Theme) =>
          collapsed
            ? visuallyHidden
            : {
                margin: 0,
                paddingTop: 0.5,
                paddingX: 1,
                typography: 'labelSmall',
                color: theme.vars.palette.text.metrics,
              }
        }
      >
        {t('pages.admin.nav.views', 'Work views')}
      </Box>
      {views.map((view) => (
        <AdminNavLink
          key={view.id}
          to={workViewTarget(view)?.path ?? '/'}
          name={`view-${view.id}`}
          label={view.label}
          icon={view.icon}
          active={view.id === currentId}
          current="true"
          collapsed={collapsed}
          count={view.items.length}
        />
      ))}
    </Box>
  );
}
