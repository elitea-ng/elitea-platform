import type { EffectiveTelemetryLevel, TelemetryHiddenReason } from '@elitea/client-core/telemetry';

/**
 * The words of the error-reports control in Settings and of the first-run notice (ADR-0058 §12,
 * E9.7): where reports go, what a report holds and never holds, and that device signals are not
 * reports. The web and desktop say the same (`features/client-telemetry/model/privacyCopy.ts`).
 * The app has no translation library: source strings, in one place.
 */
export const TELEMETRY_COPY = {
  title: 'Error reports',
  controlLabel: 'Send error reports',
  levels: { off: 'Off', errors: 'Errors', errors_and_performance: 'Errors and performance' } satisfies Record<EffectiveTelemetryLevel, string>,
  hidden: {
    managed: 'Managed by your organization.',
    required: 'Your organization requires error reports, at the level it set.',
    forbidden: 'Your organization has turned error reports off. Nothing is sent.',
  } satisfies Record<TelemetryHiddenReason, string>,
  destination: (host: string | null) =>
    host ? `Error reports go to ${host}, your workspace’s own server, and nowhere else.` : 'Error reports go to your workspace’s own server, and nowhere else.',
  sentTitle: 'A report holds:',
  sent: [
    'The kind of error',
    'Its message, with addresses, tokens and personal folder names removed',
    'The app version, the platform and the system version',
    'A support reference, when a request failed',
  ],
  neverTitle: 'A report never holds:',
  never: ['Conversation content', 'Your files or attachments', 'Screenshots'],
  deviceSignals:
    'This choice is about error reports only. Security events your organization records, such as a refused action, are not error reports and do not follow this choice.',
  failed: 'The setting could not be saved. Try again.',
  notice: {
    title: 'About error reports',
    off: 'Error reports are off. Nothing is sent until you turn them on in Settings › Error reports.',
    on: 'Error reports are on. You can turn them off in Settings › Error reports.',
    managed: 'Your organization sets error reports on this device.',
    ok: 'Got it',
    openSettings: 'Open Settings',
  },
} as const;

/** The statement under the control and in the notice, as lines of text. */
export function telemetryStatement(host: string | null): string {
  return [
    TELEMETRY_COPY.destination(host),
    `${TELEMETRY_COPY.sentTitle} ${TELEMETRY_COPY.sent.join('; ')}.`,
    `${TELEMETRY_COPY.neverTitle} ${TELEMETRY_COPY.never.join('; ')}.`,
    TELEMETRY_COPY.deviceSignals,
  ].join('\n\n');
}

/**
 * The words of "Send report" (ADR-0058 E9.14): the error screen's button, the Settings row and the
 * preview. The app has no translation library: source strings, in one place.
 */
export const SEND_REPORT_COPY = {
  button: 'Send report',
  settingsTitle: 'Latest error',
  settingsSubtitle: 'Kept on this device. Nothing is sent until you choose to send it.',
  previewTitle: 'Send this report?',
  previewIntro: 'This is the exact text that will be sent. Nothing else is added.',
  destination: (host: string | null) =>
    host ? `It goes to ${host}, your workspace’s own server, and nowhere else.` : 'It goes to your workspace’s own server, and nowhere else.',
  send: 'Send',
  sending: 'Sending…',
  cancel: 'Cancel',
  sent: 'Report sent. Thank you.',
  done: 'Done',
  failed: 'The report could not be sent. Try again.',
  forbidden: 'Your organization has turned error reports off. The report was not sent and stays on this device.',
  hiddenForbidden: 'Your organization has turned error reports off, so this report cannot be sent.',
} as const;
