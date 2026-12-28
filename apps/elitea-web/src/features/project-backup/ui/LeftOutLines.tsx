/**
 * What a backup does not hold (issue 3920): each type with its count in the
 * project that made it and the reason, in the server's plain words. The same
 * list is in the details of a backup and in the preview of a restore, so a
 * person sees that nothing is left out without being named.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { BackupExcludedTypeOutput } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { objectTypeLabel } from '../model/categories';

export const leftOutTitle = (): string => t('projectBackup.leftOut.title', 'Left out of this backup');

export function LeftOutLines({ entries }: { readonly entries: readonly BackupExcludedTypeOutput[] }): ReactNode {
  return (
    <Box component="ul" sx={linesSx} data-testid="backup-left-out-lines">
      {entries.map((entry) => (
        <Typography key={entry.type} component="li" variant="bodySmall">
          {`${objectTypeLabel(entry.type)}: ${entry.count.toLocaleString()}`}
          {entry.reason === undefined || entry.reason === '' ? '' : ` — ${entry.reason}`}
        </Typography>
      ))}
    </Box>
  );
}

const linesSx = { margin: 0, paddingLeft: 3 } as const;
