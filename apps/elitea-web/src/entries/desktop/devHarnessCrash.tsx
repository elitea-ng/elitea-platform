/**
 * DEV ONLY: a render error on the desktop harness, for the error screen and
 * its "Send report" (ADR-0058 E9.4b). `window.__harness.crash()` makes the
 * next render throw; it sits outside the router, so the app-wide boundary (not a route's) catches it.
 */
import { useSyncExternalStore } from 'react';

const listeners = new Set<() => void>();
const state = { crashed: false };

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** Make the frame throw on its next render. */
export function crashHarness(): void {
  state.crashed = true;
  for (const listener of listeners) listener();
}

/** Renders nothing until `crashHarness()`, then throws while rendering. */
export function HarnessCrash(): null {
  const crashed = useSyncExternalStore(subscribe, () => state.crashed);
  if (crashed) throw new TypeError('the harness frame failed to render');
  return null;
}
