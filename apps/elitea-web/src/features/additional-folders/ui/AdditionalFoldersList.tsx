/**
 * Settings › Additional folders: every folder on this computer that has at
 * least one additional folder (`additional_folders_list`), with its list and
 * Remove. Folders are added in a thread's settings.
 */
import { Alert, Box, CircularProgress, Stack, Typography } from '@mui/material';

import { t } from '@/shared/i18n';

import { folderErrorText } from '../model/folderCopy';
import { useAdditionalFolderActions, useAdditionalFoldersList } from '../model/useAdditionalFolders';
import { AdditionalFolderEntry } from './AdditionalFolderEntry';

export function AdditionalFoldersList(): React.JSX.Element {
  const { offered, entries = [], error, pending } = useAdditionalFoldersList();
  const { remove } = useAdditionalFolderActions();
  if (!offered) return <Typography>{t('desktop.folders.noHost', 'Additional folders are kept by the desktop app.')}</Typography>;
  if (pending) return <CircularProgress size={24} aria-label={t('desktop.folders.loading', 'Loading additional folders')} />;
  const failure = (remove.error ?? error) as { code?: string; message: string } | null;
  return (
    <Stack spacing={2}>
      {failure !== null && <Alert severity="error">{folderErrorText(failure)}</Alert>}
      {entries.length === 0 && error === null && (
        <Typography data-testid="additional-folders-empty">{t('desktop.folders.noneAnywhere', 'No folder has additional folders.')}</Typography>
      )}
      {entries.map((entry) => (
        <Box component="section" key={entry.workspace_id} data-testid={`additional-folders-of-${entry.workspace_id}`} aria-labelledby={`additional-folders-${entry.workspace_id}`}>
          <Typography id={`additional-folders-${entry.workspace_id}`} component="h2" variant="labelMedium" sx={{ m: 0 }}>
            {entry.name}
          </Typography>
          <Typography variant="bodySmall" component="p" dir="ltr" sx={{ m: 0, color: 'role.textMuted', overflowWrap: 'anywhere', textAlign: 'start' }}>
            {entry.path}
          </Typography>
          <Box component="ul" sx={{ m: 0, mt: 0.5, p: 0, pl: 2, listStyle: 'none' }}>
            {entry.folders.map((folder) => (
              <AdditionalFolderEntry key={folder.path} folder={folder} disabled={remove.isPending} onRemove={() => remove.mutate({ workspaceId: entry.workspace_id, path: folder.path })} />
            ))}
          </Box>
        </Box>
      ))}
    </Stack>
  );
}
