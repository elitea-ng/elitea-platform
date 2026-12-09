/**
 * DEV ONLY: a render error on the desktop harness, for the error screens and
 * their "Send report" (ADR-0058 E9.4b). `window.__harness.crash()` makes the
 * next render outside the router throw, so the app-wide boundary catches it;
 * `crash('route')` throws inside a route, so the route's error screen
 * (`RouteError`) catches it, as most render errors in the app do.
 */
import { useSyncExternalStore } from 'react';

type CrashSite = 'app' | 'route';

const listeners = new Set<() => void>();
const crashed = new Set<CrashSite>();

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** Make the frame throw on its next render, at `site`. */
export function crashHarness(site: CrashSite = 'app'): void {
  crashed.add(site);
  for (const listener of listeners) listener();
}

/** Renders nothing until `crashHarness(site)`, then throws while rendering. */
export function HarnessCrash({ site }: { site: CrashSite }): null {
  const failed = useSyncExternalStore(subscribe, () => crashed.has(site));
  if (failed) throw new TypeError(`the harness ${site === 'app' ? 'frame' : 'route'} failed to render`);
  return null;
}
