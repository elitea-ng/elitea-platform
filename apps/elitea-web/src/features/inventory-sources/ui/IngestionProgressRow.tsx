/**
 * The live progress of the source being ingested, as a row under its row in
 * the Sources table (issue 3924).
 *
 * IT READS THE STATUS, NOT THE RUN. The progress comes from the source's
 * status row, which the engine writes every few seconds and every viewer
 * reads, so the row looks the same in the tab that started the run, in a
 * reloaded tab and for a second user.
 */
import LinearProgress from '@mui/material/LinearProgress';
import Stack from '@mui/material/Stack';
import TableCell from '@mui/material/TableCell';
import TableRow from '@mui/material/TableRow';
import Typography from '@mui/material/Typography';

import type { IngestionStatus } from '@/entities/inventory';
import { t } from '@/shared/i18n';

import { currentFilesText, progressDetails, progressHeadline, progressPercent } from '../lib/ingestionProgress';

const mutedSx = { color: 'role.textMuted' } as const;

export interface IngestionProgressRowProps {
  readonly status: IngestionStatus;
  /** The table's column count: the row spans all of them. */
  readonly colSpan: number;
}

export function IngestionProgressRow({ status, colSpan }: IngestionProgressRowProps): React.JSX.Element {
  const percent = progressPercent(status.progress);
  const details = progressDetails(status.progress);
  const reading = currentFilesText(status.progress);
  return (
    <TableRow data-testid="inventory-source-progress">
      <TableCell colSpan={colSpan}>
        <Stack spacing={0.5}>
          <Typography variant="bodySmall" data-testid="inventory-source-progress-headline">
            {progressHeadline(status)}
          </Typography>
          {percent === null ? (
            <LinearProgress aria-label={t('inventory.progress.label', 'Ingestion progress')} />
          ) : (
            <LinearProgress
              variant="determinate"
              value={percent}
              aria-label={t('inventory.progress.label', 'Ingestion progress')}
            />
          )}
          {details === '' ? null : (
            <Typography variant="bodySmall" sx={mutedSx} data-testid="inventory-source-progress-details">
              {details}
            </Typography>
          )}
          {reading === '' ? null : (
            <Typography variant="bodySmall" sx={mutedSx} noWrap title={reading}>
              {reading}
            </Typography>
          )}
        </Stack>
      </TableCell>
    </TableRow>
  );
}
