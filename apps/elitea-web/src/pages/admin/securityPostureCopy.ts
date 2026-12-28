/**
 * The words of the security signal posture card (ADR-0058 decision 9, E5.3,
 * issue 2405): a title per entry reason of `GET
 * /console/security_signals/posture` (E5.18; the reasons are the
 * `SecuritySignalPostureEntry.reason` list of v2.yaml), and the names of
 * the severities. The finding itself is the server's `message`.
 *
 * A reason this build does not know has no title here: the card then shows
 * the reason as it came, so a new server entry is never invisible.
 */
import { t } from '@/shared/i18n';

function reasonTitles(): Readonly<Record<string, string>> {
  return {
    store_disabled: t('pages.admin.securitySignals.posture.reason.store_disabled', 'The signal store is off'),
    inspection_disabled: t('pages.admin.securitySignals.posture.reason.inspection_disabled', 'Content inspection is off'),
    no_prompt_attack_detector_medium: t(
      'pages.admin.securitySignals.posture.reason.no_prompt_attack_detector_medium',
      'No prompt-attack detector of medium confidence or above',
    ),
    uninspected_modalities: t(
      'pages.admin.securitySignals.posture.reason.uninspected_modalities',
      'Modalities that are not inspected',
    ),
    client_keyed_rules_off: t(
      'pages.admin.securitySignals.posture.reason.client_keyed_rules_off',
      'Trusted proxy CIDRs are missing',
    ),
    key_missing: t('pages.admin.securitySignals.posture.reason.key_missing', 'A signal key is missing'),
    key_invalid: t('pages.admin.securitySignals.posture.reason.key_invalid', 'A signal key is not valid'),
    reconcile_window_shortened: t(
      'pages.admin.securitySignals.posture.reason.reconcile_window_shortened',
      'The reconcile window is clamped',
    ),
    reconcile_window_exceeds_retention: t(
      'pages.admin.securitySignals.posture.reason.reconcile_window_exceeds_retention',
      'The reconcile window is longer than the request log retention',
    ),
    sink_signals_off: t('pages.admin.securitySignals.posture.reason.sink_signals_off', 'An export sink receives no signals'),
    sink_paused: t('pages.admin.securitySignals.posture.reason.sink_paused', 'An export sink is paused'),
    sink_failing: t('pages.admin.securitySignals.posture.reason.sink_failing', 'An export sink is failing'),
    no_checkpoint_receiver: t(
      'pages.admin.securitySignals.posture.reason.no_checkpoint_receiver',
      'No external checkpoint receiver',
    ),
    no_dedicated_security_recipient: t(
      'pages.admin.securitySignals.posture.reason.no_dedicated_security_recipient',
      'No dedicated security recipient',
    ),
  };
}

/** The title of an entry; `undefined` for a reason this build does not know. */
export function postureReasonTitle(reason: string): string | undefined {
  const titles = reasonTitles();
  return Object.hasOwn(titles, reason) ? titles[reason] : undefined;
}

/** The severities of an entry, most severe first: the words of the access posture. */
export const SIGNAL_POSTURE_SEVERITIES = ['fail', 'warn', 'info'] as const;

export type SignalPostureSeverity = (typeof SIGNAL_POSTURE_SEVERITIES)[number];

/** The severity of an entry; one this build does not know reads as `info`, never as a failure. */
export function signalPostureSeverity(severity: string): SignalPostureSeverity {
  return (SIGNAL_POSTURE_SEVERITIES as readonly string[]).includes(severity)
    ? (severity as SignalPostureSeverity)
    : 'info';
}

/** The word of a severity, beside its icon (never colour alone). */
export function signalPostureSeverityLabel(severity: SignalPostureSeverity): string {
  switch (severity) {
    case 'fail':
      return t('pages.admin.securitySignals.posture.severity.fail', 'Failure');
    case 'warn':
      return t('pages.admin.securitySignals.posture.severity.warn', 'Warning');
    case 'info':
    default:
      return t('pages.admin.securitySignals.posture.severity.info', 'Worth knowing');
  }
}
