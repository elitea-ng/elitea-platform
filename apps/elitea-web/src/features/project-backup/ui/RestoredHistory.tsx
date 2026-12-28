/**
 * The runs a restore brought back (issue 3920): "Restored history". A restored
 * run is a line of history. It cannot resume, run again, bill or count for a
 * budget, and its steps were never carried, so the list says so first and has
 * no action on a row.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { RestoredRunOutput } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';
import { DataTable, formatDateTime, type GridTableColumn } from '@/shared/ui/grid-table';

import { useRestoredRuns } from '../api/backupApi';
import { faultText } from '../model/faults';

function kindLabel(kind: RestoredRunOutput['kind']): string {
  return kind === 'pipeline_run' ? t('projectBackup.runs.kindPipeline', 'Pipeline run') : t('projectBackup.runs.kindEval', 'Evaluation run');
}

function progressText(run: RestoredRunOutput): string {
  if (run.score !== undefined) return t('projectBackup.runs.score', 'Score {{score}}', { score: run.score.toLocaleString() });
  if (run.done !== undefined && run.total !== undefined) return t('projectBackup.runs.progress', '{{done}} of {{total}}', { done: run.done, total: run.total });
  return '';
}

function columnsOf(): GridTableColumn<RestoredRunOutput>[] {
  return [
    { field: 'title', label: t('projectBackup.runs.column.title', 'Run'), width: 'minmax(10rem, 2fr)', render: (run) => run.title ?? run.id },
    { field: 'kind', label: t('projectBackup.runs.column.kind', 'Kind'), width: 'minmax(8rem, 1fr)', render: (run) => kindLabel(run.kind) },
    { field: 'status', label: t('projectBackup.runs.column.status', 'Status when saved'), width: 'minmax(8rem, 1fr)', render: (run) => run.error ?? run.status ?? '' },
    { field: 'result', label: t('projectBackup.runs.column.result', 'Result'), width: '7rem', hideBelow: 700, render: progressText },
    {
      field: 'started',
      label: t('projectBackup.runs.column.started', 'Started'),
      width: 'minmax(9rem, 1fr)',
      hideBelow: 800,
      render: (run) => (run.started_at === undefined ? '' : formatDateTime(run.started_at)),
    },
    { field: 'restored', label: t('projectBackup.runs.column.restored', 'Restored'), width: 'minmax(9rem, 1fr)', render: (run) => formatDateTime(run.restored_at) },
  ];
}

function RestoredHistoryBody({ projectId }: { readonly projectId: string }): ReactNode {
  const runs = useRestoredRuns(projectId, true);
  return (
    <Box sx={columnSx}>
      <Alert severity="info" data-testid="restored-history-notice">
        {t('projectBackup.runs.notice', 'This is history only. A restored run cannot be resumed or run again, it costs nothing, and it does not count for a budget or a quota. The steps of a run are not in a backup.')}
      </Alert>
      <DataTable
        label={t('projectBackup.runs.table', 'Restored runs of this project')}
        columns={columnsOf()}
        rows={runs.data ?? []}
        getRowKey={(run) => run.id}
        getRowTestId={(run) => `restored-run-${run.id}`}
        isLoading={runs.isLoading}
        error={
          runs.isError
            ? { message: faultText(runs.error, t('projectBackup.runs.loadFailed', 'The restored history could not be loaded.')), onRetry: () => void runs.refetch() }
            : undefined
        }
        emptyMessage={t('projectBackup.runs.empty', 'No run has been restored into this project.')}
        data-testid="restored-history-table"
      />
      <Typography variant="bodySmall" sx={mutedSx}>
        {t('projectBackup.runs.limit', 'The newest 100 are shown.')}
      </Typography>
    </Box>
  );
}

export interface RestoredHistoryButtonProps {
  /** The project that holds the restored runs (the one a restore wrote to). */
  readonly projectId: string;
}

/** A button that opens the "Restored history" of one project. */
export function RestoredHistoryButton({ projectId }: RestoredHistoryButtonProps): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <>
      <BaseBtn variant="secondary" size="small" onClick={() => setOpen(true)} data-testid="restored-history-open">
        {t('projectBackup.runs.open', 'Restored history')}
      </BaseBtn>
      <BaseModal
        open={open}
        onClose={() => setOpen(false)}
        title={t('projectBackup.runs.title', 'Restored history')}
        content={open ? <RestoredHistoryBody projectId={projectId} /> : null}
        data-testid="restored-history-dialog"
      />
    </>
  );
}

const columnSx = { display: 'flex', flexDirection: 'column', gap: 2 } as const;
const mutedSx = { color: 'role.textMuted' } as const;
