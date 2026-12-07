import { log } from '@/lib/log';
import type { ErrorSource } from '@/telemetry/reporter';

/**
 * The global error hooks of the mobile reporter (ADR-0058 E9.5):
 *
 * - React Native's `ErrorUtils` global handler, chained: the handler that was
 *   there before (the red box in development, the crash in a release build)
 *   still runs. For a FATAL error it runs once the report settled, or after
 *   `FATAL_REPORT_WAIT_MS` at most, because it ends the process and a report
 *   still on its way would be lost; a non-fatal error goes on at once;
 * - Hermes' promise rejection tracker for unhandled rejections. A rejection
 *   counts only when no handler was attached within
 *   `REJECTION_GRACE_MS` (`onHandled` cancels it), so a promise awaited a
 *   moment later is not reported. React Native installs a tracker only in
 *   development, to warn; ours keeps that warning there.
 *
 * Both only hand the error to the reporter; the reporter decides whether
 * anything is sent.
 */

type GlobalHandler = (error: unknown, isFatal?: boolean) => void;
type Report = (error: unknown, source: ErrorSource) => Promise<void> | void;

/** The longest a fatal error waits for its report before the previous handler ends the process. */
export const FATAL_REPORT_WAIT_MS = 2000;
/** How long a rejection may stay without a handler before it counts as unhandled. */
export const REJECTION_GRACE_MS = 2000;

export interface ErrorUtilsLike {
  getGlobalHandler: () => GlobalHandler;
  setGlobalHandler: (handler: GlobalHandler) => void;
}

export interface RejectionTrackerHost {
  enablePromiseRejectionTracker?: (options: {
    allRejections: boolean;
    onUnhandled: (id: number, rejection: unknown) => void;
    onHandled?: (id: number) => void;
  }) => void;
}

export interface GlobalHosts {
  errorUtils?: ErrorUtilsLike;
  hermes?: RejectionTrackerHost;
  /** Development builds keep a warning for an unhandled rejection. */
  isDev?: boolean;
  /** Overrides (tests): the fatal wait and the rejection grace, in milliseconds. */
  fatalWaitMs?: number;
  rejectionGraceMs?: number;
}

function settleWithin(work: Promise<void> | void, ms: number): Promise<void> {
  return new Promise<void>((resolve) => {
    const timer = setTimeout(resolve, ms);
    Promise.resolve(work)
      .catch(() => undefined)
      .then(() => {
        clearTimeout(timer);
        resolve();
      });
  });
}

function safely(report: Report, error: unknown, source: ErrorSource): Promise<void> | void {
  try {
    return report(error, source);
  } catch {
    // Reporting never stands between the error and the previous handler.
    return undefined;
  }
}

function runtimeHosts(): GlobalHosts {
  const scope = globalThis as { ErrorUtils?: ErrorUtilsLike; HermesInternal?: RejectionTrackerHost };
  return { errorUtils: scope.ErrorUtils, hermes: scope.HermesInternal, isDev: __DEV__ };
}

/** Installs both hooks. Returns what it installed, so a test can see a missing host. */
export function installGlobalHandlers(report: Report, hosts: GlobalHosts = runtimeHosts()): { errors: boolean; rejections: boolean } {
  let errors = false;
  const errorUtils = hosts.errorUtils;
  if (errorUtils !== undefined) {
    const previous = errorUtils.getGlobalHandler();
    const fatalWait = hosts.fatalWaitMs ?? FATAL_REPORT_WAIT_MS;
    errorUtils.setGlobalHandler((error, isFatal) => {
      const reporting = safely(report, error, 'global');
      if (isFatal === true) {
        void settleWithin(reporting, fatalWait).then(() => previous(error, isFatal));
      } else {
        previous(error, isFatal);
      }
    });
    errors = true;
  }
  let rejections = false;
  const enable = hosts.hermes?.enablePromiseRejectionTracker;
  if (enable !== undefined) {
    const grace = hosts.rejectionGraceMs ?? REJECTION_GRACE_MS;
    const pending = new Map<number, ReturnType<typeof setTimeout>>();
    enable.call(hosts.hermes, {
      allRejections: true,
      onUnhandled: (id, rejection) => {
        const earlier = pending.get(id);
        if (earlier !== undefined) clearTimeout(earlier);
        pending.set(
          id,
          setTimeout(() => {
            pending.delete(id);
            void safely(report, rejection, 'rejection');
            if (hosts.isDev) log.warn('possible unhandled promise rejection', { error: rejection });
          }, grace),
        );
      },
      onHandled: (id) => {
        const timer = pending.get(id);
        if (timer === undefined) return;
        clearTimeout(timer);
        pending.delete(id);
      },
    });
    rejections = true;
  }
  return { errors, rejections };
}
