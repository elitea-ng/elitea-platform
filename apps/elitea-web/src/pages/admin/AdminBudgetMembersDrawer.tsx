/**
 * The per-project member budget drawer.
 *
 * A member cap IS enforced (issue #321): the gateway asks `gateway.user_budget`
 * after the project ceiling admits, and refuses an over-cap member with a 402
 * `member_budget_exceeded`. So a wrong number here refuses real calls, and the
 * ability to CLEAR one matters more than at project scope — before the DELETE
 * route the only way to lift a cap set by mistake was `enabled: false`, which
 * stores a different fact and leaves the wrong number on the screen.
 *
 * `enforced` is read from the row rather than assumed. It is a field so a client
 * renders what is true of the deployment it is talking to; a member row that
 * reports `enforced: false` is an authored intention nothing applies, and the
 * drawer says so instead of implying a control.
 */
import type { ReactNode } from 'react';

import CloseIcon from '@mui/icons-material/Close';
import DeleteOutlinedIcon from '@mui/icons-material/DeleteOutlined';
import EditOutlinedIcon from '@mui/icons-material/EditOutlined';
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Divider from '@mui/material/Divider';
import Drawer from '@mui/material/Drawer';
import IconButton from '@mui/material/IconButton';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { formatSmallUsd } from '@/shared/lib/money';

import { DataTable, RowActions, type GridTableColumn, type RowAction } from '@/shared/ui/grid-table';

import { useAdminWriteControl } from './adminWriteAccess';
import type { MemberBudgetRow } from './api/adminBudgetsApi';

export interface AdminBudgetMembersDrawerProps {
  readonly open: boolean;
  readonly projectName: string;
  readonly rows: readonly MemberBudgetRow[];
  readonly isLoading: boolean;
  readonly loadError: string | undefined;
  readonly onClose: () => void;
  readonly onEdit: (row: MemberBudgetRow) => void;
  readonly onClear: (row: MemberBudgetRow) => void;
}

const DASH = '—';

function money(value: number | null | undefined): string {
  if (value === null || value === undefined) return DASH;
  // Not `toFixed(2)`: a sub-cent spend is real spend, and `$0.00` would claim
  // none (#6682).
  return formatSmallUsd(value);
}

function hasCap(row: MemberBudgetRow): boolean {
  return row.monthly_limit !== null && row.monthly_limit !== undefined;
}

function memberName(row: MemberBudgetRow): string {
  return row.email !== undefined && row.email !== '' ? row.email : (row.name ?? String(row.user_id));
}

function memberColumns(
  write: ReturnType<typeof useAdminWriteControl>,
  onEdit: (row: MemberBudgetRow) => void,
  onClear: (row: MemberBudgetRow) => void,
): GridTableColumn<MemberBudgetRow>[] {
  return [
    {
      field: 'member',
      label: t('pages.admin.budgets.members.column.member', 'Member'),
      width: 'minmax(9rem, 1.4fr)',
      render: memberName,
    },
    {
      field: 'cap',
      label: t('pages.admin.budgets.members.column.cap', 'Cap'),
      width: 'minmax(7rem, 1fr)',
      align: 'right',
      render: (row) =>
        hasCap(row) ? money(row.monthly_limit) : t('pages.admin.budgets.members.noCap', 'Project ceiling only'),
    },
    {
      field: 'spend',
      label: t('pages.admin.budgets.members.column.spend', 'Spend'),
      width: '6rem',
      align: 'right',
      render: (row) => (row.spend_available === false ? DASH : money(row.spend)),
    },
    {
      field: 'actions',
      label: t('pages.admin.budgets.members.column.actions', 'Actions'),
      width: '6rem',
      align: 'right',
      render: (row) => {
        const base = { disabled: write.disabled, disabledReason: write.reason } as const;
        const actions: RowAction[] = [
          {
            kind: 'custom',
            label: t('pages.admin.budgets.action.edit', 'Edit budget'),
            icon: <EditOutlinedIcon fontSize="small" />,
            ...base,
            onClick: () => onEdit(row),
            'data-testid': `admin-budgets-member-edit-${row.user_id}`,
          },
        ];
        if (hasCap(row)) {
          actions.push({
            kind: 'custom',
            label: t('pages.admin.budgets.action.clear', 'Clear back to default'),
            icon: <DeleteOutlinedIcon fontSize="small" />,
            danger: true,
            ...base,
            onClick: () => onClear(row),
            'data-testid': `admin-budgets-member-clear-${row.user_id}`,
          });
        }
        return <RowActions rowName={memberName(row)} actions={actions} />;
      },
    },
  ];
}

export function AdminBudgetMembersDrawer({
  open,
  projectName,
  rows,
  isLoading,
  loadError,
  onClose,
  onEdit,
  onClear,
}: AdminBudgetMembersDrawerProps): ReactNode {
  const write = useAdminWriteControl();
  const columns = memberColumns(write, onEdit, onClear);
  return (
    <Drawer
      anchor="right"
      open={open}
      onClose={onClose}
      data-testid="admin-budgets-members-drawer"
      slotProps={{ paper: { sx: { width: 'min(40rem, 100vw)' } } }}
    >
      <Box sx={{ display: 'flex', alignItems: 'center', gap: '0.5rem', padding: '1rem 1.25rem' }}>
        <Typography variant="headingSmall" component="h2" sx={{ flex: 1 }}>
          {t('pages.admin.budgets.members.title', 'Member budgets — {{name}}', {
            name: projectName,
          })}
        </Typography>
        <IconButton size="small" onClick={onClose} aria-label={t('pages.admin.budgets.members.close', 'Close')}>
          <CloseIcon fontSize="small" />
        </IconButton>
      </Box>
      <Divider />

      <Box sx={{ padding: '1rem 1.25rem', display: 'flex', flexDirection: 'column', gap: '0.75rem' }}>
        {isLoading ? <LinearProgress data-testid="admin-budgets-members-loading" /> : null}

        {/* A failed read is reported as the failure it is. An empty table would
            render identically to "this project has no members", which is a
            different claim. */}
        {loadError !== undefined ? (
          <Alert severity="error" data-testid="admin-budgets-members-error">
            {loadError}
          </Alert>
        ) : null}

        {!isLoading && loadError === undefined && rows.length === 0 ? (
          <Typography variant="bodyMedium" color="text.secondary">
            {t('pages.admin.budgets.members.empty', 'This project has no members.')}
          </Typography>
        ) : null}

        {rows.length > 0 ? (
          <DataTable
            label={t('pages.admin.budgets.members.tableLabel', 'Member budgets')}
            columns={columns}
            rows={rows}
            getRowKey={(row) => String(row.user_id)}
            getRowTestId={(row) => `admin-budgets-member-${row.user_id}`}
          />
        ) : null}
      </Box>
    </Drawer>
  );
}
