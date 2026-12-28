/**
 * The small mark at the top of a chat that a project restore wrote (issue
 * 3920). A restored chat is closed history: its messages cannot run again.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import type { Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

export function RestoredChatMark(): ReactNode {
  return (
    <Box component="li" sx={{ display: 'flex', justifyContent: 'center', pb: 1, listStyle: 'none' }}>
      <Chip
        label={t('chatMessages.restoredFromBackup', 'Restored from a backup')}
        size="small"
        variant="outlined"
        data-testid="chat-restored-mark"
        sx={(theme: Theme) => ({
          borderColor: theme.vars.palette.role.border,
          backgroundColor: theme.vars.palette.role.surface,
          color: theme.vars.palette.role.textMuted,
          borderRadius: theme.vars.shape.radiusPill,
        })}
      />
    </Box>
  );
}
