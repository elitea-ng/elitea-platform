/**
 * Thread settings › Additional folders: the folders outside this one that its
 * agent may read, each with Remove, and "Add folder…", which opens the host's
 * folder picker and then the confirmation. A task worktree shows its folder's
 * list, read-only; so does a folder while the policy does not allow local
 * work. The same in a sandboxed and in a trusted folder.
 */
import { Alert, Box, Button, Typography } from '@mui/material';
import { useState } from 'react';

import type { AdditionalFolders, PickedFolder } from '@/shared/desktop/additionalFoldersIpc';
import { t } from '@/shared/i18n';

import { folderErrorText } from '../model/folderCopy';
import { useAdditionalFolderActions, useAdditionalFolders } from '../model/useAdditionalFolders';
import { AddFolderDialog } from './AddFolderDialog';
import { AdditionalFolderEntry } from './AdditionalFolderEntry';

function Note({ children, testId }: { children: string; testId: string }): React.JSX.Element {
  return (
    <Typography variant="labelSmall" component="p" data-testid={testId} sx={{ m: 0, color: 'role.textMuted' }}>
      {children}
    </Typography>
  );
}

/** Why the list is empty or cannot be changed here. */
function ListNotes({ status }: { status: AdditionalFolders }): React.JSX.Element {
  const full = status.editable && status.folders.length >= status.max_folders;
  return (
    <>
      {status.folders.length === 0 && <Note testId="additional-folders-none">{t('desktop.folders.none', 'None')}</Note>}
      {status.cleared_by === 'tamper' && (
        <Alert severity="warning" data-testid="additional-folders-tamper">
          {t('desktop.folders.tamper', 'The list was cleared because a settings file changed outside the app. Add the folders again if you still want them.')}
        </Alert>
      )}
      {!status.allowed_by_policy && (
        <Note testId="additional-folders-policy">{t('desktop.folders.policyOff', 'Your organisation has turned Local work off: these folders are not in use, and the list cannot be changed.')}</Note>
      )}
      {status.inherited_from !== null && (
        <Note testId="additional-folders-inherited">{t('desktop.folders.inherited', 'This task worktree uses the list of the folder it was made from. Change the list in that folder.')}</Note>
      )}
      {full && <Note testId="additional-folders-full">{t('desktop.folders.full', 'A folder can have at most {{max}} additional folders.', { max: status.max_folders })}</Note>}
    </>
  );
}

export function ThreadAdditionalFolders({ workspaceId }: { workspaceId: string }): React.JSX.Element {
  const { status, error } = useAdditionalFolders(workspaceId);
  const { pick, remove } = useAdditionalFolderActions();
  const [picked, setPicked] = useState<PickedFolder | null>(null);
  const failure = (pick.error ?? remove.error ?? error) as { code?: string; message: string } | null;
  const choose = (): void => {
    remove.reset();
    pick.mutate(workspaceId, { onSuccess: setPicked });
  };
  const drop = (path: string): void => {
    pick.reset();
    remove.mutate({ workspaceId, path });
  };
  return (
    <Box data-testid="thread-additional-folders" sx={{ display: 'flex', flexDirection: 'column', alignItems: 'flex-start', gap: 0.5, flex: 1, minWidth: 0, paddingX: 0.5 }}>
      {status !== undefined && status.folders.length > 0 && (
        <Box component="ul" sx={{ m: 0, p: 0, listStyle: 'none', width: '100%' }}>
          {status.folders.map((folder) => (
            <AdditionalFolderEntry key={folder.path} folder={folder} disabled={remove.isPending} onRemove={status.editable ? () => drop(folder.path) : undefined} />
          ))}
        </Box>
      )}
      {status !== undefined && <ListNotes status={status} />}
      {failure !== null && <Alert severity="error">{folderErrorText(failure)}</Alert>}
      {status?.editable === true && (
        <Button size="small" variant="outlined" disabled={pick.isPending || status.folders.length >= status.max_folders} onClick={choose}>
          {t('desktop.folders.add', 'Add folder…')}
        </Button>
      )}
      {picked !== null && <AddFolderDialog workspaceId={workspaceId} picked={picked} onClose={() => setPicked(null)} />}
    </Box>
  );
}
