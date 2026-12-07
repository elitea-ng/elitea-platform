/**
 * The admin console's security signals page (ADR-0058 E5.11): one switch
 * read by both the console's nav item (`pages/admin/adminConsoleAreas.ts`)
 * and the bell row that links to it
 * (`features/notifications/lib/securitySignal.ts`), so the link appears in
 * the same change that ships the page, and never points at a page that
 * does not exist yet. The story that ships the page sets it to true.
 */
export interface SecuritySignalsConsole {
  readonly base: string;
  readonly path: string;
  readonly available: boolean;
}

export const SECURITY_SIGNALS_CONSOLE: SecuritySignalsConsole = {
  /** The single-page app the console runs as (`pages/admin/router.tsx`). */
  base: '/admin/app',
  /** The page's path inside the console. */
  path: '/security/signals',
  /** Whether the page is routed. */
  available: false,
};
