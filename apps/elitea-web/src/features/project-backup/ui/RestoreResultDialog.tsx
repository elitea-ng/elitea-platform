/**
 * The result of one past restore (issue 3920): the same view the restore dialog
 * ends with, so the list of what to connect again, with its links, can be read
 * again after the dialog is gone.
 */
import type { ReactNode } from 'react';

import type { ProjectRestoreOutput } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';
import { formatDateTime } from '@/shared/ui/grid-table';

import { RestoreJobBody } from './RestoreJobView';

export interface RestoreResultDialogProps {
  /** The restore to show; undefined keeps the dialog closed. */
  readonly restore: ProjectRestoreOutput | undefined;
  /** The project the restore is listed under. */
  readonly projectId: string;
  readonly onClose: () => void;
}

export function RestoreResultDialog({ restore, projectId, onClose }: RestoreResultDialogProps): ReactNode {
  return (
    <BaseModal
      open={restore !== undefined}
      onClose={onClose}
      title={t('projectBackup.history.dialogTitle', 'Restore of {{date}}', { date: restore === undefined ? '' : formatDateTime(restore.created_at) })}
      content={restore === undefined ? null : <RestoreJobBody job={restore} readProjectId={projectId} />}
      data-testid="restore-result-dialog"
    />
  );
}
