import {
  resolveTelemetryLevel,
  scrubReport,
  type EffectiveTelemetryLevel,
  type TelemetryLevel,
  type TelemetryPolicySetting,
  type TelemetryReport,
} from '@elitea/client-core/telemetry';

import type { ApiClient } from '@/api/client';
import { isApiError, supportRefOfError, unwrap } from '@/api/errors';

/**
 * The mobile error reporter (ADR-0058 §12, E9.5): a render crash, an uncaught
 * error or an unhandled rejection becomes one client error report, sent to
 * the signed-in workspace's own `POST /api/v2/telemetry/client` and to nobody
 * else. The same behaviour as the web reporter (E9.3):
 *
 * - The level is `resolveTelemetryLevel` over the workspace policy of this
 *   device's kind (the token response's `client_policy.client_telemetry`),
 *   the person's stored choice and a managed level (none yet: the MDM key is
 *   E9.7). At `off` nothing is built. The mobile default is `default_off`.
 * - The report is built from the error only (class, message, stack, versions,
 *   platform, the support reference of a failed call) and passed through the
 *   shared scrubber (`scrubReport`), so no other field, and no conversation
 *   content, can be in it.
 * - Safeguards: one report per fingerprint per minute, 5 a minute, 20 a
 *   session; a report that fails to send is dropped (no retry, no offline
 *   queue) and is never reported itself; the workspace's `forbidden` policy,
 *   or the server's `telemetry_forbidden`, stops the reporter for the
 *   session (a missing policy sends nothing without stopping it).
 * - Nothing is sent before a workspace is signed in and its policy is known.
 *   While the app is locked one report waits in memory (a send would need the
 *   session's token); it goes on unlock and is dropped on a wipe.
 */

export type ErrorSource = 'render' | 'global' | 'rejection';

export const REPORT_LIMITS = Object.freeze({
  /** The same fingerprint is reported at most once in this window. */
  fingerprintWindowMs: 60_000,
  /** At most this many reports in any minute. */
  perMinute: 5,
  /** At most this many reports in one session (process). */
  perSession: 20,
});

const MINUTE_MS = 60_000;

/**
 * Errors that came out of sending a report (the API client's own failure
 * objects, or a send that threw). Shared by `sendReport` and every reporter,
 * so such an error is never reported, wherever it surfaces again.
 */
const reporterFailures = new WeakSet<object>();

function markReporterFailure(error: unknown): void {
  if (error !== null && typeof error === 'object') reporterFailures.add(error);
}

function isReporterFailure(error: unknown): boolean {
  return error !== null && typeof error === 'object' && reporterFailures.has(error);
}

/** What the reporter needs to know about the app at the moment of an error. */
export interface TelemetryContext {
  /** A workspace is signed in with its own session and the policy of its token response is known. */
  ready: boolean;
  policy: TelemetryPolicySetting | null;
  userChoice: EffectiveTelemetryLevel | null;
  managedLevel?: unknown;
  /** The app is behind its lock: a send would need the session's token. */
  locked: boolean;
}

export interface DeviceFacts {
  app_version: string;
  platform: string;
  os_version?: string;
}

export type ReportBody = TelemetryReport & { readonly level: TelemetryLevel };

/** `forbidden`: the server refused this kind; the reporter stops. `failed`: dropped. */
export type SendOutcome = 'sent' | 'forbidden' | 'failed';

export interface ReporterDeps {
  context: () => Promise<TelemetryContext>;
  send: (body: ReportBody) => Promise<SendOutcome>;
  device: () => DeviceFacts;
  now?: () => number;
}

export interface Reporter {
  /** Reports one error. Never throws; resolves once the report is sent, queued or dropped. */
  report: (error: unknown, source: ErrorSource) => Promise<void>;
  /** Sends the report that waited behind the lock, if the app may still send it. */
  flush: () => Promise<void>;
  /** A wipe or a workspace switch: the waiting report, the fingerprints and the stop are forgotten. */
  reset: () => void;
  isStopped: () => boolean;
}

function errorFields(error: unknown): { error_class: string; message: string; stack?: string } {
  if (error instanceof Error) {
    return { error_class: error.name || 'Error', message: error.message, ...(error.stack ? { stack: error.stack } : {}) };
  }
  // A rejection with a value that is not an Error: its class only. The value
  // itself could be anything the app held (a response, a message), so it is
  // never sent.
  return { error_class: error === null ? 'null' : typeof error, message: '' };
}

/** The report of one error, scrubbed: only the report's own fields survive. */
export function buildReport(error: unknown, source: ErrorSource, device: DeviceFacts, at: number): TelemetryReport {
  const supportReference = supportRefOfError(error);
  return scrubReport({
    ...errorFields(error),
    ...device,
    ...(supportReference === undefined ? {} : { support_reference: supportReference }),
    breadcrumbs: [{ type: 'error', at: new Date(at).toISOString(), code: `mobile.${source}` }],
  });
}

/** Errors of one kind at one place share a fingerprint: class, message and the top of the stack. */
export function fingerprintOf(report: TelemetryReport): string {
  const top = (report.stack ?? '').split('\n').slice(0, 2).join('\n');
  return `${report.error_class}\u0000${report.message}\u0000${top}`;
}

export function createReporter(deps: ReporterDeps): Reporter {
  const now = deps.now ?? Date.now;
  const fingerprints = new Map<string, number>();
  let recent: number[] = [];
  let sessionCount = 0;
  let stopped = false;
  let waiting: ReportBody | null = null;

  const stop = () => {
    stopped = true;
    waiting = null;
  };

  const admit = (fingerprint: string): boolean => {
    const at = now();
    const last = fingerprints.get(fingerprint);
    if (last !== undefined && at - last < REPORT_LIMITS.fingerprintWindowMs) return false;
    recent = recent.filter((t) => at - t < MINUTE_MS);
    if (recent.length >= REPORT_LIMITS.perMinute || sessionCount >= REPORT_LIMITS.perSession) return false;
    fingerprints.set(fingerprint, at);
    recent.push(at);
    sessionCount += 1;
    return true;
  };

  /** The level to send at now, or null: nothing may be sent (and `forbidden` stops the reporter). */
  const levelNow = async (): Promise<{ level: TelemetryLevel; locked: boolean } | null> => {
    let context: TelemetryContext;
    try {
      context = await deps.context();
    } catch {
      return null;
    }
    if (!context.ready) return null;
    const resolved = resolveTelemetryLevel({
      policy: context.policy,
      userChoice: context.userChoice,
      managedLevel: context.managedLevel,
    });
    if (resolved.control === 'hidden' && resolved.reason === 'forbidden') {
      // The workspace's own `forbidden` stops the reporter for the session. A
      // policy that is missing or unreadable (read as forbidden) sends nothing
      // now but does not latch: the next token response may carry one.
      if (context.policy?.policy === 'forbidden') stop();
      return null;
    }
    if (resolved.level === 'off') return null;
    return { level: resolved.level, locked: context.locked };
  };

  const send = async (body: ReportBody): Promise<void> => {
    let outcome: SendOutcome;
    try {
      outcome = await deps.send(body);
    } catch (error) {
      markReporterFailure(error);
      outcome = 'failed';
    }
    if (outcome === 'forbidden') stop();
  };

  const report = async (error: unknown, source: ErrorSource): Promise<void> => {
    try {
      if (stopped || isReporterFailure(error)) return;
      const decision = await levelNow();
      if (decision === null || stopped) return;
      // Behind the lock only one report can wait: a later one is dropped
      // before it uses any of the budget.
      if (decision.locked && waiting !== null) return;
      const scrubbed = buildReport(error, source, deps.device(), now());
      // The budget counts every report sent or queued, a send that then fails
      // included: refunding a failure would turn a failing route into retries.
      if (!admit(fingerprintOf(scrubbed))) return;
      const body: ReportBody = { ...scrubbed, level: decision.level };
      if (decision.locked) {
        waiting = body;
        return;
      }
      await send(body);
    } catch {
      // The reporter never adds an error of its own.
    }
  };

  const flush = async (): Promise<void> => {
    const body = waiting;
    if (body === null || stopped) return;
    try {
      const decision = await levelNow();
      if (decision === null || decision.locked || waiting !== body) return;
      waiting = null;
      await send({ ...body, level: decision.level });
    } catch {
      // as above
    }
  };

  return {
    report,
    flush,
    reset: () => {
      waiting = null;
      stopped = false;
      fingerprints.clear();
      recent = [];
    },
    isStopped: () => stopped,
  };
}

/** Posts one report with the app's API client. Never throws. */
export async function sendReport(client: ApiClient, body: ReportBody): Promise<SendOutcome> {
  const { breadcrumbs, ...fields } = body;
  try {
    await unwrap(
      client.POST('/telemetry/client', {
        body: { ...fields, ...(breadcrumbs === undefined ? {} : { breadcrumbs: breadcrumbs.map((crumb) => ({ ...crumb })) }) },
      }),
    );
    return 'sent';
  } catch (error) {
    markReporterFailure(error);
    if (isApiError(error) && error.status === 403 && error.code === 'telemetry_forbidden') return 'forbidden';
    return 'failed';
  }
}
