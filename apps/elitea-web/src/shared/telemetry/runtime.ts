/**
 * The app's one reporter and its level source (issue 2460 web, issue 2461
 * desktop webview).
 *
 * Web: the level is the web policy (`client_telemetry` of the platform
 * settings) with the person's saved choice applied (`resolveTelemetryLevel`).
 * Desktop: the host owns the level (policy file, managed level, the choice
 * in Settings) and answers `telemetry_level`; every scrubbed report is also
 * handed to the host (`telemetry_webview_error`), which keeps the latest one
 * beside its crash dumps. Until a level is known it is `off`: nothing is
 * sent before the policy has answered. An error of the first moments waits
 * in memory for that answer: it is sent when the level allows it, and
 * forgotten when it does not.
 */
import {
  resolveTelemetryLevel,
  type EffectiveTelemetryLevel,
  type TelemetryPolicySetting,
  type TelemetryReport,
} from '@elitea/client-core/telemetry';

import { getGetPlatformSettingsUrl } from '@/shared/api/generated/admin/admin';
import { getReportClientErrorUrl } from '@/shared/api/generated/tracing/tracing';
import { eliteaFetch } from '@/shared/api/generated/mutator';
import { appVersion } from '@/shared/config/appVersion';
import type { HostInvoke } from '@/shared/desktop/hostBridge';
import { readTelemetryChoice } from './levelStore';
import { createReporter, type ReportContext, type Reporter, type SendOutcome } from './reporter';
import { currentRouteTemplate } from './routeTemplate';

let level: EffectiveTelemetryLevel = 'off';
let reporter: Reporter | undefined;
/** The level source of the current session; `undefined` while paused. */
let refresh: (() => void) | undefined;
let focusListening = false;

type WaitingReport = readonly [error: unknown, context: ReportContext];
/** The errors caught while the first level of this session is being read; `undefined` once it is known. */
let waiting: WaitingReport[] | undefined;
/** An error screen that comes back again and again must not fill the memory. */
const MAX_WAITING = 5;

/** The level is known: what waited is reported under it, or forgotten when it is `off`. */
function settleWaiting(): void {
  const reports = waiting ?? [];
  waiting = undefined;
  for (const [error, context] of reports) reporter?.report(error, context);
}

function statusOf(error: unknown): number | undefined {
  const failure = (error as { failure?: { status?: unknown } } | null)?.failure;
  return typeof failure?.status === 'number' ? failure.status : undefined;
}

async function send(report: TelemetryReport): Promise<SendOutcome> {
  try {
    await eliteaFetch(
      getReportClientErrorUrl(),
      { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(report) },
      { background: true },
    );
    return 'sent';
  } catch (error) {
    return statusOf(error) === 403 ? 'forbidden' : 'failed';
  }
}

async function webLevel(): Promise<EffectiveTelemetryLevel> {
  const answer = await eliteaFetch<{ data?: { client_telemetry?: TelemetryPolicySetting } }>(
    getGetPlatformSettingsUrl(),
    { method: 'GET' },
    { background: true },
  );
  return resolveTelemetryLevel({ policy: answer.data?.client_telemetry, userChoice: readTelemetryChoice() }).level;
}

async function desktopLevel(invoke: HostInvoke): Promise<EffectiveTelemetryLevel> {
  // `{level, locked}`: the host applies the desktop policy, the managed level and the choice.
  const answer = await invoke<{ level?: unknown } | null>('telemetry_level');
  const level = answer?.level;
  return level === 'errors' || level === 'errors_and_performance' ? level : 'off';
}

/** The desktop's operating system, the platform a desktop report names. */
function desktopPlatform(): string {
  const agent = typeof navigator === 'undefined' ? '' : navigator.userAgent;
  if (agent.includes('Mac')) return 'macos';
  if (agent.includes('Windows')) return 'windows';
  return 'linux';
}

interface ClientTelemetryOptions {
  /** The host's `invoke` in the desktop build; absent on the web. */
  readonly invoke?: HostInvoke | undefined;
  readonly platform?: string;
}

/**
 * Build the page's one reporter (first call only) and read the level. Called
 * once a session exists (`useClientTelemetry`); a later call, after another
 * sign-in, only re-reads the level: the per-minute and per-page-load caps and
 * a 403's stop hold for the whole page load. Until the new level is known it
 * is `off`.
 */
export function configureClientTelemetry(options: ClientTelemetryOptions = {}): void {
  const { invoke } = options;
  level = 'off';
  waiting = [];
  reporter ??= createReporter({
    level: () => level,
    send,
    appVersion: appVersion(),
    platform: options.platform ?? (invoke === undefined ? 'web' : desktopPlatform()),
    ...(invoke === undefined
      ? {}
      : { mirror: (report: TelemetryReport) => void invoke('telemetry_webview_error', { report }).catch(() => undefined) }),
  });
  const read = (): void => {
    void (invoke === undefined ? webLevel() : desktopLevel(invoke))
      .then((resolved) => {
        if (refresh !== read) return;
        level = resolved;
        settleWaiting();
      })
      .catch(() => {
        if (refresh !== read) return;
        level = 'off';
        waiting = undefined;
      });
  };
  refresh = read;
  read();
  // Desktop: the device management may change the managed level while the app
  // runs (E9.13), so the host is asked again whenever the window regains focus.
  if (invoke !== undefined && !focusListening && typeof window !== 'undefined') {
    focusListening = true;
    window.addEventListener('focus', () => refresh?.());
  }
}

/**
 * The person changed the level in Settings › Privacy (E9.6): the new
 * effective level applies from the next error, without a reload. Does
 * nothing before `configureClientTelemetry`: no session, nothing to send.
 */
export function applyClientTelemetryLevel(next: EffectiveTelemetryLevel): void {
  if (reporter === undefined) return;
  level = next;
  settleWaiting();
}

/** The session ended: send nothing until a new session has read its level. */
export function pauseClientTelemetry(): void {
  refresh = undefined;
  level = 'off';
  waiting = undefined;
}

/** Report one caught error. Does nothing before `configureClientTelemetry`, and never throws. */
export function reportClientError(error: unknown, context: Omit<ReportContext, 'route'>): void {
  const full = { ...context, route: currentRouteTemplate() };
  if (waiting === undefined) reporter?.report(error, full);
  else if (waiting.length < MAX_WAITING) waiting.push([error, full]);
}
