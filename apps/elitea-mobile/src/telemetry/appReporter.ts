import { Platform } from 'react-native';

import { sessionApiClient } from '@/api/client';
import { getClientVersion } from '@/api/clientVersion';
import { devicePlatform } from '@/auth/deviceInfo';
import { appActivity } from '@/lib/appActivity';
import { isEndingSession, isSuspendingWorkspace, registerWipeHook } from '@/security/endSession';
import { getManagedConfig } from '@/security/managedConfig';
import { getPolicyState } from '@/security/policy';
import { getSession } from '@/state/session';
import { installGlobalHandlers } from '@/telemetry/globalHandlers';
import { storedTelemetryLevel, telemetryNoticeAcknowledged } from '@/telemetry/levelStore';
import { keepLocalReport } from '@/telemetry/localReport';
import { createReporter, sendReport, type ErrorSource, type TelemetryContext } from '@/telemetry/reporter';

/**
 * The app's one reporter (ADR-0058 E9.5), wired to the session, the policy,
 * the stored choice, the lock and the API client. `startErrorReporting()`
 * (root layout) installs the global hooks; the error boundaries call
 * `reportError`.
 */

/**
 * Ready only for a workspace signed in with the native sign-in (the route
 * refuses a personal access token) whose token-response policy is in force,
 * never while the session is ending or being put aside, and never before the
 * first-run notice about error reports was acknowledged (E9.7).
 */
export async function appTelemetryContext(): Promise<TelemetryContext> {
  const session = getSession();
  const { policy, source } = getPolicyState();
  const signedIn =
    session.serverOrigin !== null &&
    session.credential?.kind === 'oauth' &&
    source === 'server' &&
    !session.ending &&
    !isEndingSession() &&
    !isSuspendingWorkspace();
  const ready = signedIn && (await telemetryNoticeAcknowledged());
  return {
    ready,
    policy: policy.client_telemetry,
    userChoice: ready ? await storedTelemetryLevel() : null,
    // The MDM level (E9.7): read at the moment of the error, never stored.
    managedLevel: getManagedConfig().telemetryLevel ?? undefined,
    locked: appActivity.isLocked,
    // The local report slot (E9.14) needs only a native sign-in whose policy is known, not the notice.
    local: signedIn,
  };
}

function deviceFacts() {
  const os = Platform.Version;
  return {
    app_version: getClientVersion(),
    platform: devicePlatform(),
    ...(os === undefined || os === null ? {} : { os_version: String(os) }),
  };
}

export const appReporter = createReporter({
  context: appTelemetryContext,
  send: (body) => sendReport(sessionApiClient(), body),
  device: deviceFacts,
  keep: keepLocalReport,
});

/** Hands one error to the app's reporter. Never throws; the promise settles when the report is done. */
export function reportError(error: unknown, source: ErrorSource): Promise<void> {
  return appReporter.report(error, source);
}

// A wipe or a switch drops the waiting report and lets a new workspace's policy decide again.
registerWipeHook('telemetry_reporter', () => appReporter.reset());

let started = false;

/** Installs the global error hooks and sends a report that waited behind the lock on unlock. Once. */
export function startErrorReporting(): void {
  if (started) return;
  started = true;
  installGlobalHandlers(reportError);
  appActivity.addEventListener('change', (state) => {
    if (state === 'active') void appReporter.flush();
  });
}
