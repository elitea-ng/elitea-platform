/**
 * Client error reporting for the signed-in app (ADR-0058 section 12, issue
 * 2460 web, issue 2461 desktop webview): once a session exists the reporter
 * reads its level (the web policy, or the desktop host's answer), the page's
 * uncaught errors and rejections go to it, and every resolved navigation
 * records the route template a report names.
 */
import type { AnyRouter } from '@tanstack/react-router';
import { useEffect } from 'react';

import { tauriInvoke } from '@/shared/desktop/hostBridge';
import { configureClientTelemetry, installGlobalErrorReporting, pauseClientTelemetry, setRouteTemplate } from '@/shared/telemetry';

export function useClientTelemetry(router: AnyRouter, sessionUserId: number | string | undefined): void {
  // The window handlers, once per page load; they report nothing while the level is off.
  useEffect(() => installGlobalErrorReporting(), []);

  // Each session reads its own level; with no session the level is off.
  useEffect(() => {
    if (sessionUserId === undefined) {
      pauseClientTelemetry();
      return;
    }
    configureClientTelemetry({ invoke: import.meta.env.MODE === 'desktop' ? tauriInvoke() : undefined });
  }, [sessionUserId]);

  useEffect(() => {
    const record = (): void => setRouteTemplate(router.state.matches.at(-1)?.routeId);
    record();
    return router.subscribe('onResolved', record);
  }, [router]);
}
