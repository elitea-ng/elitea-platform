/** Step 1 of a restore: the archive (an uploaded file or a kept backup) and, when it is encrypted, its passphrase. */
import { useRef, type ChangeEvent, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { formatDateTime } from '@/shared/ui/grid-table';

import type { RestoreFlow } from '../model/useRestoreFlow';
import { formatBytes } from '../model/size';
import { faultCodeOf } from '../model/faults';
import { FaultNotice } from './FaultNotice';
import { PassphraseFields } from './PassphraseFields';

export interface RestoreSourceStepProps {
  readonly flow: RestoreFlow;
}

function SourceName({ flow }: { readonly flow: RestoreFlow }): ReactNode {
  const { source } = flow;
  if (source === undefined) {
    return (
      <Typography variant="bodyMedium" data-testid="restore-source-none">
        {t('projectBackup.restore.noFile', 'No file chosen yet.')}
      </Typography>
    );
  }
  return (
    <Typography variant="bodyMedium" data-testid="restore-source-name">
      {source.kind === 'file'
        ? t('projectBackup.restore.fileChosen', '{{name}} ({{size}})', { name: source.file.name, size: formatBytes(source.file.size) })
        : t('projectBackup.restore.keptChosen', 'The backup made {{date}}', { date: formatDateTime(source.backup.created_at) })}
    </Typography>
  );
}

export function RestoreSourceStep({ flow }: RestoreSourceStepProps): ReactNode {
  const input = useRef<HTMLInputElement>(null);
  const onFile = (event: ChangeEvent<HTMLInputElement>): void => {
    flow.chooseFile(event.target.files?.[0]);
    // The same file can be chosen again after a refusal.
    event.target.value = '';
  };
  const kept = flow.source?.kind === 'kept';
  return (
    <Box sx={columnSx}>
      <Typography variant="bodyMedium">
        {t(
          'projectBackup.restore.sourceIntro',
          'Choose a backup file. You see what the restore would do before anything is written. Nothing is replaced: a name that is taken gets " (restored)".',
        )}
      </Typography>
      <Box sx={rowSx}>
        <SourceName flow={flow} />
        {kept ? null : (
          <>
            <input ref={input} type="file" hidden onChange={onFile} data-testid="restore-file-input" aria-label={t('projectBackup.restore.fileInput', 'Backup file')} />
            <BaseBtn variant="secondary" onClick={() => input.current?.click()} data-testid="restore-choose-file">
              {flow.source === undefined ? t('projectBackup.restore.chooseFile', 'Choose a file') : t('projectBackup.restore.changeFile', 'Choose another file')}
            </BaseBtn>
          </>
        )}
      </Box>
      {flow.needsPassphrase ? (
        <PassphraseFields passphrase={flow.passphrase} onPassphrase={flow.setPassphrase} minLength={0} forReading />
      ) : null}
      {flow.previewError === undefined || flow.previewError === null ? null : (
        <FaultNotice error={flow.previewError} fallback={t('projectBackup.restore.previewFailed', 'The file could not be read. Nothing was written.')} />
      )}
      {faultCodeOf(flow.previewError) === BUSY ? (
        <BaseBtn variant="secondary" onClick={flow.runPreview} disabled={flow.previewing} data-testid="restore-busy-retry">
          {t('projectBackup.restore.busyRetry', 'Try again')}
        </BaseBtn>
      ) : null}
    </Box>
  );
}

const BUSY = 'backup.busy';
const columnSx = { display: 'flex', flexDirection: 'column', gap: 2 } as const;
const rowSx = { display: 'flex', alignItems: 'center', gap: 2, flexWrap: 'wrap' } as const;
