/**
 * "Restored, but these parts failed" (issue 3920, state `partial`): the objects
 * are in the project, a later part (passwords and keys, members) did not
 * finish. The notice names each part with its reason and says what to do. It
 * never offers to start the restore again: a retry would not write the objects
 * again, and the objects that are there are not to be made twice.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { ProjectRestoreOutput } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { codedFaultText } from '../model/faults';
import { failedPartsOf, partLabel, partReasonText } from '../model/failedParts';

export function FailedPartsNotice({ job }: { readonly job: ProjectRestoreOutput }): ReactNode {
  const parts = failedPartsOf(job);
  const reason = job.error_reason === null || job.error_reason === undefined ? undefined : codedFaultText(job.error_reason);
  return (
    <Alert severity="warning" data-testid="restore-partial">
      <Typography variant="labelMedium" component="div">
        {t('projectBackup.partial.title', 'Restored, but these parts failed')}
      </Typography>
      <Typography variant="bodySmall" component="div">
        {reason ?? t('projectBackup.partial.body', 'The objects are in the project. A later part did not finish.')}
      </Typography>
      {parts.length === 0 ? null : (
        <Box component="ul" sx={linesSx} data-testid="restore-partial-parts">
          {parts.map((entry) => (
            <Typography key={entry.part} component="li" variant="bodySmall">
              {`${partLabel(entry.part)}: ${partReasonText(entry.reason)}`}
            </Typography>
          ))}
        </Box>
      )}
      <Typography variant="bodySmall" component="div">
        {t(
          'projectBackup.partial.todo',
          'Do not start this restore again. Add the missing parts by hand, or restore the same file into this project with only those categories chosen.',
        )}
      </Typography>
    </Alert>
  );
}

const linesSx = { margin: 0, paddingLeft: 3 } as const;
