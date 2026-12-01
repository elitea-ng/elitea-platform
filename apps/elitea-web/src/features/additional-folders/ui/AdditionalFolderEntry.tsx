/** One additional folder in a list: its path, why it is not in use, and Remove while the list may be changed. */
import CloseIcon from '@mui/icons-material/Close';
import { Box, IconButton, Typography } from '@mui/material';

import type { AdditionalFolder } from '@/shared/desktop/additionalFoldersIpc';
import { t } from '@/shared/i18n';

import { inactiveText } from '../model/folderCopy';

export interface AdditionalFolderEntryProps {
  folder: AdditionalFolder;
  disabled?: boolean;
  /** Absent: the list is read-only here. */
  onRemove?: (() => void) | undefined;
}

export function AdditionalFolderEntry({ folder, disabled = false, onRemove }: AdditionalFolderEntryProps): React.JSX.Element {
  const inactive = inactiveText(folder);
  return (
    <Box component="li" data-testid="additional-folder" data-active={folder.active ? 'true' : 'false'} sx={{ display: 'flex', alignItems: 'flex-start', gap: 0.5, minWidth: 0 }}>
      <Box sx={{ flex: 1, minWidth: 0 }}>
        <Typography variant="labelSmall" component="p" dir="ltr" color={folder.active ? 'text.primary' : 'text.secondary'} sx={{ m: 0, overflowWrap: 'anywhere', textAlign: 'start' }}>
          {folder.path}
        </Typography>
        {inactive !== null && (
          <Typography variant="labelSmall" component="p" color="warning.main" sx={{ m: 0 }}>
            {inactive}
          </Typography>
        )}
      </Box>
      {onRemove !== undefined && (
        <IconButton size="small" disabled={disabled} onClick={onRemove} aria-label={t('desktop.folders.removeNamed', 'Remove {{path}}', { path: folder.path })}>
          <CloseIcon fontSize="inherit" />
        </IconButton>
      )}
    </Box>
  );
}
