/**
 * The confirmation after the host's folder picker: what it means that this
 * folder's agent may read the chosen one. "Allow" sends the pick's token with
 * the version of this text (`ADDITIONAL_FOLDERS_CONFIRMATION_VERSION`); the
 * webview never sends the path to grant. Cancel, Close and Escape grant
 * nothing; while "Allow" is in flight they are off, so the dialog stays open
 * to show the grant's outcome (a refusal stays on screen).
 */
import { Alert, Box, Stack, Typography } from '@mui/material';

import type { PickedFolder } from '@/shared/desktop/additionalFoldersIpc';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';

import { additionalFolderStatements, folderErrorText } from '../model/folderCopy';
import { useAdditionalFolderActions } from '../model/useAdditionalFolders';

export interface AddFolderDialogProps {
  /** The folder whose agent gets the permission. */
  workspaceId: string;
  picked: PickedFolder;
  onClose: () => void;
}

export function AddFolderDialog({ workspaceId, picked, onClose }: AddFolderDialogProps): React.JSX.Element {
  const { add } = useAdditionalFolderActions();
  const failure = add.error as { code?: string; message: string } | null;
  const confirm = (): void => add.mutate({ workspaceId, token: picked.token }, { onSuccess: onClose });
  const dismiss = (): void => {
    if (!add.isPending) onClose();
  };
  return (
    <BaseModal
      open
      variant="simple"
      data-testid="add-folder-dialog"
      title={t('desktop.folders.v1.title', 'Allow this folder to work with {{path}}?', { path: picked.path })}
      onClose={dismiss}
      header={{ closeDisabled: add.isPending }}
      content={
        <Stack spacing={1.5}>
          {/* First, so a refusal is in view even when the statements scroll. */}
          {failure !== null && <Alert severity="error">{folderErrorText(failure)}</Alert>}
          <Box component="ul" data-testid="add-folder-dialog-statements" sx={{ m: 0, pl: 2 }}>
            {additionalFolderStatements().map((statement) => (
              <li key={statement}>
                <Typography variant="bodyMedium">{statement}</Typography>
              </li>
            ))}
          </Box>
        </Stack>
      }
      actions={{
        node: (
          <>
            <BaseBtn variant="secondary" disabled={add.isPending} onClick={dismiss}>
              {t('desktop.folders.cancel', 'Cancel')}
            </BaseBtn>
            <BaseBtn variant="contained" disabled={add.isPending} onClick={confirm} data-testid="add-folder-dialog-confirm">
              {t('desktop.folders.allow', 'Allow reading')}
            </BaseBtn>
          </>
        ),
      }}
    />
  );
}
