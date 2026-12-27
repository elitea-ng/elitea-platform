/**
 * The routed page under the six-area navigation (ADR-0059 decision 6, R3.2,
 * issue 2532).
 *
 * A typed URL whose item the capability document does not open shows the
 * access-denied page for that item instead of the page. The index route is
 * Home (R3.3a, issue 2533): a caller with exactly one work view lands on its
 * first page instead (unless Home is the break-glass request, R3.3b), and a caller
 * with none sees the no-access page (the layout
 * shows no navigation beside it). An item that spans pages
 * ("Schedules and tasks", Usage, "Budgets and alerts", Credentials, Audit)
 * shows its pages under a strip that links them (`./AdminItemTabs`). The tabs
 * of Credentials and Audit keep their own gates: a page opens on its own
 * item, never on a sibling tab's.
 *
 * An old Configuration anchor of the LLM gateway editor
 * (`/configuration#llm_proxy`, R3.5a, issue 2535) opens the page its tab
 * became.
 *
 * Only a KNOWN "not open" turns a page away. While the document is unknown,
 * for a route no item owns, and for an item the document cannot list yet
 * (`available: false`), the page renders and the server answers for itself:
 * a failed read is never an answer about access.
 */
import { lazy, Suspense, useMemo, useState, type ReactNode } from 'react';

import { Navigate, Outlet, useRouterState } from '@tanstack/react-router';

import Box from '@mui/material/Box';

import { AdminItemAccessDenied } from './AdminItemAccessDenied';
import { AdminItemTabs, itemTabStripFor } from './AdminItemTabs';
import { ItemTabsSlotProvider } from './itemTabsSlot';
import {
  adminConsoleNavItems,
  consoleRouteOpen,
  consoleNavItemForRoute,
  type AdminConsoleNavArea,
  type ConsoleItemLevel,
} from './adminConsoleAreas';
import { homeIsTheRequest } from './adminHomeRequest';
import { useConsoleActionAccess } from './breakGlassPermissions';
import { movedAnchor } from './configurationAnchors';
import { visibleWorkViews } from './adminWorkViews';

const AdminHome = lazy(() => import('./Home').then((module) => ({ default: module.AdminHome })));
const AdminConsoleNoAccess = lazy(() =>
  import('./Home').then((module) => ({ default: module.AdminConsoleNoAccess })),
);

export interface AdminConsoleOutletProps {
  readonly itemLevel: ConsoleItemLevel;
  /** The areas the document opens, as the navigation shows them. */
  readonly areas: readonly AdminConsoleNavArea[];
}

/** A page of an item that spans pages under the strip that links them; any other page as it is. */
function RoutedPage({
  leaf,
  itemLevel,
}: {
  readonly leaf: string | undefined;
  readonly itemLevel: ConsoleItemLevel;
}): ReactNode {
  const strip = itemTabStripFor(leaf);
  const [claimed, setClaimed] = useState(false);
  const slot = useMemo(
    () =>
      strip === undefined || leaf === undefined
        ? null
        : {
            strip: <AdminItemTabs strip={strip} current={leaf} itemLevel={itemLevel} inPage />,
            claim: setClaimed,
          },
    [strip, leaf, itemLevel],
  );
  if (strip === undefined || leaf === undefined || slot === null) return <Outlet />;
  // A page that draws the strip under its own title claims it; any other keeps it above.
  return (
    <ItemTabsSlotProvider value={slot}>
      <Box sx={{ display: 'flex', flexDirection: 'column', height: '100%' }}>
        {claimed ? null : <AdminItemTabs strip={strip} current={leaf} itemLevel={itemLevel} />}
        <Box sx={{ flex: 1, minHeight: 0 }}>
          <Outlet />
        </Box>
      </Box>
    </ItemTabsSlotProvider>
  );
}

/**
 * The index: the no-access page, the one view's first page, or Home. A caller
 * whose document opens Break-glass alone and who may ask for an elevation
 * stays on Home, which is then the request form (R3.3b, `./adminHomeRequest`).
 */
function ConsoleIndex({ itemLevel, areas }: AdminConsoleOutletProps): ReactNode {
  const access = useConsoleActionAccess();
  const views = visibleWorkViews(areas);
  const only = views.length === 1 && !homeIsTheRequest(areas, access) ? views[0]?.items[0] : undefined;
  if (only !== undefined) return <Navigate to={only.path} replace />;
  return (
    <Suspense fallback={null}>
      {areas.length === 0 ? <AdminConsoleNoAccess /> : <AdminHome areas={areas} itemLevel={itemLevel} />}
    </Suspense>
  );
}

/** The item the access-denied page names: the table's, never one of the setting levels (`home:`, `any:`). */
function deniedItem(entryId: string, tabItem: string | undefined): string {
  return tabItem === undefined || tabItem.includes(':') ? entryId : tabItem;
}

export function AdminConsoleOutlet({ itemLevel, areas }: AdminConsoleOutletProps): ReactNode {
  const route = useRouterState({
    select: (state) => {
      const ids: readonly string[] = state.matches.map((match) => match.routeId);
      return {
        itemId: consoleNavItemForRoute(ids)?.id,
        index: ids.includes('/'),
        leaf: ids.at(-1),
        hash: state.location.hash,
        searchStr: state.location.searchStr,
      };
    },
    structuralSharing: true,
  });
  const moved = route.leaf === '/configuration' ? movedAnchor(route.hash, route.searchStr) : undefined;
  if (moved !== undefined) return <Navigate to={moved.to} search={moved.search as never} hash={moved.hash ?? ''} replace />;
  if (route.index) return <ConsoleIndex itemLevel={itemLevel} areas={areas} />;
  const entry = adminConsoleNavItems().find((candidate) => candidate.id === route.itemId);
  if (entry === undefined || consoleRouteOpen(entry, route.leaf, itemLevel) !== false) {
    return <RoutedPage leaf={route.leaf} itemLevel={itemLevel} />;
  }
  return <AdminItemAccessDenied itemId={deniedItem(entry.id, route.leaf === undefined ? undefined : entry.tabItems?.[route.leaf])} label={entry.label} />;
}
