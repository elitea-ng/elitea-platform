import { log } from '@/lib/log';
import type { ErrorSource } from '@/telemetry/reporter';

/**
 * The global error hooks of the mobile reporter (ADR-0058 E9.5):
 *
 * - React Native's `ErrorUtils` global handler, chained: the handler that was
 *   there before (the red box in development, the crash in a release build)
 *   still runs, after the report is handed over;
 * - Hermes' promise rejection tracker for unhandled rejections. React Native
 *   installs one only in development, to warn; ours keeps that warning there.
 *
 * Both only hand the error to the reporter; the reporter decides whether
 * anything is sent.
 */

type GlobalHandler = (error: unknown, isFatal?: boolean) => void;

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
}

function runtimeHosts(): GlobalHosts {
  const scope = globalThis as { ErrorUtils?: ErrorUtilsLike; HermesInternal?: RejectionTrackerHost };
  return { errorUtils: scope.ErrorUtils, hermes: scope.HermesInternal, isDev: __DEV__ };
}

/** Installs both hooks. Returns what it installed, so a test can see a missing host. */
export function installGlobalHandlers(
  report: (error: unknown, source: ErrorSource) => void,
  hosts: GlobalHosts = runtimeHosts(),
): { errors: boolean; rejections: boolean } {
  let errors = false;
  const errorUtils = hosts.errorUtils;
  if (errorUtils !== undefined) {
    const previous = errorUtils.getGlobalHandler();
    errorUtils.setGlobalHandler((error, isFatal) => {
      try {
        report(error, 'global');
      } catch {
        // Reporting never stands between the error and the previous handler.
      }
      previous(error, isFatal);
    });
    errors = true;
  }
  let rejections = false;
  const enable = hosts.hermes?.enablePromiseRejectionTracker;
  if (enable !== undefined) {
    enable.call(hosts.hermes, {
      allRejections: true,
      onUnhandled: (_id, rejection) => {
        try {
          report(rejection, 'rejection');
        } catch {
          // as above
        }
        if (hosts.isDev) log.warn('possible unhandled promise rejection', { error: rejection });
      },
    });
    rejections = true;
  }
  return { errors, rejections };
}
