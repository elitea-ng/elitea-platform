/**
 * The menu's work-view state: the views the caller can open and the one the
 * menu shows (`./adminWorkViews.ts`). It also remembers the view and the page of the address, so a later visit to
 * Home, or a later choice of the view, comes back to them.
 */
import { useEffect } from 'react';

import type { AdminConsoleNavArea, ConsoleItemLevel } from './adminConsoleAreas';
import { ADMIN_ITEM } from './adminItemIds';
import { readRememberedWorkView, rememberPageOfWorkView, rememberWorkView } from './adminWorkViewMemory';
import { chooseWorkView, visibleWorkViews, type OpenWorkView } from './adminWorkViews';

export interface CurrentWorkView {
  readonly views: readonly OpenWorkView[];
  readonly current: OpenWorkView | undefined;
  /** The address of Kill switch when the document opens it: the pinned link applies. */
  readonly killSwitchPath: string | undefined;
}

/** `pageId` is the item of the address, `undefined` on Home, a plan page or an unknown address. */
export function useCurrentWorkView(
  areas: readonly AdminConsoleNavArea[],
  level: ConsoleItemLevel,
  pageId: string | undefined,
): CurrentWorkView {
  const views = visibleWorkViews(areas);
  const current = chooseWorkView(views, { pageId, remembered: readRememberedWorkView(), level });
  // Only a page the caller can open counts as used: a denied address is not remembered.
  const heldId = current?.items.some((entry) => entry.id === pageId) === true ? current.id : undefined;

  useEffect(() => {
    if (heldId === undefined || pageId === undefined) return;
    rememberWorkView(heldId);
    rememberPageOfWorkView(heldId, pageId);
  }, [heldId, pageId]);

  const killSwitchPath = views
    .flatMap((view) => view.items)
    .find((entry) => entry.id === ADMIN_ITEM.killSwitch)?.path;
  return { views, current, killSwitchPath };
}
