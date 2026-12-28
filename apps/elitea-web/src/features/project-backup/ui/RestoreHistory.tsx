/**
 * The restores of the project, newest first (issue 3920): state, when, who,
 * where it wrote to, which categories, and what it made. A finished row opens
 * its result with the list of what to connect again.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { ProjectRestoreOutput } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DataTable, RowActions, formatDateTime, type GridTableColumn, type RowAction } from '@/shared/ui/grid-table';
import { IdText } from '@/shared/ui/IdText';
import { StatusChip } from '@/shared/ui/status-chip';

import { stateLabel, stateTone } from '../model/backupState';
import { categoryLabel } from '../model/categories';
import { codedFaultText } from '../model/faults';
import { RestoredHistoryButton } from './RestoredHistory';

export interface RestoreHistoryProps {
  /** The project the page is about: its restored runs open from the heading of the section. */
  readonly projectId: string;
  readonly restores: readonly ProjectRestoreOutput[];
  /** People of the project by id, for the "Made by" column. */
  readonly names: ReadonlyMap<string, string>;
  readonly isLoading: boolean;
  readonly error: { readonly message: string; readonly onRetry: () => void } | undefined;
  readonly onOpen: (restore: ProjectRestoreOutput) => void;
}

/** How many objects the restore wrote, new and renamed together. */
function madeCount(restore: ProjectRestoreOutput): number {
  return (restore.objects ?? []).reduce((sum, entry) => sum + entry.create + entry.rename, 0);
}

function targetText(restore: ProjectRestoreOutput): string {
  return restore.target.mode === 'new_project'
    ? t('projectBackup.history.targetNew', 'New project {{name}}', { name: restore.target.name ?? '' })
    : t('projectBackup.history.targetThis', 'This project');
}

function sourceText(restore: ProjectRestoreOutput): string {
  const source = restore.source;
  if (source === undefined) return '';
  if (source.kind === 'backup') return t('projectBackup.history.sourceBackup', 'Backup made {{date}}', { date: formatDateTime(source.created_at) });
  return t('projectBackup.history.sourceUpload', 'Uploaded file made {{date}}', { date: formatDateTime(source.archive_created_at ?? source.created_at) });
}

function resultText(restore: ProjectRestoreOutput): string {
  if (restore.state === 'succeeded') return t('projectBackup.history.made', 'Objects made: {{total}}', { total: madeCount(restore) });
  if (restore.state === 'failed') {
    const reason = restore.error_reason;
    const coded = reason === null || reason === undefined ? undefined : codedFaultText(reason);
    return coded ?? t('projectBackup.job.failed', 'The restore failed.');
  }
  return '';
}

function rowActionsOf(restore: ProjectRestoreOutput, props: RestoreHistoryProps): RowAction[] {
  return [{ kind: 'open', onClick: () => props.onOpen(restore), 'data-testid': 'restore-history-open' }];
}

function columnsOf(props: RestoreHistoryProps): GridTableColumn<ProjectRestoreOutput>[] {
  return [
    { field: 'created', label: t('projectBackup.column.created', 'Made'), width: 'minmax(10rem, 1.2fr)', render: (restore) => formatDateTime(restore.created_at) },
    {
      field: 'state',
      label: t('projectBackup.column.state', 'State'),
      width: 'minmax(8rem, 1fr)',
      render: (restore) => <StatusChip tone={stateTone(restore.state)} label={stateLabel(restore.state)} data-testid={`restore-history-state-${restore.id}`} />,
    },
    { field: 'source', label: t('projectBackup.history.column.source', 'Restored from'), width: 'minmax(10rem, 1.2fr)', hideBelow: 900, render: sourceText },
    {
      field: 'target',
      label: t('projectBackup.history.column.target', 'Restored into'),
      width: 'minmax(10rem, 1.5fr)',
      render: (restore) => (
        <Box>
          <Typography variant="bodyMedium" component="div">
            {targetText(restore)}
          </Typography>
          <Typography variant="bodySmall" component="div" sx={mutedSx}>
            {restore.categories.map((category) => categoryLabel(category)).join(', ')}
          </Typography>
        </Box>
      ),
    },
    { field: 'result', label: t('projectBackup.history.column.result', 'Result'), width: 'minmax(10rem, 1.5fr)', hideBelow: 800, render: resultText },
    {
      field: 'by',
      label: t('projectBackup.column.by', 'Made by'),
      width: 'minmax(8rem, 1fr)',
      hideBelow: 1000,
      render: (restore) => <IdText id={restore.created_by} name={restore.created_by_name ?? props.names.get(restore.created_by)} short />,
    },
    {
      field: 'actions',
      label: t('projectBackup.column.actions', 'Actions'),
      width: '6rem',
      align: 'right',
      render: (restore) => <RowActions rowName={formatDateTime(restore.created_at)} actions={rowActionsOf(restore, props)} />,
    },
  ];
}

export function RestoreHistory(props: RestoreHistoryProps): ReactNode {
  return (
    <Box component="section" sx={sectionSx} aria-labelledby="restore-history-title" data-testid="restore-history">
      <Box sx={headingSx}>
        <Typography id="restore-history-title" variant="headingSmall" component="h2">
          {t('projectBackup.history.title', 'Past restores')}
        </Typography>
        <RestoredHistoryButton projectId={props.projectId} />
      </Box>
      <DataTable
        label={t('projectBackup.history.table', 'Restores of this project')}
        columns={columnsOf(props)}
        rows={props.restores}
        getRowKey={(restore) => restore.id}
        getRowTestId={(restore) => `restore-history-row-${restore.id}`}
        getRowData={(restore) => ({ 'data-state': restore.state })}
        isLoading={props.isLoading}
        error={props.error}
        emptyMessage={t('projectBackup.history.empty', 'No restore has been made in this project yet.')}
        data-testid="restore-history-table"
      />
    </Box>
  );
}

const headingSx = { display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 2, flexWrap: 'wrap' } as const;
const sectionSx = { display: 'flex', flexDirection: 'column', gap: 1.5, marginTop: 4 } as const;
const mutedSx = { color: 'role.textMuted' } as const;
