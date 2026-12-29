/**
 * "Restore a backup" (issue 3920): three steps in one dialog. The state is the
 * page's `RestoreFlow`, so the dialog can be closed while a restore runs and
 * opened again on the same progress.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';

import { isActive } from '../model/backupState';
import type { RestoreFlow } from '../model/useRestoreFlow';
import { RestoreJobView } from './RestoreJobView';
import { RestorePreviewStep } from './RestorePreviewStep';
import { RestoreSourceStep } from './RestoreSourceStep';

export interface RestoreDialogProps {
  readonly open: boolean;
  readonly onClose: () => void;
  readonly flow: RestoreFlow;
}

function titleOf(step: RestoreFlow['step']): string {
  switch (step) {
    case 'source':
      return t('projectBackup.restore.titleSource', 'Restore a backup');
    case 'preview':
      return t('projectBackup.restore.titlePreview', 'Restore: what will happen');
    case 'job':
      return t('projectBackup.restore.titleJob', 'Restore');
  }
}

function ActionBar({ flow, onClose }: { readonly flow: RestoreFlow; readonly onClose: () => void }): ReactNode {
  if (flow.step === 'source') {
    return (
      <>
        <BaseBtn variant="secondary" onClick={onClose}>
          {t('projectBackup.restore.close', 'Close')}
        </BaseBtn>
        <BaseBtn variant="contained" disabled={flow.source === undefined || flow.previewing} onClick={flow.runPreview} data-testid="restore-preview-button">
          {t('projectBackup.restore.showPreview', 'Show preview')}
        </BaseBtn>
      </>
    );
  }
  if (flow.step === 'preview') {
    return (
      <>
        <BaseBtn variant="secondary" onClick={flow.back} data-testid="restore-back">
          {t('projectBackup.restore.back', 'Back')}
        </BaseBtn>
        <BaseBtn variant="contained" disabled={!flow.canStart || flow.starting} onClick={flow.start} data-testid="restore-start">
          {t('projectBackup.restore.start', 'Start restore')}
        </BaseBtn>
      </>
    );
  }
  const running = flow.job === undefined || isActive(flow.job.state);
  return (
    <>
      {running ? (
        <BaseBtn variant="secondary" disabled={flow.canceling || flow.job === undefined || flow.job.cancel_requested === true} onClick={flow.cancelJob} data-testid="restore-cancel">
          {t('projectBackup.restore.cancel', 'Cancel restore')}
        </BaseBtn>
      ) : null}
      <BaseBtn
        variant="contained"
        onClick={() => {
          if (!running) flow.reset();
          onClose();
        }}
        data-testid="restore-done"
      >
        {running ? t('projectBackup.restore.hide', 'Close, it keeps running') : t('projectBackup.restore.done', 'Done')}
      </BaseBtn>
    </>
  );
}

export function RestoreDialog({ open, onClose, flow }: RestoreDialogProps): ReactNode {
  return (
    <BaseModal
      open={open}
      onClose={onClose}
      title={titleOf(flow.step)}
      fullscreen="wide"
      content={
        <Box data-testid={`restore-step-${flow.step}`}>
          {flow.step === 'source' ? <RestoreSourceStep flow={flow} /> : null}
          {flow.step === 'preview' && flow.preview !== undefined ? <RestorePreviewStep flow={flow} preview={flow.preview} /> : null}
          {flow.step === 'job' ? <RestoreJobView flow={flow} /> : null}
        </Box>
      }
      actions={{ node: <ActionBar flow={flow} onClose={onClose} /> }}
      data-testid="restore-dialog"
    />
  );
}
