/**
 * What the menu remembers about work views (`./adminWorkViews.ts`).
 *
 * The view last used lives in the browser, like the collapsed flag of the rail
 * (`./adminNavCollapsed.ts`); it only picks the view where an address gives
 * none (Home), and never overrides an address. The last page of each view lives
 * in the session: choosing a view opens the page the person had there.
 *
 * `createStorage` is called fresh in each accessor, for the reason the collapsed
 * flag's header gives.
 */
import { createStorage } from '@/shared/lib/storage';

const VIEW_KEY = 'admin.nav.view';
const PAGES_KEY = 'admin.nav.view-pages';

export function readRememberedWorkView(): string | undefined {
  return createStorage('local').get(VIEW_KEY) ?? undefined;
}

export function rememberWorkView(viewId: string): void {
  createStorage('local').set(VIEW_KEY, viewId);
}

function readPages(): Record<string, string> {
  return (
    createStorage('session').getJSON<Record<string, string>>(PAGES_KEY, (raw) => {
      if (typeof raw !== 'object' || raw === null) throw new Error('not a map of pages');
      return Object.fromEntries(Object.entries(raw).filter((pair): pair is [string, string] => typeof pair[1] === 'string'));
    }) ?? {}
  );
}

/** The page the person last had in the view, in this session. */
export function readLastPageOfWorkView(viewId: string): string | undefined {
  return readPages()[viewId];
}

export function rememberPageOfWorkView(viewId: string, pageId: string): void {
  const pages = readPages();
  if (pages[viewId] === pageId) return;
  createStorage('session').setJSON(PAGES_KEY, { ...pages, [viewId]: pageId });
}
