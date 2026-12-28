/** The confirmation before a backup is deleted (issue 3920). A refusal (a backup that still runs) stays in the dialog. */
import type { ReactNode } from 'react';

import type { ProjectBackupOutput } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DeleteEntityModal } from '@/shared/ui/DeleteEntityModal';
import { formatDateTime } from '@/shared/ui/grid-table';

import { faultText } from '../model/faults';

export interface DeleteBackupDialogProps {
  /** The backup to delete; undefined keeps the dialog closed. */
  readonly backup: ProjectBackupOutput | undefined;
  readonly confirming: boolean;
  readonly error: unknown;
  readonly onClose: () => void;
  readonly onConfirm: (backup: ProjectBackupOutput) => void;
}

export function DeleteBackupDialog({ backup, confirming, error, onClose, onConfirm }: DeleteBackupDialogProps): ReactNode {
  const refusal = error === null || error === undefined ? undefined : faultText(error, t('projectBackup.toast.deleteFailed', 'The backup could not be deleted.'));
  return (
    <DeleteEntityModal
      open={backup !== undefined}
      onClose={onClose}
      name={backup === undefined ? '' : formatDateTime(backup.created_at)}
      confirming={confirming}
      {...(refusal === undefined ? {} : { errorMessage: refusal })}
      copy={{
        title: t('projectBackup.delete.title', 'Delete this backup?'),
        textContent: t('projectBackup.delete.text', 'The backup made on '),
        confirmText: t('projectBackup.delete.confirm', 'Delete backup'),
      }}
      onConfirm={() => {
        if (backup !== undefined) onConfirm(backup);
      }}
    />
  );
}
