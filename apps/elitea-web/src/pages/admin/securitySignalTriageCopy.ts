/**
 * The words of the drawer's triage and evidence (E5.5b issue 2670, E5.4b
 * issue 2669): the review states a reviewer sets, the review and access
 * reason codes, and the run step kinds. A code this build does not know is
 * shown as it is.
 */
import { t } from '@/shared/i18n';

function unknown(value: string): string {
  return t('pages.admin.securitySignals.unknownValue', 'Unknown ({{value}})', { value });
}

export function reviewReasonLabel(code: string): string {
  switch (code) {
    case 'expected_activity':
      return t('pages.admin.securitySignals.respond.reason.expectedActivity', 'Expected activity');
    case 'test_traffic':
      return t('pages.admin.securitySignals.respond.reason.testTraffic', 'Test traffic');
    case 'detector_error':
      return t('pages.admin.securitySignals.respond.reason.detectorError', 'Detector error');
    case 'confirmed_abuse':
      return t('pages.admin.securitySignals.respond.reason.confirmedAbuse', 'Confirmed abuse');
    case 'other':
      return t('pages.admin.securitySignals.respond.reason.other', 'Other');
    default:
      return unknown(code);
  }
}

export function accessReasonLabel(code: string): string {
  switch (code) {
    case 'incident_investigation':
      return t('pages.admin.securitySignals.evidence.reason.incident', 'Incident investigation');
    case 'user_report':
      return t('pages.admin.securitySignals.evidence.reason.userReport', 'A user report');
    case 'legal_request':
      return t('pages.admin.securitySignals.evidence.reason.legal', 'A legal request');
    case 'routine_review':
      return t('pages.admin.securitySignals.evidence.reason.routine', 'Routine review');
    case 'other':
      return t('pages.admin.securitySignals.evidence.reason.other', 'Other');
    case 'legal_hold':
      return t('pages.admin.securitySignals.reidentify.reason.legalHold', 'A legal hold');
    default:
      return unknown(code);
  }
}

export function stepKindLabel(kind: string): string {
  switch (kind) {
    case 'model_call':
      return t('pages.admin.securitySignals.evidence.kind.modelCall', 'Model call');
    case 'tool_call':
      return t('pages.admin.securitySignals.evidence.kind.toolCall', 'Tool call');
    case 'retrieval':
      return t('pages.admin.securitySignals.evidence.kind.retrieval', 'Retrieval');
    case 'approval':
      return t('pages.admin.securitySignals.evidence.kind.approval', 'Approval');
    case 'delegation':
      return t('pages.admin.securitySignals.evidence.kind.delegation', 'Delegation');
    case 'cap':
      return t('pages.admin.securitySignals.evidence.kind.cap', 'Cap');
    case 'error':
      return t('pages.admin.securitySignals.evidence.kind.error', 'Error');
    case 'output':
      return t('pages.admin.securitySignals.evidence.kind.output', 'Output');
    default:
      return unknown(kind);
  }
}

/** The status of a referenced side, when it holds no content. */
export function contentStatusText(status: string): string {
  switch (status) {
    case 'expired':
      return t('pages.admin.securitySignals.evidence.status.expired', 'The step content expired.');
    case 'empty':
      return t('pages.admin.securitySignals.evidence.status.empty', 'The step side was empty.');
    case 'not_stored':
      return t('pages.admin.securitySignals.evidence.status.notStored', 'The step content was not stored.');
    default:
      return unknown(status);
  }
}
