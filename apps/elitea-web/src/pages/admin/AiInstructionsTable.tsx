/**
 * Console › Platform texts › AI instructions: one row per instruction the
 * platform sends to a model on a person's behalf. The table shows where each
 * one is used, whether it was changed from the built-in text, and offers Edit
 * and Reset to default (both disabled with a reason while the page is view only).
 */
import { memo, useMemo } from 'react';

import RestoreOutlinedIcon from '@mui/icons-material/RestoreOutlined';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { StatusChip } from '@/shared/ui/status-chip';
import { DataTable, RowActions, type DataTableError, type GridTableColumn, type RowAction } from '@/shared/ui/grid-table';

import { viewOnlyReason } from './adminWriteAccess';
import type { InstructionRow } from './platformTextsModel';

export interface AiInstructionsTableProps {
  readonly rows: readonly InstructionRow[];
  readonly isLoading: boolean;
  readonly viewOnly: boolean;
  readonly error?: DataTableError | undefined;
  readonly onEdit: (key: string) => void;
  readonly onReset: (key: string) => void;
}

const rowKey = (row: InstructionRow): string => row.key;

export const AiInstructionsTable = memo(function AiInstructionsTable({
  rows,
  isLoading,
  viewOnly,
  error,
  onEdit,
  onReset,
}: AiInstructionsTableProps) {
  const columns = useMemo<GridTableColumn<InstructionRow>[]>(
    () => [
      {
        field: 'label',
        label: t('pages.admin.platformTexts.column.instruction', 'Instruction'),
        width: 'minmax(10rem, 1fr)',
        render: (row) => <Typography variant="bodySmall">{row.label}</Typography>,
      },
      {
        field: 'usedIn',
        label: t('pages.admin.platformTexts.column.usedIn', 'Used in'),
        width: 'minmax(14rem, 2fr)',
        hideBelow: 760,
        render: (row) => (
          <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
            {row.usedIn}
          </Typography>
        ),
      },
      {
        field: 'changed',
        label: t('pages.admin.platformTexts.column.state', 'Text'),
        width: '9rem',
        hideBelow: 520,
        render: (row) =>
          row.changed ? (
            <StatusChip tone="info" variant="chip" label={t('pages.admin.platformTexts.changed', 'Changed')} />
          ) : (
            <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
              {t('pages.admin.platformTexts.builtIn', 'Built-in')}
            </Typography>
          ),
      },
      {
        field: 'actions',
        label: t('pages.admin.platformTexts.column.actions', 'Actions'),
        width: '8rem',
        align: 'right',
        render: (row) => {
          const actions: RowAction[] = [
            {
              kind: 'edit',
              disabled: viewOnly,
              disabledReason: viewOnlyReason(viewOnly),
              onClick: () => onEdit(row.key),
              'data-testid': `platform-texts-edit-${row.key}`,
            },
          ];
          if (row.changed && row.builtIn !== '')
            actions.push({
              kind: 'custom',
              label: t('pages.admin.platformTexts.reset', 'Reset to default'),
              icon: <RestoreOutlinedIcon fontSize="small" />,
              disabled: viewOnly,
              disabledReason: viewOnlyReason(viewOnly),
              onClick: () => onReset(row.key),
              'data-testid': `platform-texts-reset-${row.key}`,
            });
          return <RowActions rowName={row.label} actions={actions} />;
        },
      },
    ],
    [viewOnly, onEdit, onReset],
  );

  return (
    <DataTable
      label={t('pages.admin.platformTexts.instructions.table', 'AI instructions')}
      columns={columns}
      rows={rows}
      getRowKey={rowKey}
      isLoading={isLoading && rows.length === 0}
      isFetching={isLoading && rows.length > 0}
      error={error}
      emptyMessage={t('pages.admin.platformTexts.instructions.empty', 'No AI instructions found')}
      data-testid="platform-texts-instructions"
    />
  );
});
