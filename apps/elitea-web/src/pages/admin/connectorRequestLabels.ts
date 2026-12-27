import { t } from '@/shared/i18n';

/** The words for a connector request's state; the raw value stays the filter value and the test id. */
export function connectorStateLabel(state: string): string {
  switch (state) {
    case 'submitted':
      return t('pages.admin.connectorRequests.state.submitted', 'Waiting for a decision');
    case 'approved':
      return t('pages.admin.connectorRequests.state.approved', 'Approved');
    case 'rejected':
      return t('pages.admin.connectorRequests.state.rejected', 'Rejected');
    case 'withdrawn':
      return t('pages.admin.connectorRequests.state.withdrawn', 'Withdrawn by the requester');
    case 'draft':
      return t('pages.admin.connectorRequests.state.draft', 'Draft');
    default:
      return humanizeKey(state);
  }
}

/** "project_management" as "Project management", for a value the console has no word for. */
export function humanizeKey(value: string): string {
  const spaced = value.replaceAll(/[_-]+/gu, ' ').trim();
  return spaced === '' ? value : spaced.charAt(0).toUpperCase() + spaced.slice(1);
}
