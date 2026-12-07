/**
 * DEV ONLY: client error reporting on the desktop harness (ADR-0058 E9.3,
 * E9.4a). A fake host answers `telemetry_level` (`&telemetry=errors` is a
 * person who opted in; otherwise the desktop default, `default_off`, is
 * `off`) and records each `telemetry_webview_error`. The report route is
 * answered by the harness's API stub (`telemetryAnswer`, called from
 * `installApiStub` like the other fake endpoints), which records each body.
 * `window.__harness.telemetry` exposes both lists to the desktop journey.
 */
import type { HostInvoke } from '@/shared/desktop/hostBridge';
import { configureClientTelemetry, installGlobalErrorReporting } from '@/shared/telemetry';

interface HarnessTelemetry {
  readonly webviewErrors: unknown[];
  readonly sent: unknown[];
}

const record: HarnessTelemetry = { webviewErrors: [], sent: [] };

/** The report route's answer for the API stub: 202, with the body recorded. */
export function telemetryAnswer(method: string, path: string, body: unknown): Response | undefined {
  if (method !== 'POST' || !path.endsWith('/telemetry/client')) return undefined;
  try {
    record.sent.push(typeof body === 'string' ? JSON.parse(body) : body);
  } catch {
    record.sent.push(body);
  }
  return new Response('{"accepted":true}', { status: 202, headers: { 'content-type': 'application/json' } });
}

export function harnessTelemetry(params: URLSearchParams): HarnessTelemetry {
  const level = params.get('telemetry') === 'errors' ? 'errors' : 'off';
  const invoke: HostInvoke = <T>(command: string, args?: Record<string, unknown>): Promise<T> => {
    if (command === 'telemetry_level') return Promise.resolve({ level, locked: null } as T);
    if (command === 'telemetry_webview_error') record.webviewErrors.push(args?.['report']);
    return Promise.resolve(undefined as T);
  };
  configureClientTelemetry({ invoke, platform: 'macos' });
  installGlobalErrorReporting();
  return record;
}
