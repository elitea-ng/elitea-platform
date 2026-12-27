/**
 * The numbers and the words of the Client health card (ADR-0058 §12,
 * E9.12, issue 2704), from `GET /console/security_signals/client_health`.
 * Pure functions, so the card renders what they return and a table test
 * pins them.
 *
 * A kind with no report says WHY there is none, from its policy: reporting
 * is forbidden, it is off by default (each person turns it on), or it is on
 * and the clients are simply quiet. "No reports" alone would read as "all
 * good" for a kind that cannot report at all.
 */
import { t } from '@/shared/i18n';

import type { ClientHealth } from './api/adminSecuritySignalsApi';

/** Why a kind holds no report. */
export type ClientQuietReason = 'forbidden' | 'off_by_default' | 'quiet' | 'unknown';

/** The reason of a kind with no report, from its policy. */
export function quietReason(policy: string): ClientQuietReason {
  switch (policy) {
    case 'forbidden':
      return 'forbidden';
    case 'default_off':
      return 'off_by_default';
    case 'default_on':
    case 'required':
      return 'quiet';
    default:
      return 'unknown';
  }
}

export function quietReasonText(reason: ClientQuietReason): string {
  switch (reason) {
    case 'forbidden':
      return t('pages.admin.securitySignals.clientHealth.quiet.forbidden', 'No reports: reporting is forbidden for this client.');
    case 'off_by_default':
      return t(
        'pages.admin.securitySignals.clientHealth.quiet.offByDefault',
        'No reports: reporting is off by default, and only people who turned it on in Settings send them.',
      );
    case 'quiet':
      return t('pages.admin.securitySignals.clientHealth.quiet.quiet', 'No reports: reporting is on and no client reported an error.');
    case 'unknown':
    default:
      return t('pages.admin.securitySignals.clientHealth.quiet.unknown', 'No reports. The reporting policy could not be read.');
  }
}

export function kindLabel(kind: string): string {
  switch (kind) {
    case 'web':
      return t('pages.admin.securitySignals.clientHealth.kind.web', 'Web');
    case 'desktop':
      return t('pages.admin.securitySignals.clientHealth.kind.desktop', 'Desktop');
    case 'mobile':
      return t('pages.admin.securitySignals.clientHealth.kind.mobile', 'Mobile');
    default:
      return kind;
  }
}

export function policyLabel(policy: string): string {
  switch (policy) {
    case 'forbidden':
      return t('pages.admin.securitySignals.clientHealth.policy.forbidden', 'Forbidden');
    case 'default_off':
      return t('pages.admin.securitySignals.clientHealth.policy.defaultOff', 'Off by default');
    case 'default_on':
      return t('pages.admin.securitySignals.clientHealth.policy.defaultOn', 'On by default');
    case 'required':
      return t('pages.admin.securitySignals.clientHealth.policy.required', 'Required');
    default:
      return t('pages.admin.securitySignals.clientHealth.policy.unknown', 'Unknown');
  }
}

/** One point of the sparkline: the hour and every kind's reports. */
export interface HourPoint {
  readonly start: number;
  readonly reports: number;
}

/** The series, oldest hour first, every kind summed. */
export function hourPoints(health: ClientHealth): HourPoint[] {
  return health.hours.map((hour) => ({
    start: Date.parse(hour.start),
    reports: hour.web + hour.desktop + hour.mobile,
  }));
}

/** The reports of the 24 hours (the window itself may hold more, up to 7 days). */
export function lastDayTotal(health: ClientHealth): number {
  return hourPoints(health).reduce((sum, point) => sum + point.reports, 0);
}

/** How many version rows the card lists. */
export const VERSION_ROWS = 5;
