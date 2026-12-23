/**
 * The confirmation before a Project Request is approved. Approving one is the
 * only decision on this queue that does more than record an answer: it creates
 * the project, with the person who asked as its administrator
 * (`services/elitea-main/internal/api/v2/moderation/project_requests.go`).
 */
import Typography from '@mui/material/Typography';

import { BaseModal } from '@/shared/ui/BaseModal/BaseModal';
import { t } from '@/shared/i18n';

import type { AppRequestRow } from './api/adminAppRequestsApi';

export interface ApproveProjectRequestDialogProps {
  /** The Project Request being approved, or `null` when the dialog is closed. */
  readonly request: AppRequestRow | null;
  readonly onCancel: () => void;
  /** Absent: this user may not decide, so the dialog cannot be confirmed. */
  readonly onConfirm: (() => void) | undefined;
}

export function ApproveProjectRequestDialog({ request, onCancel, onConfirm }: ApproveProjectRequestDialogProps) {
  const requester = request === null || request.user_email === '' ? t('pages.admin.appRequests.approveProject.unknownRequester', 'the requester') : request.user_email;
  return (
    <BaseModal
      open={request !== null}
      variant="simple"
      title={t('pages.admin.appRequests.approveProject.title', 'Approve project request')}
      onClose={onCancel}
      onConfirm={onConfirm ?? onCancel}
      data-testid="admin-app-requests-approve-project"
      content={
        <Typography variant="bodyMedium">
          {t(
            'pages.admin.appRequests.approveProject.body',
            'Approving creates a project named “{{name}}”, and {{requester}} becomes its administrator.',
            { name: request?.entity_id ?? '', requester },
          )}
        </Typography>
      }
      actions={{
        confirmText: t('pages.admin.appRequests.approveProject.confirm', 'Approve and create project'),
        cancelText: t('pages.admin.appRequests.approveProject.cancel', 'Cancel'),
        confirmDisabled: onConfirm === undefined,
      }}
    />
  );
}
