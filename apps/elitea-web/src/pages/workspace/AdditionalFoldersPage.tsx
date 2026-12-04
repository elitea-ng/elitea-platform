/**
 * Settings › Additional folders (desktop build only): the folders outside a
 * workspace folder that its agent may read, per folder, with Remove.
 */
import { Stack, Typography } from '@mui/material';

import { AdditionalFoldersList } from '@/features/additional-folders';
import { t } from '@/shared/i18n';

export default function AdditionalFoldersPage(): React.JSX.Element {
  return (
    <Stack spacing={2} sx={{ p: 3, maxWidth: 960 }}>
      <Typography component="h1" variant="headingMedium">
        {t('desktop.folders.pageTitle', 'Additional folders')}
      </Typography>
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
        {t(
          'desktop.folders.pageHelp',
          'A folder’s agent can read its additional folders, and its file tools cannot change them. Add one under Thread settings in a thread of the folder. Task worktrees use the list of their folder.',
        )}
      </Typography>
      <AdditionalFoldersList />
    </Stack>
  );
}
