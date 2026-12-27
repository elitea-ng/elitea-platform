/**
 * The admin SPA's root layout — the nav beside the routed page (issue #225).
 *
 * The root route used to render a bare `<Outlet/>`. Every one of unit A14's ten
 * pages worked by URL and none of them was linked from anywhere, so an operator
 * who opened `/console/` saw Users and had no way to reach the other nine.
 * This is the component that makes the route tree navigable.
 *
 * `<main>` is a real landmark wrapping the `<Outlet/>`, which the pages'
 * `DrawerPage` (`height: 100%`, its own scroller) fills — so the nav stays put
 * while the page scrolls, rather than scrolling away with it.
 *
 * The layout reads the console capability document (ADR-0059 decision 6,
 * R3.1b, issue 2611) and mounts its two refetch triggers (an admin 403, the
 * window regaining focus). The navigation is the six labelled areas, each
 * with the items the document opens, shown one work view at a time
 * (`./adminWorkViews.ts`), and a typed URL whose item the document
 * does not open shows the access-denied page (`./AdminConsoleOutlet`). The
 * two unlabelled groups that an upgrade kept for one release are gone (R4.9,
 * issue 2623).
 *
 * Until the document answers the column shows its loading state, and when the
 * read fails, its error with a retry, never an empty navigation. The page
 * itself renders meanwhile: the server answers for its routes either way.
 *
 * A break-glass (sealed) session that its person ended with End now is
 * signed out: the layout then shows `SealedSessionEnded` and nothing else.
 *
 * Above the page, the break-glass banner (R3.10b, issue 2617) shows on every
 * page of an elevated session, from the same document.
 *
 * The console assistant's button and panel sit beside the page
 * (`./assistant/AdminAssistantLauncher`), loaded when first opened.
 *
 * It also mounts the round trip of a critical action (ADR-0059 R4.1): a
 * write refused for want of a recent sign-in goes through the sign-in and is
 * offered again on return (`./useCriticalActionSignIn`).
 */
import { useCallback, useState, type ReactNode } from 'react';

import { Outlet } from '@tanstack/react-router';

import Box from '@mui/material/Box';

import { useHoldsSettings } from './useHoldsSettings';
import { AdminConsoleOutlet } from './AdminConsoleOutlet';
import { BreakGlassBanner } from './BreakGlassBanner';
import { AdminConsoleStatus } from './AdminConsoleStatus';
import { AdminNav } from './AdminNav';
import { AdminPalette } from './AdminPalette';
import { visibleConsoleNavAreas } from './adminConsoleAreas';
import { useSealedSessionEnded } from './api/adminBreakGlassApi';
import { useAdminConsole, useAdminConsoleRefresh } from './api/adminConsoleApi';
import { SealedSessionEnded } from './SealedSessionEnded';
import { useSectionAwareLevel } from './useSectionAwareLevel';
import { useAdminPaletteShortcuts } from './useAdminPaletteShortcuts';
import { useCriticalActionSignIn } from './useCriticalActionSignIn';
import { AdminAssistantLauncher } from './assistant/AdminAssistantLauncher';

export function AdminLayout(): ReactNode {
  const { status, retry, itemLevel: consoleLevel, holdsAction, elevation } = useAdminConsole();
  // The page of a setting opens, with the part the caller may see, when only the setting is open (issue 4788).
  const holdsSettings = useHoldsSettings();
  const itemLevel = useSectionAwareLevel(consoleLevel, status === 'success' && holdsSettings);
  useAdminConsoleRefresh();
  const criticalReplay = useCriticalActionSignIn();
  const areas = status === 'success' ? visibleConsoleNavAreas(itemLevel) : undefined;
  // The command palette (issue 4202) exists once the document opens an area.
  const [paletteOpen, setPaletteOpen] = useState(false);
  const openPalette = useCallback(() => setPaletteOpen(true), []);
  const closePalette = useCallback(() => setPaletteOpen(false), []);
  const hasPalette = areas !== undefined && areas.length > 0;
  useAdminPaletteShortcuts(openPalette, hasPalette);
  // "End now" in a break-glass session signed it out: no page is drawn.
  const signedOut = useSealedSessionEnded();
  if (signedOut) return <SealedSessionEnded />;
  let navigation: ReactNode;
  if (status !== 'success') navigation = <AdminConsoleStatus status={status} onRetry={retry} />;
  // A document that opens no area: the no-access page, with nothing to navigate to (issue 2533).
  else if (areas === undefined || areas.length === 0) navigation = null;
  else navigation = <AdminNav areas={areas} itemLevel={itemLevel} onOpenSearch={openPalette} />;
  return (
    <Box sx={{ display: 'flex', height: '100vh', width: '100%', overflow: 'hidden' }}>
      {navigation}
      <Box
        component="main"
        sx={{ flex: 1, minWidth: 0, height: '100%', overflow: 'hidden', display: 'flex', flexDirection: 'column' }}>
        <BreakGlassBanner />
        <Box sx={{ flex: 1, minHeight: 0 }}>
          {areas === undefined ? <Outlet /> : <AdminConsoleOutlet itemLevel={itemLevel} areas={areas} />}
        </Box>
      </Box>
      {/* The console assistant (ADR-0064 section 4): offered to a person whose document opens an area and who is not in an elevation; the server decides the rest on the opening. */}
      {hasPalette && elevation === null ? <AdminAssistantLauncher /> : null}
      {hasPalette ? (
        <AdminPalette open={paletteOpen} onClose={closePalette} areas={areas} itemLevel={itemLevel} holds={holdsAction} />
      ) : null}
      {criticalReplay}
    </Box>
  );
}
