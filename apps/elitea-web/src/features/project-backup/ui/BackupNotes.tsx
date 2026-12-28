/**
 * What is in a backup, but with a caveat (issue 3920): the server's `notes[]`.
 * It has its own place and is never mixed into the list of what was left out,
 * because nothing was left out: the files are in the archive.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { noteText } from '../model/categories';

export interface BackupNotesProps {
  readonly notes: readonly { readonly type: string; readonly count: number }[] | undefined;
}

export function BackupNotes({ notes }: BackupNotesProps): ReactNode {
  if (notes === undefined || notes.length === 0) return null;
  return (
    <Box component="section" sx={sectionSx} data-testid="backup-notes">
      <Typography variant="labelMedium" component="h3">
        {t('projectBackup.notes.title', 'In the backup, with a caveat')}
      </Typography>
      <Box component="ul" sx={linesSx}>
        {notes.map((note) => (
          <Typography key={note.type} component="li" variant="bodySmall">
            {noteText(note.type, note.count)}
          </Typography>
        ))}
      </Box>
    </Box>
  );
}

const sectionSx = { display: 'flex', flexDirection: 'column', gap: 0.5 } as const;
const linesSx = { margin: 0, paddingLeft: 3 } as const;
