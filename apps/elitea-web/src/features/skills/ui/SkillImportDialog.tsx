import type { ReactNode } from 'react';
import { useEffect, useId, useRef } from 'react';

import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';
import { ImportConflictNotice, ImportMatchList } from '@/shared/ui/ImportConflict';

import { skillConflictView, type SkillConflictView } from '../lib/skillImportConflict';
import type { PendingSkillImport } from '../model/useSkillImportFlow';
import type { SkillImportRequest } from '../model/types';

export interface SkillImportDialogProps {
  readonly pending: PendingSkillImport | undefined;
  readonly isSubmitting: boolean;
  readonly pickedId: string | undefined;
  readonly onPick: (id: string) => void;
  readonly onCancel: () => void;
  readonly onSubmit: (choice: Pick<SkillImportRequest, 'onConflict' | 'targetId' | 'expectedBase' | 'expectedBases'>) => void;
}

function PreviewBody({ pending }: { readonly pending: PendingSkillImport }): ReactNode {
  const { preview, file } = pending;
  return (
    <Box sx={columnSx}>
      <Typography variant="headingSmall">{preview.name}</Typography>
      <Typography>{preview.description}</Typography>
      <Typography variant="bodySmall">
        {t('skills.import.file', 'File')}: {file.name}
      </Typography>
      {preview.fileCount > 0 && preview.kind === 'archive' && (
        <Typography variant="bodySmall">
          {t('skills.import.packageFileCount', 'Included package files: {{count}}', { count: preview.fileCount })}
        </Typography>
      )}
      {preview.instructions !== undefined && preview.instructions !== '' && (
        <Box component="section" aria-labelledby="skill-import-instructions-label" sx={{ display: 'flex', flexDirection: 'column', gap: 0.5 }}>
          <Typography id="skill-import-instructions-label" variant="bodySmall">
            {t('skills.import.instructions', 'Instructions')}
          </Typography>
          <Box component="pre" tabIndex={0} aria-labelledby="skill-import-instructions-label" data-testid="skill-import-preview-instructions" sx={instructionsSx}>
            {preview.instructions}
          </Box>
        </Box>
      )}
      {preview.pluginSkills && preview.pluginSkills.length > 0 && (
        <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1, mt: 0.5 }}>
          {preview.pluginSkills.map((skillName) => (
            <Chip key={skillName} size="small" label={skillName} />
          ))}
        </Box>
      )}
    </Box>
  );
}

function ConflictBody({ view, pending, pickedId, onPick, reasonId }: { readonly view: SkillConflictView; readonly pending: PendingSkillImport; readonly pickedId: string | undefined; readonly onPick: (id: string) => void; readonly reasonId: string }): ReactNode {
  return (
    <Box sx={columnSx}>
      <ImportConflictNotice title={view.title} lines={view.lines} testId="skill-import-conflict">
        {view.pickable.length > 0 && (
          <ImportMatchList
            legend={t('skills.import.conflict.pickLegend', 'Skills with this name')}
            options={view.pickable.map((match) => ({
              id: match.id,
              name: match.existing_name,
              createdAt: match.created_at,
              disabledReason: undefined,
            }))}
            value={pickedId}
            onChange={onPick}
            testId="skill-import-matches"
          />
        )}
      </ImportConflictNotice>
      {view.canOfferReplace && view.replaceReason !== undefined && (
        // In the content, under the question: the footer has one fixed row, and a sentence there crowds the buttons.
        <Typography id={reasonId} component="output" variant="bodySmall" sx={reasonSx} data-testid="skill-import-replace-reason">
          {view.replaceReason}
        </Typography>
      )}
      <PreviewBody pending={pending} />
    </Box>
  );
}

interface ConflictActionsProps {
  readonly view: SkillConflictView;
  readonly isSubmitting: boolean;
  /** The id of the sentence that says why Replace cannot run. */
  readonly reasonId: string;
  readonly onCancel: () => void;
  readonly onDuplicate: () => void;
  readonly onReplace: () => void;
}

/** Cancel, the duplicate and Replace, in that order; focus starts on Cancel, and a Replace that cannot run says why. */
function ConflictActions({ view, isSubmitting, reasonId, onCancel, onDuplicate, onReplace }: ConflictActionsProps): ReactNode {
  const cancelRef = useRef<HTMLButtonElement>(null);
  // Cancel is the safe default. It cannot take focus while a write is under way (the buttons are disabled),
  // and a conflict that answers a write appears before the write has ended, so focus is taken once it has.
  useEffect(() => {
    if (!isSubmitting) cancelRef.current?.focus();
  }, [isSubmitting]);
  return (
    <Box sx={actionsSx}>
      <BaseBtn ref={cancelRef} variant="secondary" disabled={isSubmitting} onClick={onCancel} data-testid="skill-import-cancel">
        {t('shared.ui.baseModal.cancel', 'Cancel')}
      </BaseBtn>
      <BaseBtn variant="secondary" disabled={isSubmitting} onClick={onDuplicate} data-testid="skill-import-duplicate">
        {view.duplicateLabel}
      </BaseBtn>
      {view.canOfferReplace && (
        <BaseBtn
          variant="contained"
          color="primary"
          loading={isSubmitting}
          disabled={isSubmitting || view.replaceReason !== undefined}
          aria-describedby={view.replaceReason === undefined ? undefined : reasonId}
          onClick={onReplace}
          data-testid="skill-import-replace"
        >
          {t('skills.import.conflict.replace', 'Replace')}
        </BaseBtn>
      )}
    </Box>
  );
}

export function SkillImportDialog({ pending, isSubmitting, pickedId, onPick, onCancel, onSubmit }: SkillImportDialogProps): ReactNode {
  const reasonId = useId();
  const conflict = pending?.conflict;
  const view = pending && conflict ? skillConflictView(pending.preview, conflict, pickedId) : undefined;
  const replace = (): void => {
    // Replace is disabled while there is no target: a request without one would be refused.
    if (view?.target === undefined) return;
    onSubmit({
      onConflict: 'replace',
      targetId: view.target.id,
      expectedBase: view.target.base_state,
      ...(Object.keys(view.otherStates).length > 0 ? { expectedBases: view.otherStates } : {}),
    });
  };
  return (
    <BaseModal
      open={pending !== undefined}
      title={t('skills.import.title', 'Import skill')}
      data-testid="skill-import-dialog"
      {...(view === undefined ? {} : { header: ALERT_HEADER })}
      onClose={() => {
        // Closing mid-write would hide its outcome.
        if (!isSubmitting) onCancel();
      }}
      onConfirm={() => onSubmit({ onConflict: 'ask' })}
      actions={
        view === undefined
          ? { confirmText: t('skills.import.confirm', 'Import'), confirming: isSubmitting }
          : { node: <ConflictActions view={view} isSubmitting={isSubmitting} reasonId={reasonId} onCancel={onCancel} onDuplicate={() => onSubmit({ onConflict: 'duplicate' })} onReplace={replace} /> }
      }
      content={
        pending === undefined ? null : (
          <Box sx={columnSx}>
            {view === undefined ? <PreviewBody pending={pending} /> : <ConflictBody view={view} pending={pending} pickedId={pickedId} onPick={onPick} reasonId={reasonId} />}
            {pending.targetGone === true && (
              <Typography component="output" variant="bodySmall" sx={reasonSx} data-testid="skill-import-target-gone">
                {t('skills.import.targetGone', 'The skill you chose to replace no longer exists. Import creates the skill from this file.')}
              </Typography>
            )}
            {pending.checkFailed && (
              <Typography component="output" variant="bodySmall" sx={reasonSx} data-testid="skill-import-check-failed">
                {t('skills.import.checkFailed', 'We could not check whether this skill already exists. If it does, you will be asked after the upload.')}
              </Typography>
            )}
          </Box>
        )
      }
    />
  );
}

/** A conflict asks the person to choose before anything is written: an alert dialog. */
const ALERT_HEADER = { dialogRole: 'alertdialog' } as const;

const columnSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 1.5, minWidth: 0 };
const actionsSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'flex-end',
  gap: theme.spacing(1.5),
  minWidth: 0,
});
const reasonSx: SxProps<Theme> = { color: 'role.textMuted', marginRight: 'auto', minWidth: 0 };

const instructionsSx: SxProps<Theme> = (theme) => ({
  m: 0,
  p: 1,
  maxHeight: 240,
  overflow: 'auto',
  whiteSpace: 'pre-wrap',
  overflowWrap: 'anywhere',
  fontFamily: theme.typography.fontFamily,
  fontSize: 'inherit',
  color: theme.vars.palette.role.codeText,
  backgroundColor: theme.vars.palette.role.codeBg,
  border: `1px solid ${theme.vars.palette.role.border}`,
  borderRadius: theme.vars.shape.radiusMd,
});
