/** What each action of a backup row does on the page (issue 3920): the calls, the toasts and the dialogs they open. */
import type { ProjectBackupOutput } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import type { ResultToastValue } from '@/shared/ui/ResultToast';

import type { BackupActions } from '../api/backupApi';
import type { BackupRowActions } from '../ui/BackupList';
import { faultText } from './faults';
import type { RestoreFlow } from './useRestoreFlow';

export interface BackupRowActionsDeps {
  readonly actions: BackupActions;
  readonly flow: RestoreFlow;
  readonly onToast: (toast: ResultToastValue) => void;
  readonly onDetails: (backup: ProjectBackupOutput) => void;
  readonly onDelete: (backup: ProjectBackupOutput) => void;
  readonly onRestoreOpen: () => void;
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
              : { severity: 'error', message: result.error.kind === 'http' ? (result.error.reason ?? downloadFailed) : downloadFailed },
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
