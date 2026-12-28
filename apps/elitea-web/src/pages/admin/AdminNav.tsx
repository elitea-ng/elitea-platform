/**
 * The admin SPA's left-hand navigation (issue #225).
 *
 * `./adminConsoleAreas.ts` owns the table of pages, and the capability document
 * decides which of them a caller sees (ADR-0059 decision 6). `./adminWorkViews.ts`
 * groups the pages into five work views. This file is the chrome around them:
 * header, Home, the view switcher, the pages of the current view, the pinned
 * Kill switch link, the user footer, and the collapse toggle that hangs off the
 * right edge.
 *
 * ## The socket-connected dot is deliberately NOT here
 *
 * The reference paints a green/red dot on the logo, driven by Redux
 * `settings.socketConnected`, itself written by socket.io lifecycle listeners.
 * The ported equivalent, `widgets/sidebar`'s `SidebarConnectionDot`, now reads
 * the health of the app's SSE channels (`shared/api/sse`'s `useRealtimeStatus`)
 * instead of socket.io, and this bundle subscribes to no live channel, so it
 * would only ever be `idle` (rendered as nothing). A dot that is always the
 * same colour, or one wired to a client that never connects, tells an operator
 * the server is unreachable when it is not, which is worse than telling them
 * nothing. There is no admin-side liveness signal to drive it from honestly, so
 * it is omitted rather than faked; the day the admin bundle subscribes to a live
 * channel that reports into `useRealtimeStatus`, this header is where it goes.
 *
 * ## Accessibility
 *
 * The whole thing is one `<nav>` landmark with an accessible name. Items are
 * TanStack `<Link>`s rendered through `ListItemButton`, i.e. real anchors —
 * tab-reachable, activatable with Enter, and openable in a new tab — not `Box`
 * + `onClick` (which is what the reference uses, and which no keyboard can
 * reach). The active item carries `aria-current="page"` so it is announced, not
 * merely tinted. Focus is visible in both schemes through an explicit
 * `:focus-visible` outline; `AdminNav.test.tsx` pins the contrast ratios of the
 * label/background token pairs in BOTH schemes, because the E2E axe fixture has
 * `color-contrast` disabled and would not catch a regression.
 */
import type { ReactNode } from 'react';
import { useCallback, useEffect } from 'react';

import { useRouterState } from '@tanstack/react-router';

import ChevronLeftIcon from '@mui/icons-material/ChevronLeft';
import ChevronRightIcon from '@mui/icons-material/ChevronRight';
import HomeOutlinedIcon from '@mui/icons-material/HomeOutlined';
import Box from '@mui/material/Box';
import useMediaQuery from '@mui/material/useMediaQuery';
import Typography from '@mui/material/Typography';
import { visuallyHidden } from '@/shared/lib/visuallyHidden';
import type { Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

import { AdminNavDivider, focusRing } from './AdminNavChrome';
import { AdminNavFooter } from './AdminNavFooter';
import { AdminNavKillSwitch } from './AdminNavKillSwitch';
import { AdminNavLink } from './AdminNavLink';
import { AdminNavViews } from './AdminNavViews';
import { AdminNavHeader } from './AdminNavHeader';
import { AdminNavSearchButton } from './AdminNavSearchButton';
import {
  consoleNavItemForRoute,
  type AdminConsoleNavArea,
  type ConsoleItemLevel,
} from './adminConsoleAreas';
import { ADMIN_ITEM } from './adminItemIds';
import { itemIsReadOnly } from './adminWorkViews';
import { useCurrentWorkView } from './useCurrentWorkView';
import {
  COLLAPSED_SIDE_BAR_WIDTH_REM,
  SIDE_BAR_WIDTH_REM,
} from '@/shared/ui/layout/sidebarWidth';

import {
  readPersistedAdminNavCollapsed,
  useAdminNavCollapsedStore,
  writePersistedAdminNavCollapsed,
} from './adminNavCollapsed';

/**
 * The rail's two widths — the SAME two the main app's rail uses.
 *
 * These were `13.75rem`/`3.75rem` (220/60px) while the main rail was 208/72,
 * and the commit that introduced `sidebarWidth.ts` to unify them only ever
 * changed one side: this file kept its own literals, so the two rails still
 * disagreed and the shared rem exports had no consumer at all. The dead-code
 * gate is what surfaced that — the constants were unused because the wiring
 * was never finished, not because they were surplus.
 *
 * Both rails now read the baseline's own numbers (216/64,
 * `apps/elitea-ui/src/common/constants.js:51,53`).
 */
const ADMIN_NAV_WIDTH = SIDE_BAR_WIDTH_REM;
const ADMIN_NAV_COLLAPSED_WIDTH = COLLAPSED_SIDE_BAR_WIDTH_REM;

const HOME_ITEM_ID = 'home';

export interface AdminNavProps {
  /** The areas the capability document opens, with the pages it opens in each. */
  readonly areas: readonly AdminConsoleNavArea[];
  /** The document's answer for one page: the read-only tag comes from it. */
  readonly itemLevel: ConsoleItemLevel;
  /** Opens the command palette (issue 4202); without it the nav shows no search row. */
  readonly onOpenSearch?: () => void;
}

export function AdminNav({ areas, itemLevel, onOpenSearch }: AdminNavProps): ReactNode {
  // At phone width the rail starts narrow, so the page keeps the width
  // (ADR-0059 decision 9: an approver opens a request e-mail on a phone).
  const phone = useMediaQuery((theme: Theme) => theme.breakpoints.down('sm'), { noSsr: true });
  const collapsed = useAdminNavCollapsedStore((state) => state.collapsed);
  const setCollapsed = useAdminNavCollapsedStore((state) => state.setCollapsed);

  // One-shot hydration on mount — `adminNavCollapsed.ts`'s header explains why
  // the read cannot happen at the store's module scope.
  useEffect(() => {
    setCollapsed(phone || readPersistedAdminNavCollapsed());
  }, [setCollapsed, phone]);

  const toggle = useCallback(() => {
    const next = !useAdminNavCollapsedStore.getState().collapsed;
    writePersistedAdminNavCollapsed(next);
    setCollapsed(next);
  }, [setCollapsed]);

  /*
   * The router's own answer to "what is active", selected down to a primitive.
   *
   * `state.matches` carries the leaf match AND every ancestor, which is what
   * makes a nested route highlight its section without any pathname string
   * surgery — the reference's `isActiveTab` compared the last path segment to
   * the item id, so `/users/123` matched nothing. Reducing to the id inside
   * `select` also keeps the subscription on a stable primitive, so an unrelated
   * router-state change cannot re-render the nav.
   */
  const activeId = useRouterState({
    select: (state) => {
      const matched: readonly string[] = state.matches.map((match) => match.routeId);
      // The index is Home (R3.3a, issue 2533).
      return matched.includes('/') ? HOME_ITEM_ID : consoleNavItemForRoute(matched)?.id;
    },
  });

  const { views, current, killSwitchPath } = useCurrentWorkView(
    areas,
    itemLevel,
    activeId === HOME_ITEM_ID ? undefined : activeId,
  );

  const width = collapsed ? ADMIN_NAV_COLLAPSED_WIDTH : ADMIN_NAV_WIDTH;

  return (
    <Box
      component="nav"
      aria-label={t('pages.admin.nav.ariaLabel', 'Console navigation')}
      data-testid="admin-nav"
      sx={(theme: Theme) => ({
        position: 'relative',
        width,
        minWidth: width,
        maxWidth: width,
        transition: 'width 0.2s ease-in-out, min-width 0.2s ease-in-out, max-width 0.2s ease-in-out',
        display: 'flex',
        flexDirection: 'column',
        height: '100%',
        boxSizing: 'border-box',
        borderRight: `0.0625rem solid ${theme.vars.palette.border.lines}`,
        background: theme.vars.palette.background.sideBar,
      })}
    >
      <AdminNavHeader collapsed={collapsed} onToggle={toggle} />

      {/*
        The links scroll; the header and the footer stay. Without this region
        the column ran past a short window (1024x600) and the layout's
        `overflow: hidden` cut the last links and the footer off, out of reach.
      */}
      <Box
        data-testid="admin-nav-scroll"
        sx={{ flex: 1, minHeight: 0, overflowY: 'auto', overflowX: 'hidden', display: 'flex', flexDirection: 'column' }}
      >
        {onOpenSearch === undefined ? null : (
          <Box sx={{ display: 'flex', flexDirection: 'column', paddingTop: 1, paddingX: 1.5 }}>
            <AdminNavSearchButton collapsed={collapsed} onOpen={onOpenSearch} />
          </Box>
        )}
        {/* Home, the console's index, for a caller it is a page for: one with
            more than one view (a caller with one lands on its first page). */}
        {views.length > 1 ? (
          <Box sx={{ display: 'flex', flexDirection: 'column', padding: '0.5rem 0.75rem 0' }}>
            <AdminNavLink
              to="/"
              name={`item-${HOME_ITEM_ID}`}
              label={t('pages.admin.home.title', 'Home')}
              icon={HomeOutlinedIcon}
              active={activeId === HOME_ITEM_ID}
              collapsed={collapsed}
            />
          </Box>
        ) : null}
        {views.length > 1 && current !== undefined ? (
          <AdminNavViews views={views} currentId={current.id} collapsed={collapsed} />
        ) : null}
        {/* The pages of the current view, under its name. */}
        {current === undefined ? null : (
          <Box
            key={current.id}
            component="section"
            aria-labelledby="admin-nav-view-label"
            data-testid={`admin-nav-view-pages-${current.id}`}
            sx={{
              display: 'flex',
              flexDirection: 'column',
              gap: '0.5rem',
              padding: '0.5rem 0.75rem',
              boxSizing: 'border-box',
              maxWidth: '100%',
            }}
          >
            <AdminNavViewLabel label={current.label} collapsed={collapsed} divided={views.length > 1} />
            {current.items.map((entry) => (
              <AdminNavLink
                key={entry.id}
                to={entry.path}
                name={`item-${entry.id}`}
                label={entry.label}
                icon={entry.icon}
                active={entry.id === activeId}
                collapsed={collapsed}
                tag={itemIsReadOnly(entry, itemLevel) ? t('pages.admin.nav.readOnly', 'Read only') : undefined}
              />
            ))}
          </Box>
        )}
      </Box>

      {killSwitchPath !== undefined ? (
        <AdminNavKillSwitch to={killSwitchPath} collapsed={collapsed} active={activeId === ADMIN_ITEM.killSwitch} />
      ) : null}
      <AdminNavDivider />
      <AdminNavFooter collapsed={collapsed} />

      <Box
        component="button"
        type="button"
        data-testid="admin-nav-collapse-toggle"
        aria-label={
          collapsed
            ? t('pages.admin.nav.expand', 'Expand navigation')
            : t('pages.admin.nav.collapse', 'Collapse navigation')
        }
        aria-expanded={!collapsed}
        onClick={toggle}
        sx={(theme: Theme) => ({
          position: 'absolute',
          top: '3rem',
          right: '-0.75rem',
          width: '1.5rem',
          height: '1.5rem',
          padding: 0,
          appearance: 'none',
          borderRadius: theme.vars.shape.radiusPill,
          border: `0.0625rem solid ${theme.vars.palette.border.lines}`,
          background: theme.vars.palette.background.secondary,
          color: theme.vars.palette.text.secondary,
          display: 'flex',
          justifyContent: 'center',
          alignItems: 'center',
          cursor: 'pointer',
          zIndex: 1,
          ...focusRing(theme),
        })}
      >
        {collapsed ? (
          <ChevronRightIcon sx={{ width: '1rem', height: '1rem' }} />
        ) : (
          <ChevronLeftIcon sx={{ width: '1rem', height: '1rem' }} />
        )}
      </Box>
    </Box>
  );
}

interface AdminNavViewLabelProps {
  readonly label: string;
  readonly collapsed: boolean;
  /** With a switcher above, a rule separates it from the pages. */
  readonly divided: boolean;
}

/** The current view's name over its pages. Collapsed, it is kept for assistive technology and a rule shows in its place. */
function AdminNavViewLabel({ label, collapsed, divided }: AdminNavViewLabelProps): ReactNode {
  return (
    <>
      {collapsed && divided && <AdminNavDivider />}
      <Typography
        id="admin-nav-view-label"
        component="h2"
        variant="labelSmall"
        sx={(theme: Theme) =>
          collapsed
            ? visuallyHidden
            : {
                margin: 0,
                padding: '0.25rem 0.5rem 0',
                color: theme.vars.palette.text.metrics,
                whiteSpace: 'nowrap',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
              }
        }
      >
        {label}
      </Typography>
    </>
  );
}
