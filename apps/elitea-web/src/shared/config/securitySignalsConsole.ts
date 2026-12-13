/**
 * The admin console's security signals pages (ADR-0058 decision 9): one
 * switch read by both the console's nav item
 * (`pages/admin/adminConsoleAreas.ts`) and the bell row that links to it
 * (`features/notifications/lib/securitySignal.ts`), so a link appears in the
 * same change that ships its page and never points at a page that does not
 * exist.
 *
 * E5.3 (issue 2405) shipped the Overview at `path` (the item's parent route,
 * `pages/admin/securityRoutes.tsx`). One signal's detail is E5.4a (issue
 * 2406): until it routes `<path>/<id>` and sets `detail`, a bell row opens
 * the Overview instead of a page that does not exist.
 */
export interface SecuritySignalsConsole {
  readonly base: string;
  readonly path: string;
  /** Whether the parent route (the Overview) is routed. */
  readonly available: boolean;
  /** Whether one signal's page, `<path>/<id>`, is routed. */
  readonly detail: boolean;
}

export const SECURITY_SIGNALS_CONSOLE: SecuritySignalsConsole = {
  /** The single-page app the console runs as (`pages/admin/router.tsx`). */
  base: '/admin/app',
  /** The item's parent route inside the console. */
  path: '/security/signals',
  available: true,
  /** E5.4a (issue 2406) sets this when it routes the detail. */
  detail: false,
};
