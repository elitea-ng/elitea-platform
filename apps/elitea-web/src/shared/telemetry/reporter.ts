/**
 * The client error reporter (ADR-0058 section 12, issue 2460).
 *
 * One error becomes one report: built from the error, scrubbed by the shared
 * scrubber (`@elitea/client-core/telemetry`, the same rules the server runs
 * again), and posted to `POST /api/v2/telemetry/client`. Nothing leaves the
 * page unscrubbed, and nothing leaves at all while the level is `off`.
 *
 * Safeguards, so a render loop cannot flood the server:
 * - one report per fingerprint (error class, scrubbed message, first stack
 *   frame) per minute;
 * - at most 5 reports per minute and 20 per page session;
 * - a 403 answer (`telemetry_forbidden`, `telemetry_level_not_allowed`) stops
 *   reporting for the rest of the session;
 * - the reporter never throws: a failure inside it is swallowed.
 *
 * No React, MUI or i18n import: the boundaries call it from places where
 * none of those may be mounted.
 */
import { scrubReport, type EffectiveTelemetryLevel, type TelemetryReport } from '@elitea/client-core/telemetry';

export const REPORTS_PER_MINUTE = 5;
export const REPORTS_PER_SESSION = 20;
export const FINGERPRINT_WINDOW_MS = 60_000;

/** Where the error was caught. */
type ReportSource = 'boundary' | 'route' | 'window' | 'rejection';

export interface ReportContext {
  readonly source: ReportSource;
  /** The route template the page showed, never a full URL. */
  readonly route?: string | undefined;
  readonly supportReference?: string | undefined;
}

/** The outcome of one send: `forbidden` stops the reporter. */
export type SendOutcome = 'sent' | 'forbidden' | 'failed';

interface ReporterDeps {
  /** The effective level, or `off` while it is not known yet. */
  readonly level: () => EffectiveTelemetryLevel;
  readonly send: (report: TelemetryReport) => Promise<SendOutcome>;
  readonly appVersion: string;
  readonly platform: string;
  readonly now?: () => number;
  /** Called with each scrubbed report as well as the send (the desktop host keeps the latest). */
  readonly mirror?: (report: TelemetryReport) => void;
}

export interface Reporter {
  report(error: unknown, context: ReportContext): void;
}

function describe(error: unknown): { errorClass: string; message: string; stack?: string } {
  if (error instanceof Error) {
    return {
      errorClass: error.name === '' ? 'Error' : error.name,
      message: error.message,
      ...(typeof error.stack === 'string' ? { stack: error.stack } : {}),
    };
  }
  return { errorClass: typeof error, message: typeof error === 'string' ? error : '' };
}

/** The first stack line that names a frame; the fingerprint's third part. */
function firstFrame(stack: string | undefined): string {
  if (stack === undefined) return '';
  return (
    stack
      .split('\n')
      .map((line) => line.trim())
      .find((line) => line.startsWith('at ') || line.includes('@')) ?? ''
  );
}

/** The report a caught error becomes, after the shared scrubber. */
function buildReport(
  error: unknown,
  context: ReportContext,
  deps: Pick<ReporterDeps, 'appVersion' | 'platform' | 'level'>,
): TelemetryReport {
  const { errorClass, message, stack } = describe(error);
  return scrubReport({
    error_class: errorClass,
    message,
    stack,
    app_version: deps.appVersion,
    platform: deps.platform,
    route: context.route,
    support_reference: context.supportReference,
    breadcrumbs: [{ type: 'error', at: new Date().toISOString(), ...(context.route ? { route: context.route } : {}) }],
  });
}

export function createReporter(deps: ReporterDeps): Reporter {
  const now = deps.now ?? Date.now;
  const lastByFingerprint = new Map<string, number>();
  let recent: number[] = [];
  let sessionCount = 0;
  let stopped = false;

  const admit = (fingerprint: string, at: number): boolean => {
    const last = lastByFingerprint.get(fingerprint);
    if (last !== undefined && at - last < FINGERPRINT_WINDOW_MS) return false;
    recent = recent.filter((t) => at - t < 60_000);
    if (recent.length >= REPORTS_PER_MINUTE || sessionCount >= REPORTS_PER_SESSION) return false;
    lastByFingerprint.set(fingerprint, at);
    recent.push(at);
    sessionCount += 1;
    return true;
  };

  const report = (error: unknown, context: ReportContext): void => {
    if (stopped || deps.level() === 'off') return;
    const built = buildReport(error, context, deps);
    const fingerprint = [built.error_class, built.message, firstFrame(built.stack)].join('\u0000');
    if (!admit(fingerprint, now())) return;
    deps.mirror?.(built);
    void deps
      .send(built)
      .then((outcome) => {
        if (outcome === 'forbidden') stopped = true;
      })
      .catch(() => undefined);
  };

  return {
    report(error, context) {
      try {
        report(error, context);
      } catch {
        // The reporter must never be the second error.
      }
    },
  };
}
