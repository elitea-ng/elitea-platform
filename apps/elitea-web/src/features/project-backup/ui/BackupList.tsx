/**
 * The backups the server keeps for the project (issue 3920): state, size, what
 * each one holds, who made it, when, and when it expires, with the actions that
 * fit its state and the person's rights.
 */
import type { ReactNode } from 'react';

import FileDownloadOutlinedIcon from '@mui/icons-material/FileDownloadOutlined';
import RestoreOutlinedIcon from '@mui/icons-material/RestoreOutlined';
import StopCircleOutlinedIcon from '@mui/icons-material/StopCircleOutlined';
import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import type { ProjectBackupOutput } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DataTable, RowActions, formatDate, formatDateTime, type GridTableColumn, type RowAction } from '@/shared/ui/grid-table';
import { IdText } from '@/shared/ui/IdText';
import { StatusChip } from '@/shared/ui/status-chip';

import { categoryLabel } from '../model/categories';
import { codedFaultText } from '../model/faults';
import { isActive, percentDone, stateLabel, stateTone } from '../model/backupState';
import { formatBytes } from '../model/size';

export interface BackupRowActions {
  readonly onDownload: (backup: ProjectBackupOutput) => void;
  readonly onRestore: (backup: ProjectBackupOutput) => void;
  readonly onCancel: (backup: ProjectBackupOutput) => void;
  readonly onDelete: (backup: ProjectBackupOutput) => void;
  readonly onDetails: (backup: ProjectBackupOutput) => void;
}

export interface BackupListProps {
  readonly backups: readonly ProjectBackupOutput[];
  /** People of the project by id, for the "Made by" column. */
  readonly names: ReadonlyMap<string, string>;
  readonly canDownload: boolean;
  readonly canRestore: boolean;
  readonly actions: BackupRowActions;
  readonly isLoading: boolean;
  readonly error: { readonly message: string; readonly onRetry: () => void } | undefined;
  readonly emptyMessage: ReactNode;
}

function holds(backup: ProjectBackupOutput): string {
  if (backup.state !== 'ready') return '';
  return backup.categories
    .filter((category) => category.included)
    .map((category) => `${categoryLabel(category.category)} (${category.count.toLocaleString()})`)
    .join(', ');
}

function backupName(backup: ProjectBackupOutput): string {
  return formatDateTime(backup.created_at);
}

function rowActionsOf(backup: ProjectBackupOutput, props: BackupListProps): RowAction[] {
  const { actions, canDownload, canRestore } = props;
  const list: RowAction[] = [{ kind: 'open', onClick: () => actions.onDetails(backup), 'data-testid': 'backup-action-details' }];
  if (isActive(backup.state)) {
    list.push({
      kind: 'custom',
      label: t('projectBackup.action.cancel', 'Cancel backup'),
      icon: <StopCircleOutlinedIcon fontSize="small" />,
      danger: true,
      disabled: backup.cancel_requested === true,
      onClick: () => actions.onCancel(backup),
      'data-testid': 'backup-action-cancel',
    });
    return list;
  }
  if (backup.state === 'ready' && canDownload) {
    list.push({
      kind: 'custom',
      label: t('projectBackup.action.download', 'Download'),
      icon: <FileDownloadOutlinedIcon fontSize="small" />,
      onClick: () => actions.onDownload(backup),
      'data-testid': 'backup-action-download',
    });
  }
  if (backup.state === 'ready' && canRestore) {
    list.push({
      kind: 'custom',
      label: t('projectBackup.action.restore', 'Restore'),
      icon: <RestoreOutlinedIcon fontSize="small" />,
      onClick: () => actions.onRestore(backup),
      'data-testid': 'backup-action-restore',
    });
  }
  list.push({ kind: 'delete', onClick: () => actions.onDelete(backup), 'data-testid': 'backup-action-delete' });
  return list;
}

function StateCell({ backup }: { readonly backup: ProjectBackupOutput }): ReactNode {
  const percent = percentDone(backup.progress);
  const failure = backup.state === 'failed' && backup.error_reason !== null && backup.error_reason !== undefined ? codedFaultText(backup.error_reason) : undefined;
  return (
    <Box sx={stateSx}>
      <StatusChip tone={stateTone(backup.state)} label={stateLabel(backup.state)} data-testid={`backup-state-${backup.id}`} />
      {isActive(backup.state) ? (
        <LinearProgress
          variant={percent === undefined ? 'indeterminate' : 'determinate'}
          value={percent ?? 0}
          aria-label={t('projectBackup.progress.label', 'Progress of the backup')}
          sx={progressSx}
        />
      ) : null}
      {failure === undefined ? null : (
        <Typography variant="bodySmall" sx={mutedSx}>
          {failure}
        </Typography>
      )}
    </Box>
  );
}

function columnsOf(props: BackupListProps): GridTableColumn<ProjectBackupOutput>[] {
  return [
    { field: 'created', label: t('projectBackup.column.created', 'Made'), width: 'minmax(10rem, 1.2fr)', render: (backup) => backupName(backup) },
    { field: 'state', label: t('projectBackup.column.state', 'State'), width: 'minmax(8rem, 1fr)', render: (backup) => <StateCell backup={backup} /> },
    { field: 'size', label: t('projectBackup.column.size', 'Size'), width: '6rem', hideBelow: 700, render: (backup) => formatBytes(backup.size_bytes) },
    {
      field: 'holds',
      label: t('projectBackup.column.holds', 'Holds'),
      width: 'minmax(12rem, 2fr)',
      hideBelow: 900,
      render: (backup) => (
        <Box>
          <Typography variant="bodyMedium" component="div">
            {holds(backup)}
          </Typography>
          {backup.encrypted ? (
            <Typography variant="bodySmall" component="div" sx={mutedSx}>
              {t('projectBackup.encrypted', 'Encrypted with a passphrase')}
            </Typography>
          ) : null}
        </Box>
      ),
    },
    {
      field: 'by',
      label: t('projectBackup.column.by', 'Made by'),
      width: 'minmax(8rem, 1fr)',
      hideBelow: 1000,
      render: (backup) => <IdText id={backup.created_by} name={backup.created_by_name ?? props.names.get(backup.created_by)} short />,
    },
    { field: 'expires', label: t('projectBackup.column.expires', 'Kept until'), width: '8rem', hideBelow: 800, render: (backup) => formatDate(backup.expires_at) },
    {
      field: 'actions',
      label: t('projectBackup.column.actions', 'Actions'),
      width: 'minmax(10rem, auto)',
      align: 'right',
      render: (backup) => <RowActions rowName={backupName(backup)} actions={rowActionsOf(backup, props)} />,
    },
  ];
}

export function BackupList(props: BackupListProps): ReactNode {
  return (
    <DataTable
      label={t('projectBackup.table.label', 'Backups of this project')}
      columns={columnsOf(props)}
      rows={props.backups}
      getRowKey={(backup) => backup.id}
      getRowTestId={(backup) => `backup-row-${backup.id}`}
      getRowData={(backup) => ({ 'data-state': backup.state })}
      isLoading={props.isLoading}
      error={props.error}
      emptyMessage={props.emptyMessage}
      data-testid="backup-table"
    />
  );
}

const stateSx = { display: 'flex', flexDirection: 'column', gap: 0.5, alignItems: 'flex-start', minWidth: 0 } as const;
const progressSx = { width: '100%' } as const;
const mutedSx = { color: 'role.textMuted' } as const;
