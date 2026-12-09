/**
 * The Import dialog, shared by Import on the list pages and by the blueprint
 * gallery's Import (issue 3137): the preview of a read file, the write, and
 * then what is left to do. A refusal stays in the dialog, in the server's
 * words, so the user can fix the file and try again.
 *
 * The primary action says why it cannot run when it cannot (issue 3142): an
 * import in flight uploads the zip's avatar media first, which takes a
 * while for a team, and a button that only greys out read as broken. While
 * it runs the dialog stays open, so the person sees its outcome.
 */
import type { ReactNode } from 'react';
import { useId } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';

import type { ImportOutcome } from '../api/lifecycleApi';
import type { ReadImportResult } from '../lib/importTypes';
import { useConvertedImport, type ConvertedImport } from '../model/useConvertedImport';
import { useImportAvatarUrls } from '../model/useImportAvatarUrls';
import { useImportDialogFlow, type ImportDialogFlow, type ImportRequest } from '../model/useImportDialogFlow';
import { ImportFollowUpsView } from './ImportFollowUpsView';
import { ImportPreview, type RenderImportAvatar } from './ImportPreview';

export interface ImportDialogProps {
  /** The file read for import; the dialog is open while it is set. */
  readonly pending: ReadImportResult | undefined;
  readonly isImporting: boolean;
  /** Resolves with the server's answer, whose toolkits the follow-ups name. */
  readonly onImport: (request: ImportRequest) => Promise<ImportOutcome | void>;
  readonly onClose: () => void;
  readonly testIdPrefix: string;
  /** Draws each agent's live avatar (the page's shared renderer); absent draws monograms. */
  readonly renderAvatar?: RenderImportAvatar | undefined;
}

function dialogTitle(isTeam: boolean): string {
  return isTeam ? t('features.agentLifecycle.import.teamTitle', 'Import team') : t('features.agentLifecycle.import.title', 'Import');
}

function confirmText(isTeam: boolean, isImporting: boolean): string {
  if (isImporting) return t('features.agentLifecycle.import.importing', 'Importing…');
  return isTeam ? t('features.agentLifecycle.import.confirmTeam', 'Import team') : t('features.agentLifecycle.import.confirm', 'Import');
}

interface PreviewActionsProps {
  readonly isTeam: boolean;
  readonly isImporting: boolean;
  /** A legacy pipeline that cannot be converted safely: the preview says which (issue 2930). */
  readonly isBlocked: boolean;
  readonly avatarCount: number;
  readonly onCancel: () => void;
  readonly onConfirm: () => void;
  readonly testIdPrefix: string;
}

/** Cancel and the primary Import, with the reason it cannot run said in words next to it. */
function progressText(isImporting: boolean, avatarCount: number): string | undefined {
  if (!isImporting) return undefined;
  return avatarCount > 0
    ? t('features.agentLifecycle.import.uploadingAvatars', 'Uploading {{count}} avatar files, then importing…', { count: avatarCount })
    : t('features.agentLifecycle.import.creating', 'Creating everything in the file…');
}

function PreviewActions({ isTeam, isImporting, isBlocked, avatarCount, onCancel, onConfirm, testIdPrefix }: PreviewActionsProps): ReactNode {
  const reasonId = useId();
  const reason = progressText(isImporting, avatarCount);
  return (
    <Box sx={actionsSx}>
      {reason !== undefined && (
        <Typography id={reasonId} component="output" aria-live="polite" variant="bodySmall" sx={reasonSx} data-testid={`${testIdPrefix}-import-reason`}>
          {reason}
        </Typography>
      )}
      <BaseBtn variant="secondary" disabled={isImporting} onClick={onCancel}>
        {t('shared.ui.baseModal.cancel', 'Cancel')}
      </BaseBtn>
      <BaseBtn
        variant="contained"
        color="primary"
        loading={isImporting}
        disabled={isImporting || isBlocked}
        aria-describedby={reason === undefined ? undefined : reasonId}
        data-testid={`${testIdPrefix}-import-confirm`}
        onClick={onConfirm}
      >
        {confirmText(isTeam, isImporting)}
      </BaseBtn>
    </Box>
  );
}

interface ImportDialogContentProps {
  readonly done: ImportDialogFlow['done'];
  readonly converted: ConvertedImport | undefined;
  readonly refusal: ImportDialogFlow['refusal'];
  readonly avatarUrls: ReturnType<typeof useImportAvatarUrls>;
  readonly renderAvatar: RenderImportAvatar | undefined;
  readonly testIdPrefix: string;
}

/** The preview before the write, then what is left to connect after it. */
function ImportDialogContent({ done, converted, refusal, avatarUrls, renderAvatar, testIdPrefix }: ImportDialogContentProps): ReactNode {
  if (done !== undefined) return <ImportFollowUpsView names={done.names} followUps={done.followUps} testIdPrefix={testIdPrefix} />;
  if (converted === undefined) return null;
  return (
    <ImportPreview
      summary={converted.summary}
      refusal={refusal}
      avatarUrls={avatarUrls}
      renderAvatar={renderAvatar}
      testIdPrefix={testIdPrefix}
      legacyReports={converted.reports}
    />
  );
}

export function ImportDialog({ pending, isImporting, onImport, onClose, testIdPrefix, renderAvatar }: ImportDialogProps): ReactNode {
  const converted = useConvertedImport(pending);
  const { refusal, done, close, confirm } = useImportDialogFlow({ pending, converted, isImporting, onImport, onClose });
  const avatarUrls = useImportAvatarUrls(pending?.avatars, converted?.summary.agents);
  const isTeam = converted?.summary.team !== undefined;

  return (
    <BaseModal
      open={pending !== undefined}
      title={dialogTitle(isTeam)}
      data-testid={`${testIdPrefix}-import-dialog`}
      onClose={close}
      onConfirm={done === undefined ? () => void confirm() : close}
      actions={
        done === undefined
          ? {
              node: (
                <PreviewActions
                  isTeam={isTeam}
                  isImporting={isImporting}
                  isBlocked={converted?.blocked ?? false}
                  avatarCount={pending?.avatars?.length ?? 0}
                  onCancel={close}
                  onConfirm={() => void confirm()}
                  testIdPrefix={testIdPrefix}
                />
              ),
            }
          : { confirmText: t('features.agentLifecycle.import.close', 'Done') }
      }
      content={
        <ImportDialogContent
          done={done}
          converted={converted}
          refusal={refusal}
          avatarUrls={avatarUrls}
          renderAvatar={renderAvatar}
          testIdPrefix={testIdPrefix}
        />
      }
    />
  );
}

const actionsSx: SxProps<Theme> = (theme: Theme) => ({ display: 'flex', alignItems: 'center', justifyContent: 'flex-end', gap: theme.spacing(1.5), minWidth: 0 });
const reasonSx: SxProps<Theme> = (theme: Theme) => ({ color: theme.vars.palette.text.secondary, marginRight: 'auto', minWidth: 0 });
