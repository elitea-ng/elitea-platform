/**
 * DEV ONLY: client error reporting on the desktop harness (ADR-0058 E9.3,
 * E9.4a). A fake host answers `telemetry_level` (`&telemetry=errors` is a
 * person who opted in; otherwise the desktop default, `default_off`, is
 * `off`) and records each `telemetry_webview_error`; the report route is
 * answered here and each body recorded. `window.__harness.telemetry` exposes
 * both lists to the desktop journey.
 */
import type { HostInvoke } from '@/shared/desktop/hostBridge';
import { configureClientTelemetry, installGlobalErrorReporting } from '@/shared/telemetry';

interface HarnessTelemetry {
  readonly webviewErrors: unknown[];
  readonly sent: unknown[];
}

const REPORT_PATH = /\/telemetry\/client$/;

export function harnessTelemetry(params: URLSearchParams): HarnessTelemetry {
  const record: HarnessTelemetry = { webviewErrors: [], sent: [] };
  const level = params.get('telemetry') === 'errors' ? 'errors' : 'off';
  const invoke: HostInvoke = <T>(command: string, args?: Record<string, unknown>): Promise<T> => {
    if (command === 'telemetry_level') return Promise.resolve(level as T);
    if (command === 'telemetry_webview_error') record.webviewErrors.push(args?.['report']);
    return Promise.resolve(undefined as T);
  };
  const stubbed = window.fetch;
  // oxlint-disable-next-line no-restricted-properties -- dev-only harness: answers the report route the generated client calls.
  window.fetch = (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
    if (REPORT_PATH.test(new URL(url, window.location.origin).pathname)) {
      record.sent.push(typeof init?.body === 'string' ? JSON.parse(init.body) : init?.body);
      return Promise.resolve(new Response('{"accepted":true}', { status: 202, headers: { 'content-type': 'application/json' } }));
    }
    return stubbed(input, init);
  };
  configureClientTelemetry({ invoke, platform: 'macos' });
  installGlobalErrorReporting();
  return record;
}
