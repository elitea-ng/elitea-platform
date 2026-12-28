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
import { leftOutReasonText } from '../model/leftOutReasons';

export const leftOutTitle = (): string => t('projectBackup.leftOut.title', 'Left out of this backup');

/** A known type reads as its translated reason with the count; an unknown one as its name, the count and the server's text. */
function lineOf(entry: BackupExcludedTypeOutput): string {
  const known = leftOutReasonText(entry.type);
  if (known !== undefined) return `${entry.count.toLocaleString()} — ${known}`;
  const reason = entry.reason === undefined || entry.reason === '' ? '' : ` — ${entry.reason}`;
  return `${objectTypeLabel(entry.type)}: ${entry.count.toLocaleString()}${reason}`;
}

export function LeftOutLines({ entries }: { readonly entries: readonly BackupExcludedTypeOutput[] }): ReactNode {
  return (
    <Box component="ul" sx={linesSx} data-testid="backup-left-out-lines">
      {entries.map((entry) => (
        <Typography key={entry.type} component="li" variant="bodySmall">
          {lineOf(entry)}
        </Typography>
      ))}
    </Box>
  );
}

const linesSx = { margin: 0, paddingLeft: 3 } as const;
