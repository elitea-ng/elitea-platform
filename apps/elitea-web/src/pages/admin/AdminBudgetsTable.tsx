/**
 * The project budget table for Admin → Budgets.
 *
 * ## Two limits, and they are not the same column
 *
 * `monthly_limit` is what an operator AUTHORED; `effective_limit` is what the
 * gateway ENFORCES. They differ whenever a project is `enabled: false`, which
 * keeps the number and admits every call. Showing one number would make an
 * exemption read as an active ceiling, so the Limit column renders the authored
 * figure and marks it inactive when nothing is enforcing it.
 *
 * ## Absent is not zero
 *
 * `spend_available: false` means no accumulator row exists for this period,
 * which is a fact about the write-back pipeline rather than about the project.
 * It renders as a dash. Rendering `$0.00` there would claim the project made no
 * billed calls, which is a different and possibly wrong statement.
 *
 * `percent_used` is null for an unlimited project — there is no denominator —
 * and also renders as a dash rather than 0%.
 */
import { memo, useMemo } from 'react';

import DeleteOutlinedIcon from '@mui/icons-material/DeleteOutlined';
import EditOutlinedIcon from '@mui/icons-material/EditOutlined';
import GroupOutlinedIcon from '@mui/icons-material/GroupOutlined';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { formatSmallUsd } from '@/shared/lib/money';
import {
  DataTable,
  RowActions,
  type DataTableError,
  type GridTableColumn,
  type RowAction,
} from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import { useAdminWriteControl } from './adminWriteAccess';
import type { ProjectBudgetRow } from './api/adminBudgetsApi';

export interface AdminBudgetsTableProps {
  readonly rows: readonly ProjectBudgetRow[];
  readonly isLoading: boolean;
  readonly onEdit: (row: ProjectBudgetRow) => void;
  readonly onClear: (row: ProjectBudgetRow) => void;
  readonly onOpenMembers: (row: ProjectBudgetRow) => void;
  /** The list failed to load: the message and the way to ask again. */
  readonly error?: DataTableError | undefined;
}

const DASH = '—';

/**
 * Money, or a dash when there is none to show.
 *
 * `null` and `undefined` are both "the server did not give a number here", and
 * both must stay visibly empty rather than becoming 0.00.
 */
function money(value: number | null | undefined): string {
  if (value === null || value === undefined) return DASH;
  // Not `toFixed(2)`: a sub-cent spend is real spend, and `$0.00` would claim
  // none (#6682).
  return formatSmallUsd(value);
}

function percent(value: number | null | undefined): string {
  if (value === null || value === undefined) return DASH;
  return `${value.toFixed(1)}%`;
}

/** A row is enforcing only when the gateway holds a ceiling for it. */
function isEnforcing(row: ProjectBudgetRow): boolean {
  return (
    (row.limit_source === 'explicit' || row.limit_source === 'governance_default') &&
    row.effective_limit !== null &&
    row.effective_limit !== undefined
  );
}

/** A project with no limit of its own that the platform default holds (issue 4903). */
function isPlatformDefault(row: ProjectBudgetRow): boolean {
  return row.limit_source === 'governance_default' && isEnforcing(row);
}

/** A row has something to clear only when somebody authored a ceiling. */
function hasAuthoredBudget(row: ProjectBudgetRow): boolean {
  return row.monthly_limit !== null && row.monthly_limit !== undefined;
}

const budgetKey = (row: ProjectBudgetRow): string => row.project_id;

export const AdminBudgetsTable = memo(function AdminBudgetsTable({
  rows,
  isLoading,
  onEdit,
  onClear,
  onOpenMembers,
  error,
}: AdminBudgetsTableProps) {
  const write = useAdminWriteControl();
  const columns: GridTableColumn<ProjectBudgetRow>[] = useMemo(
    () => [
      {
        field: 'display_name',
        label: t('pages.admin.budgets.column.project', 'Project'),
        width: 'minmax(10rem, 1.4fr)',
        render: (row) => (
          <Box sx={{ display: 'flex', flexDirection: 'column', minWidth: 0 }}>
            <Typography variant="bodyMedium">{row.display_name}</Typography>
            {row.is_personal ? (
              <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
                {t('pages.admin.budgets.personal', 'Personal project')}
              </Typography>
            ) : null}
          </Box>
        ),
      },
      {
        field: 'owner_email',
        label: t('pages.admin.budgets.column.owner', 'Owner'),
        width: 'minmax(9rem, 1.2fr)',
        hideBelow: 760,
        render: (row) => (row.owner_email !== '' ? row.owner_email : row.owner_name),
      },
      {
        field: 'monthly_limit',
        label: t('pages.admin.budgets.column.limit', 'Limit'),
        width: '11rem',
        align: 'right',
        render: (row) => {
          // The project authored nothing: the number is the platform default's,
          // and the chip says so, which is where a refusal's limit comes from.
          if (isPlatformDefault(row)) {
            return (
              <Box sx={{ display: 'flex', alignItems: 'center', gap: 0.5 }}>
                <Typography variant="bodyMedium">{money(row.effective_limit)}</Typography>
                <StatusChip
                  variant="chip"
                  tone="neutral"
                  label={t('pages.admin.budgets.platformDefault', 'Platform default')}
                />
              </Box>
            );
          }
          const authored = money(row.monthly_limit);
          if (authored === DASH) return t('pages.admin.budgets.unlimited', 'Unlimited');
          // An authored ceiling the gateway is NOT applying. Saying so beside
          // the number is the whole reason both columns exist.
          return (
            <Box sx={{ display: 'flex', alignItems: 'center', gap: 0.75 }}>
              <Typography variant="bodyMedium">{authored}</Typography>
              {isEnforcing(row) ? null : (
                <StatusChip variant="chip" tone="warning" label={t('pages.admin.budgets.exempt', 'Not enforced')} />
              )}
            </Box>
          );
        },
      },
      {
        field: 'spend',
        label: t('pages.admin.budgets.column.spend', 'Spend this period'),
        width: '10rem',
        align: 'right',
        render: (row) => (row.spend_available === false ? DASH : money(row.spend)),
      },
      {
        field: 'percent_used',
        label: t('pages.admin.budgets.column.used', 'Used'),
        width: '6rem',
        align: 'right',
        render: (row) => percent(row.percent_used),
      },
      {
        field: 'actions',
        label: t('pages.admin.budgets.column.actions', 'Actions'),
        width: '8.5rem',
        align: 'right',
        render: (row) => {
          const base = { disabled: write.disabled, disabledReason: write.reason } as const;
          const actions: RowAction[] = [
            {
              kind: 'custom',
              label: t('pages.admin.budgets.action.edit', 'Edit budget'),
              icon: <EditOutlinedIcon fontSize="small" />,
              ...base,
              'data-testid': `admin-budgets-edit-${row.project_id}`,
              onClick: () => onEdit(row),
            },
          ];
          // elitea_issues: issue 6079, issue 6008 — a personal project has exactly
          // one member, its owner, so its project budget IS that member's
          // budget; a separate per-member limit here can only duplicate or
          // silently override it, and issue 6008 requires removing the action
          // for personal projects.
          if (!row.is_personal) {
            actions.push({
              kind: 'custom',
              label: t('pages.admin.budgets.action.members', 'Member budgets'),
              icon: <GroupOutlinedIcon fontSize="small" />,
              'data-testid': `admin-budgets-members-${row.project_id}`,
              onClick: () => onOpenMembers(row),
            });
          }
          // Clearing is offered only where there is something to clear: a
          // project with no authored row is already at the default.
          if (hasAuthoredBudget(row)) {
            actions.push({
              kind: 'custom',
              label: t('pages.admin.budgets.action.clear', 'Clear back to default'),
              icon: <DeleteOutlinedIcon fontSize="small" />,
              danger: true,
              ...base,
              'data-testid': `admin-budgets-clear-${row.project_id}`,
              onClick: () => onClear(row),
            });
          }
          return <RowActions rowName={row.display_name} actions={actions} />;
        },
      },
    ],
    [onEdit, onClear, onOpenMembers, write.disabled, write.reason],
  );

  return (
    <DataTable
      label={t('pages.admin.budgets.tableLabel', 'Project budgets')}
      columns={columns}
      rows={rows}
      getRowKey={budgetKey}
      isLoading={isLoading && rows.length === 0}
      isFetching={isLoading && rows.length > 0}
      error={error}
      emptyMessage={t('pages.admin.budgets.empty', 'No projects')}
      data-testid="admin-budgets-table"
    />
  );
});
