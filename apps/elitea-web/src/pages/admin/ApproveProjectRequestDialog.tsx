/**
 * The confirmation before a Project Request is approved. Approving one is the
 * only decision on this queue that does more than record an answer: it creates
 * the project, with the person who asked as its administrator
 * (`services/elitea-main/internal/api/v2/moderation/project_requests.go`).
 */
import Button from '@mui/material/Button';
import Dialog from '@mui/material/Dialog';
import DialogActions from '@mui/material/DialogActions';
import DialogContent from '@mui/material/DialogContent';
import DialogContentText from '@mui/material/DialogContentText';
import DialogTitle from '@mui/material/DialogTitle';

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
    <Dialog open={request !== null} onClose={onCancel} maxWidth="sm" fullWidth data-testid="admin-app-requests-approve-project">
      <DialogTitle>{t('pages.admin.appRequests.approveProject.title', 'Approve project request')}</DialogTitle>
      <DialogContent>
        <DialogContentText>
          {t(
            'pages.admin.appRequests.approveProject.body',
            'Approving creates a project named “{{name}}”, and {{requester}} becomes its administrator.',
            { name: request?.entity_id ?? '', requester },
          )}
        </DialogContentText>
      </DialogContent>
      <DialogActions>
        <Button onClick={onCancel}>{t('pages.admin.appRequests.approveProject.cancel', 'Cancel')}</Button>
        <Button
          variant="contained"
          onClick={onConfirm}
          disabled={onConfirm === undefined}
          data-testid="admin-app-requests-approve-project-confirm"
        >
          {t('pages.admin.appRequests.approveProject.confirm', 'Approve and create project')}
        </Button>
      </DialogActions>
    </Dialog>
  );
}
