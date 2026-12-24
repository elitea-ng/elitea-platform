import { createContext, useContext, useEffect, useMemo, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import {
  Outlet,
  RouterProvider,
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
} from '@tanstack/react-router';

import { SidePanelSlotProvider } from '@/shared/desktop/inspectorSlot';
import { createStorage } from '@/shared/lib/storage';
import { PageChromeProvider } from '@/shared/ui/page-chrome';
import { useWebSidePanelHost } from '@/widgets/app-shell/model/useWebSidePanelHost';
import { ShellTopBar } from '@/widgets/app-shell/ui/ShellTopBar';
import { WebSidePanel } from '@/widgets/app-shell/ui/WebSidePanel';

export interface StoryShellProps {
  /** The address the page is shown at: `/credentials/all`. The title row and the settings menu read it. */
  readonly path: string;
  /** Whether the shell's right panel is open. */
  readonly sidePanelOpen?: boolean;
  readonly children: ReactNode;
}

const PageContext = createContext<Omit<StoryShellProps, 'path'>>({ children: null });

/**
 * The web shell around a page story: the real title row and right panel of
 * `widgets/app-shell`, in the layout of its `AppShell.tsx`, on a memory router.
 * It has no sidebar and no banners, because those read the server. The shell
 * remembers its panel in the browser; a story that ends forgets it, so the next
 * one starts as on a first visit.
 */
export function StoryShell({ path, ...page }: StoryShellProps): ReactNode {
  const router = useMemo(() => createStoryRouter(path), [path]);
  useEffect(() => forgetSidePanel, []);
  return (
    <PageContext.Provider value={page}>
      <RouterProvider key={path} router={router} />
    </PageContext.Provider>
  );
}

function forgetSidePanel(): void {
  const storage = createStorage('local');
  storage
    .keys()
    .filter((key) => key.startsWith('sidePanel.open'))
    .forEach((key) => storage.remove(key));
}

function createStoryRouter(path: string) {
  const rootRoute = createRootRoute({ component: () => <Outlet /> });
  const pageRoute = createRoute({ getParentRoute: () => rootRoute, path: '$', component: ShellFrame });
  return createRouter({
    routeTree: rootRoute.addChildren([pageRoute]),
    history: createMemoryHistory({ initialEntries: [path] }),
  });
}

function ShellFrame(): ReactNode {
  const { children, sidePanelOpen = false } = useContext(PageContext);
  const sidePanel = useWebSidePanelHost();
  const { setOpen } = sidePanel;
  // `setOpen` changes when the page registers its first tab, which is when the panel takes the choice.
  useEffect(() => setOpen(sidePanelOpen), [setOpen, sidePanelOpen]);
  return (
    <SidePanelSlotProvider value={sidePanel.slot}>
      <PageChromeProvider>
        <Box sx={rowSx}>
          <Box component="main" sx={mainSx}>
            <ShellTopBar sidePanel={sidePanel} />
            <Box sx={pageSlotSx}>{children}</Box>
          </Box>
          <WebSidePanel host={sidePanel} />
        </Box>
      </PageChromeProvider>
    </SidePanelSlotProvider>
  );
}

const rowSx: SxProps<Theme> = { display: 'flex' };
const mainSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  flex: 1,
  minWidth: 0,
  height: '100vh',
  boxSizing: 'border-box',
  position: 'relative',
};
const pageSlotSx: SxProps<Theme> = { flex: 1, minHeight: 0, overflow: 'auto', position: 'relative' };
