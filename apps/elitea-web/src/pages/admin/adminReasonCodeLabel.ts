/**
 * What the console calls the reason code of an administration action
 * (ADR-0059 decision 6, "Dangerous actions") and of an elevation (decision 5).
 * The dangerous-action dialog offers the first list; the access history shows
 * both. A code this build does not know is shown as the server wrote it.
 */
import { t } from '@/shared/i18n';

export function reasonCodeLabel(code: string): string {
  switch (code) {
    case 'incident':
      return t('pages.admin.dangerous.code.incident', 'Incident');
    case 'request':
      return t('pages.admin.dangerous.code.request', 'Request');
    case 'maintenance':
      return t('pages.admin.dangerous.code.maintenance', 'Maintenance');
    case 'correction':
      return t('pages.admin.dangerous.code.correction', 'Correction');
    case 'offboarding':
      return t('pages.admin.dangerous.code.offboarding', 'Offboarding');
    case 'identity_outage':
      return t('pages.admin.accessHistory.reasonCode.identityOutage', 'Identity outage');
    case 'recovery':
      return t('pages.admin.accessHistory.reasonCode.recovery', 'Recovery');
    case 'other':
      return t('pages.admin.dangerous.code.other', 'Other');
    default:
      return code;
  }
}
