/**
 * The words of the Export tab (ADR-0058 section 6, E5.10, issue 2412): a
 * name per sink status, identity mode, error class and test outcome, as the
 * sink read route and the test route return them. A value this build does
 * not know is shown as it came.
 */
import { t } from '@/shared/i18n';

import type { ExportSinkStatus } from './securityExportModel';

export function exportStatusLabel(status: ExportSinkStatus): string {
  switch (status) {
    case 'ok':
      return t('pages.admin.securityExport.status.ok', 'Delivering');
    case 'failing':
      return t('pages.admin.securityExport.status.failing', 'Failing');
    case 'paused':
      return t('pages.admin.securityExport.status.paused', 'Paused');
    case 'off':
    default:
      return t('pages.admin.securityExport.status.off', 'Not delivering');
  }
}

/** Why the export does not deliver to the sink (`delivery` other than `active`). */
export function deliveryOffSentence(delivery: string): string {
  switch (delivery) {
    case 'disabled':
      return t('pages.admin.securityExport.delivery.disabled', 'The sink is disabled.');
    case 'administrator_sinks_disabled':
      return t(
        'pages.admin.securityExport.delivery.administratorSinksDisabled',
        'Administrator sinks are switched off by the operator (main.auditExport.administratorSinks.enabled).',
      );
    default:
      return delivery;
  }
}

export function identityModeLabel(mode: string): string {
  switch (mode) {
    case 'identified':
      return t('pages.admin.securityExport.identity.identified', 'Identified');
    case 'pseudonymous':
      return t('pages.admin.securityExport.identity.pseudonymous', 'Pseudonymous');
    default:
      return mode;
  }
}

export function originLabel(origin: string): string {
  switch (origin) {
    case 'operator':
      return t('pages.admin.securityExport.origin.operator', 'Operator');
    case 'administrator':
      return t('pages.admin.securityExport.origin.administrator', 'Administrator');
    default:
      return origin;
  }
}

export function errorClassLabel(errorClass: string): string {
  switch (errorClass) {
    case 'credential_refused':
      return t('pages.admin.securityExport.error.credentialRefused', 'The receiver refused the credential');
    case 'transient':
      return t('pages.admin.securityExport.error.transient', 'A transient failure (retried)');
    case 'permanent':
      return t('pages.admin.securityExport.error.permanent', 'A permanent failure (dead-lettered)');
    default:
      return errorClass;
  }
}

export function testOutcomeLabel(outcome: string): string {
  switch (outcome) {
    case 'delivered':
      return t('pages.admin.securityExport.test.delivered', 'Delivered');
    case 'refused':
      return t('pages.admin.securityExport.test.refused', 'Refused');
    case 'failed':
      return t('pages.admin.securityExport.test.failed', 'Failed');
    default:
      return outcome;
  }
}

/** The age of the oldest event a sink has not received, in words; a dash while the sink has no position. */
export function lagLabel(seconds: number | null | undefined): string {
  if (seconds === null || seconds === undefined) return '—';
  if (seconds <= 0) return t('pages.admin.securityExport.lag.none', 'Up to date');
  if (seconds < 60) return t('pages.admin.securityExport.lag.seconds', '{{count}} s', { count: seconds });
  if (seconds < 3600) return t('pages.admin.securityExport.lag.minutes', '{{count}} min', { count: Math.floor(seconds / 60) });
  if (seconds < 86400) return t('pages.admin.securityExport.lag.hours', '{{count}} h', { count: Math.floor(seconds / 3600) });
  return t('pages.admin.securityExport.lag.days', '{{count}} d', { count: Math.floor(seconds / 86400) });
}

/** How many events wait for a sink; a dash while the sink has no position. */
export function backlogLabel(backlog: number | null | undefined): string {
  if (backlog === null || backlog === undefined) return '—';
  return t('pages.admin.securityExport.backlog.count', '{{count}} waiting', { count: backlog });
}
