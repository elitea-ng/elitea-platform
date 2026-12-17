/**
 * The shell's wiring to the window it lives in: the chrome the host drew
 * (`app_platform`), the host's `app://command` events, the keyboard
 * shortcuts and the persisted pane layout.
 *
 * Shortcuts have ONE owner. When the host answers `app_platform`, its menu
 * bar owns ⌘K/⌘N/⌘O/⌘,/⌘\/⌘⌥\/⌘[/⌘] and sends them as `app://command`; the
 * page then binds none of them (both would fire). Without a host (a browser
 * tab, an older app) the page binds them itself.
 *
 * A ROUTE MAY CLAIM ⌘K (`shared/lib/shortcutClaims`): the DeepWiki page does,
 * for its search. Both paths — the key and the host's command — then hand ⌘K
 * to the claim and the palette stays shut. Decided here, so it does not
 * depend on listener order. The sidebar's palette button is not the chord and
 * still opens the palette.
 */
import { useEffect } from 'react';

import { BROWSER_PLATFORM, type AppCommand, type AppIpc } from '@/shared/desktop/appEvents';
import { claimedShortcut } from '@/shared/lib/shortcutClaims';

import { actionForAppCommand, actionForShortcut, type ShellAction } from '../lib/shellActions';
import { useDesktopLayout } from './desktopLayout.store';
import { readPersistedLayout, writePersistedLayout } from './desktopLayoutPersistence';

/**
 * Hands ⌘K to a route that claimed it; true when it did. `event` is null for
 * the host's menu command. A key some other handler already took is not
 * handed on again, but the palette still stays shut.
 */
function handedToClaim(action: ShellAction, event: KeyboardEvent | null): boolean {
  if (action.type !== 'command_palette') return false;
  const claim = claimedShortcut('mod+k');
  if (claim === undefined) return false;
  if (event === null) claim(null);
  else if (!event.defaultPrevented) {
    event.preventDefault();
    claim(event);
  }
  return true;
}

export function useHostIntegration(run: (action: ShellAction) => void, appIpc: AppIpc | undefined): void {
  const hostMenu = useDesktopLayout((state) => state.hostMenu);

  // The window chrome; an answer also means the host's menu owns the shortcuts.
  useEffect(() => {
    let live = true;
    if (appIpc === undefined) {
      useDesktopLayout.getState().setPlatform(BROWSER_PLATFORM, false);
      return undefined;
    }
    appIpc.platform().then(
      (platform) => {
        if (live) useDesktopLayout.getState().setPlatform(platform, true);
      },
      () => {
        if (live) useDesktopLayout.getState().setPlatform(BROWSER_PLATFORM, false);
      },
    );
    return () => {
      live = false;
    };
  }, [appIpc]);

  // The persisted layout: read once, then written on every change.
  useEffect(() => {
    const stored = readPersistedLayout();
    if (stored !== null) useDesktopLayout.setState(stored);
    return useDesktopLayout.subscribe((state) =>
      writePersistedLayout({ sidebarOpen: state.sidebarOpen, changesOpen: state.changesOpen, inspector: state.inspector }),
    );
  }, []);

  // The host's menu, dock and window drops.
  useEffect(() => {
    if (appIpc === undefined) return undefined;
    let off: (() => void) | undefined;
    let disposed = false;
    const handle = (command: AppCommand): void => {
      const action = actionForAppCommand(command);
      if (action !== undefined && !handedToClaim(action, null)) run(action);
    };
    appIpc
      .onCommand(handle)
      .then((unsubscribe) => {
        if (disposed) {
          unsubscribe();
          return undefined;
        }
        off = unsubscribe;
        // Live now: the host hands over what it sent before (a dock drop at launch).
        return appIpc.ready().then((pending) => {
          if (!disposed) pending.forEach(handle);
        });
      })
      .catch(() => undefined);
    return () => {
      disposed = true;
      off?.();
    };
  }, [appIpc, run]);

  // In-page shortcuts, only while no host menu owns them.
  useEffect(() => {
    if (hostMenu) return undefined;
    const onKey = (event: KeyboardEvent): void => {
      const action = actionForShortcut(event);
      if (action === undefined || handedToClaim(action, event)) return;
      event.preventDefault();
      run(action);
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [run, hostMenu]);
}
