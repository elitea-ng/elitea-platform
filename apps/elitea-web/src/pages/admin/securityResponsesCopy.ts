/**
 * The words of the security signal responses (ADR-0058 decision 5, E5.14c,
 * issue 2677): the kinds, how long one lasts, and how one ended. Shared by
 * the rule's response bindings, Throttle user in a signal's drawer and the
 * Responses tab.
 */
import { t } from '@/shared/i18n';

/** The durations offered, in seconds; the platform's maximum is one day. */
export const RESPONSE_DURATIONS = [900, 3600, 14_400, 43_200, 86_400] as const;

export function durationText(seconds: number): string {
  if (seconds % 3600 === 0) return t('pages.admin.securityResponses.hours', '{{count}} h', { count: seconds / 3600 });
  return t('pages.admin.securityResponses.minutes', '{{count}} min', { count: Math.round(seconds / 60) });
}

export function responseKindLabel(kind: string): string {
  switch (kind) {
    case 'throttle_user':
      return t('pages.admin.securityResponses.kind.throttle', 'Throttle the person');
    case 'require_approval':
      return t('pages.admin.securityResponses.kind.approval', 'Require approval of sensitive tools');
    default:
      return kind;
  }
}

/** How a response ended; null while it is active. */
export function endedByLabel(endedBy: string | null): string {
  switch (endedBy) {
    case null:
      return t('pages.admin.securityResponses.state.active', 'Active');
    case 'expiry':
      return t('pages.admin.securityResponses.ended.expiry', 'Expired');
    case 'operator':
      return t('pages.admin.securityResponses.ended.operator', 'Ended early');
    case 'rule':
      return t('pages.admin.securityResponses.ended.rule', 'Rule unbound');
    case 'erasure':
      return t('pages.admin.securityResponses.ended.erasure', 'Account erased');
    default:
      return endedBy;
  }
}
