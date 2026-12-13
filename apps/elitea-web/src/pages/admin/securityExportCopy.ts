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
