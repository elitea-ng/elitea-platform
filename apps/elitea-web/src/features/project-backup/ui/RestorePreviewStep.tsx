/**
 * Step 2 of a restore (issue 3920): the preview. It says what the restore would
 * create, rename and leave out, lets the person untick categories, and names what
 * they will have to connect again. Nothing is written until "Start restore".
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { BackupCategoryId, RestorePreviewOutput } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { formatDateTime } from '@/shared/ui/grid-table';

import { CATEGORY_ORDER, cannotRestoreText, chatsRestoreText, unavailableText } from '../model/categories';
import type { RestoreFlow } from '../model/useRestoreFlow';
import { CategoryChoice, type CategoryRow } from './CategoryChoice';
import { FaultNotice } from './FaultNotice';
import { ReconnectListView } from './ReconnectListView';
import { RestorePeopleTable } from './RestorePeopleTable';
import { RestorePreviewFacts } from './RestorePreviewFacts';
import { RestoreTargetChoice } from './RestoreTargetChoice';

const notChosenLine = (unticked: boolean): string[] =>
  unticked ? [t('projectBackup.preview.notChosen', 'In the file, not chosen. Tick the box to restore it.')] : [];

function rowsOf(preview: RestorePreviewOutput, flow: RestoreFlow): CategoryRow[] {
  return CATEGORY_ORDER.flatMap((category) => {
    const plan = preview.categories.find((entry) => entry.category === category);
    if (plan === undefined) return [];
    const choosable = plan.in_archive && plan.selectable;
    const restorable = plan.restorable_count;
    const count =
      restorable === undefined || restorable === plan.count
        ? t('projectBackup.preview.inFile', '{{total}} in the file.', { total: plan.count })
        : t('projectBackup.preview.restorableOf', '{{restorable}} of {{total}} can be restored.', { restorable, total: plan.count });
    return [
      {
        category,
        checked: choosable && flow.selected.has(category),
        disabled: !choosable,
        note: choosable ? count : unavailableText(plan.in_archive ? plan.unavailable_reason : 'not_in_archive'),
        details: [
          ...(category === CHATS && choosable ? [chatsRestoreText()] : []),
          ...notChosenLine(choosable && !flow.selected.has(category)),
          ...(plan.cannot_restore ?? []).map((entry) => cannotRestoreText(entry.reason, entry.count)),
        ],
      },
    ];
  });
}

function UploadNotice({ flow, preview }: { readonly flow: RestoreFlow; readonly preview: RestorePreviewOutput }): ReactNode {
  if (flow.source?.kind !== 'file') return null;
  return (
    <Box sx={uploadSx} data-testid="restore-upload-notice">
      <Typography variant="bodySmall" sx={mutedSx}>
        {t('projectBackup.preview.uploadKept', 'The file you uploaded stays on the server until {{date}} so that you can start the restore. You can delete it now.', {
          date: formatDateTime(preview.expires_at),
        })}
      </Typography>
      <BaseBtn variant="secondary" size="small" onClick={flow.discardUpload} disabled={flow.discarding} data-testid="restore-discard-upload">
        {t('projectBackup.preview.discardUpload', 'Delete the uploaded file')}
      </BaseBtn>
      {flow.discardError === undefined || flow.discardError === null ? null : (
        <FaultNotice error={flow.discardError} fallback={t('projectBackup.preview.discardFailed', 'The uploaded file could not be deleted.')} />
      )}
    </Box>
  );
}

export function RestorePreviewStep({ flow, preview }: { readonly flow: RestoreFlow; readonly preview: RestorePreviewOutput }): ReactNode {
  return (
    <Box sx={columnSx} data-testid="restore-preview">
      <Typography variant="bodySmall" sx={mutedSx}>
        {t('projectBackup.preview.source', 'Backup made {{date}}. Nothing has been written yet.', { date: formatDateTime(preview.source.created_at) })}
      </Typography>
      <UploadNotice flow={flow} preview={preview} />
      <Box component="section" sx={sectionSx}>
        <Typography variant="labelMedium" component="h3">
          {t('projectBackup.preview.categories', 'What to restore')}
        </Typography>
        <CategoryChoice rows={rowsOf(preview, flow)} onToggle={flow.toggle} label={t('projectBackup.preview.categoriesLabel', 'Categories to restore')} />
      </Box>
      <RestorePreviewFacts preview={preview} />
      <RestorePeopleTable plan={preview.categories.find((plan) => plan.category === 'members')} />
      <Box component="section" sx={sectionSx} data-testid="restore-block-reconnect">
        <Typography variant="labelMedium" component="h3">
          {t('projectBackup.preview.reconnect', 'You will have to connect these again')}
        </Typography>
        <ReconnectListView reconnect={preview.reconnect} />
      </Box>
      <RestoreTargetChoice targets={preview.targets} mode={flow.mode} onMode={flow.setMode} name={flow.name} onName={flow.setName} />
      {flow.startError === undefined || flow.startError === null ? null : (
        <FaultNotice error={flow.startError} fallback={t('projectBackup.restore.startFailed', 'The restore could not be started.')} />
      )}
    </Box>
  );
}

const columnSx = { display: 'flex', flexDirection: 'column', gap: 2 } as const;
const sectionSx = { display: 'flex', flexDirection: 'column', gap: 1 } as const;
const uploadSx = { display: 'flex', flexDirection: 'column', gap: 1, alignItems: 'flex-start' } as const;
const mutedSx = { color: 'role.textMuted' } as const;
const CHATS: BackupCategoryId = 'chats';
