/** What each action of a backup row does on the page (issue 3920): the calls, the toasts and the dialogs they open. */
import type { ProjectBackupOutput } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import type { ResultToastValue } from '@/shared/ui/ResultToast';

import type { BackupActions } from '../api/backupApi';
import type { BackupRowActions } from '../ui/BackupList';
import { codedFaultText, faultText } from './faults';
import type { RestoreFlow } from './useRestoreFlow';

export interface BackupRowActionsDeps {
  readonly actions: BackupActions;
  readonly flow: RestoreFlow;
  readonly onToast: (toast: ResultToastValue) => void;
  readonly onDetails: (backup: ProjectBackupOutput) => void;
  readonly onDelete: (backup: ProjectBackupOutput) => void;
  readonly onRestoreOpen: () => void;
}

/**
 * Why a download was refused. The download route answers 503 only when it could not write the audit record
 * (`backup.audit_unavailable`) and 404 for a backup that is gone or not ready, so the status carries the code.
 */
function downloadRefusal(error: { readonly kind: string; readonly status?: number; readonly reason?: string | undefined }, fallback: string): string {
  if (error.kind !== 'http') return fallback;
  const coded = error.status === 503 ? codedFaultText('backup.audit_unavailable') : error.status === 404 ? codedFaultText('backup.not_found') : undefined;
  return coded ?? error.reason ?? fallback;
}

export function useBackupRowActions({ actions, flow, onToast, onDetails, onDelete, onRestoreOpen }: BackupRowActionsDeps): BackupRowActions {
  const downloadFailed = t('projectBackup.toast.downloadFailed', 'The backup could not be downloaded.');
  return {
    onDownload: (backup) =>
      actions.download.mutate(backup.id, {
        onSuccess: (result) =>
          onToast(
            result.ok
              ? { severity: 'success', message: t('projectBackup.toast.downloaded', 'The download started.') }
              : { severity: 'error', message: downloadRefusal(result.error, downloadFailed) },
          ),
        onError: (error) => onToast({ severity: 'error', message: faultText(error, downloadFailed) }),
      }),
    onRestore: (backup) => {
      // A restore that runs keeps its dialog: a second archive is not chosen over it.
      if (!flow.busy) {
        flow.reset();
        flow.chooseKept(backup);
      }
      onRestoreOpen();
    },
    onCancel: (backup) =>
      actions.cancel.mutate(backup.id, {
        onError: (error) => onToast({ severity: 'error', message: faultText(error, t('projectBackup.toast.cancelFailed', 'The backup could not be canceled.')) }),
      }),
    onDelete: (backup) => {
      actions.remove.reset();
      onDelete(backup);
    },
    onDetails,
  };
}
