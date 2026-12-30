import { router } from 'expo-router';

/** The signed-in screens shown as a sheet over the others (`src/app/(app)/_layout.tsx`). */
const SHEETS: ReadonlySet<string> = new Set(['projects', 'workspaces', 'rename', 'pr-credential', 'new', 'agent-new', 'discover/[id]']);

let open = 0;

/** How many sheets lie on top of the stack. */
export function sheetsOnTop(routes: readonly { name: string }[]): number {
  let count = 0;
  while (count < routes.length && SHEETS.has(routes[routes.length - 1 - count]?.name ?? '')) count += 1;
  return count;
}

/** The routes of a navigator's `state` event. */
export function stackRoutes(data: unknown): readonly { name: string }[] {
  const routes = (data as { state?: { routes?: unknown } } | undefined)?.state?.routes;
  return Array.isArray(routes) ? (routes as { name: string }[]) : [];
}

/** The signed-in stack reports each change of its screens. */
export function noteStack(routes: readonly { name: string }[]): void {
  open = sheetsOnTop(routes);
}

/**
 * Closes the sheets on top before a link or an intent opens a screen: a screen pushed over a
 * sheet becomes a card of its own, without a Back button.
 */
export function closeSheets(): void {
  if (open === 0) return;
  const count = open;
  open = 0;
  router.dismiss(count);
}
