/**
 * DEV ONLY: client error reporting on the desktop harness (ADR-0058 E9.3,
 * E9.4a, E9.4b, E9.6). A fake host stands in for the four telemetry commands:
 *
 * - `telemetry_level` / `telemetry_set_level`: `&telemetry=errors` is a
 *   person who opted in; otherwise the desktop default, `default_off`, is
 *   `off`. `&telemetryPolicy=forbidden|required|managed` locks the level
 *   with that reason (a change is then refused, as the host refuses it).
 * - `telemetry_webview_error`: recorded.
 * - `telemetry_dump_preview` / `telemetry_send_dump`: `&dump` puts one crash
 *   dump of an earlier run on the device. A preview holds the dump's text
 *   under a new id (`hold: false` holds nothing, id 0); the send posts exactly
 *   that text to the report route through the page's API client (the
 *   harness's API stub answers it) and marks it sent. `&sendFails` makes the
 *   first send fail; the report stays held, so Send can be tried again.
 *
 * The report route is answered by the harness's API stub (`telemetryAnswer`,
 * called from `installApiStub` like the other fake endpoints), which records
 * each body, parsed and as sent. The stub replaces `window.fetch`, so a report
 * never becomes a browser request and the page's network log never sees one:
 * `sent` and `rawSent` ARE the network boundary, since every request the page
 * makes (the reporter's and the host's send) goes through that stub.
 * `window.__harness.telemetry` exposes the lists, and every host command
 * called, to the desktop journeys; `window.__harness.setTelemetryLevel` makes the change Settings ›
 * Privacy makes (`telemetry_set_level`, then `applyClientTelemetryLevel`), so
 * a journey can turn reports on in the same page as a positive control.
 */
import { eliteaFetch } from '@/shared/api/generated/mutator';
import { getReportClientErrorUrl } from '@/shared/api/generated/tracing/tracing';
import type { HostInvoke } from '@/shared/desktop/hostBridge';
import { applyClientTelemetryLevel, configureClientTelemetry, installGlobalErrorReporting, setTelemetryHost } from '@/shared/telemetry';

interface HarnessTelemetry {
  readonly webviewErrors: unknown[];
  /** Each report body the route received, parsed. */
  readonly sent: unknown[];
  /** Each report body the route received, as sent. */
  readonly rawSent: string[];
  /** Every telemetry command the page called on the host, in order. */
  readonly hostCalls: string[];
}

const record: HarnessTelemetry = { webviewErrors: [], sent: [], rawSent: [], hostCalls: [] };

/** The report route's answer for the API stub: 202, with the body recorded. */
export function telemetryAnswer(method: string, path: string, body: unknown): Response | undefined {
  if (method !== 'POST' || !path.endsWith('/telemetry/client')) return undefined;
  if (typeof body === 'string') record.rawSent.push(body);
  try {
    record.sent.push(typeof body === 'string' ? JSON.parse(body) : body);
  } catch {
    record.sent.push(body);
  }
  return new Response('{"accepted":true}', { status: 202, headers: { 'content-type': 'application/json' } });
}

/** The crash dump `&dump` leaves, scrubbed as the host would show it. */
const DUMP_TEXT = JSON.stringify(
  {
    error_class: 'panic',
    message: 'src/workspace.rs:42: index out of bounds in ~/code/app',
    app_version: '1.0.0',
    platform: 'macos',
    stack: '0: elitea_desktop::workspace::open\n1: tauri::run',
  },
  null,
  2,
);

type Locked = 'forbidden' | 'required' | 'managed' | null;

function lockedOf(params: URLSearchParams): Locked {
  const policy = params.get('telemetryPolicy');
  return policy === 'forbidden' || policy === 'required' || policy === 'managed' ? policy : null;
}

function createHarnessHost(params: URLSearchParams): HostInvoke {
  const locked = lockedOf(params);
  let level = locked === 'forbidden' ? 'off' : params.get('telemetry') === 'errors' || locked === 'required' ? 'errors' : 'off';
  let dumpSent = !params.has('dump');
  const held = new Set<number>();
  let nextId = 0;
  let failsLeft = params.has('sendFails') ? 1 : 0;
  const answer = () => ({ level, locked, ceiling: locked === 'forbidden' ? 'off' : 'errors' });
  const commands: Record<string, (args?: Record<string, unknown>) => Promise<unknown>> = {
    telemetry_level: () => Promise.resolve(answer()),
    telemetry_set_level: (args) => {
      if (locked !== null) return Promise.reject(new Error(`the telemetry level is locked (${locked})`));
      level = String(args?.['level']);
      return Promise.resolve(answer());
    },
    telemetry_webview_error: (args) => {
      record.webviewErrors.push(args?.['report']);
      return Promise.resolve(null);
    },
    telemetry_dump_preview: (args) => {
      const destination = window.location.origin;
      if (locked === 'forbidden') return Promise.resolve({ forbidden: true, no_policy: false, report: null, destination });
      if (dumpSent) return Promise.resolve({ forbidden: false, no_policy: false, report: null, destination });
      let id = 0;
      if (args?.['hold'] !== false) {
        nextId += 1;
        id = nextId;
        held.add(id);
      }
      return Promise.resolve({ forbidden: false, no_policy: false, report: { id, source: 'crash', text: DUMP_TEXT }, destination });
    },
    telemetry_send_dump: async (args) => {
      if (locked === 'forbidden') throw new Error('your organization does not allow error reports');
      const id = Number(args?.['id']);
      if (!held.has(id)) throw new Error('this report is no longer offered');
      if (failsLeft > 0) {
        failsLeft -= 1;
        throw new Error('the server did not accept the report (503)');
      }
      // The host's own HTTP: the held text, as is (here through the page's client, which the API stub answers).
      await eliteaFetch(getReportClientErrorUrl(), { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: DUMP_TEXT }, { background: true });
      dumpSent = true;
      held.clear();
      return null;
    },
  };
  return <T>(command: string, args?: Record<string, unknown>): Promise<T> => {
    record.hostCalls.push(command);
    const run = commands[command];
    return (run === undefined ? Promise.resolve(undefined) : run(args)) as Promise<T>;
  };
}

interface HarnessTelemetryHandle {
  /** What left the page, for `window.__harness.telemetry`. */
  readonly record: HarnessTelemetry;
  /** The person's choice in Settings › Privacy, made from a journey: resolves once the new level applies. */
  readonly setLevel: (level: 'off' | 'errors') => Promise<void>;
}

export function harnessTelemetry(params: URLSearchParams): HarnessTelemetryHandle {
  const invoke = createHarnessHost(params);
  // Settings › Privacy, the first-run notice and "Send report" find the fake host here.
  setTelemetryHost(invoke);
  configureClientTelemetry({ invoke, platform: 'macos' });
  installGlobalErrorReporting();
  const setLevel = async (level: 'off' | 'errors'): Promise<void> => {
    const answer = await invoke<{ level: 'off' | 'errors' }>('telemetry_set_level', { level });
    applyClientTelemetryLevel(answer.level);
  };
  return { record, setLevel };
}
