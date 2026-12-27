/**
 * The definition table for Console › Model limits and rules (#218).
 *
 * The `Applies to` column is the one that earns its place. A governance row's
 * effect depends entirely on its scope, and a table showing only name and type
 * would make two rows that behave completely differently look identical. It
 * renders the scope in the operator's own words — "all projects" rather than an
 * empty cell — because an empty cell reads as "not configured" when it in fact
 * means "everything".
 */
import { memo, useMemo } from 'react';

import LockOutlinedIcon from '@mui/icons-material/LockOutlined';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

import { shortenIds } from '@/shared/ui/IdText';
import { SimpleSearchBar } from '@/shared/ui/SimpleSearchBar';
import { RowActions, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';
import { t } from '@/shared/i18n';

import { AdminTable } from './AdminTable';
import { useAdminWriteControl, viewOnlyReason } from './adminWriteAccess';
import { isEditableGovernanceRow, type GovernanceRow } from './api/adminGovernanceApi';

export interface GovernanceTableProps {
  readonly rows: readonly GovernanceRow[];
  readonly search: string;
  readonly onSearchChange: (value: string) => void;
  readonly onEdit: (row: GovernanceRow) => void;
  readonly onDelete: (row: GovernanceRow) => void;
}

interface GovernanceGridRow {
  readonly id: string;
  readonly name: string;
  readonly type: string;
  readonly scope: string;
  readonly enabled: boolean;
  /** False for a row another surface owns — its actions are withheld. */
  readonly editable: boolean;
  readonly source: GovernanceRow;
}

function list(value: unknown): string[] {
  return Array.isArray(value) ? value.map((entry) => String(entry)) : [];
}

/**
 * An egress allowlist has no scope at all: it is global by construction, and the
 * server refuses a scoped one. Falling through to "all projects" would be true
 * but useless — the column would repeat the same three words for every egress
 * row, while the thing the operator wants to see, the destinations, is nowhere
 * on the list.
 */
function describeEgress(row: GovernanceRow): string {
  const egress = (row.data as Record<string, unknown>).egress;
  const group = typeof egress === 'object' && egress !== null ? (egress as Record<string, unknown>) : {};
  const destinations = list(group.allowlist);
  return destinations.length > 0
    ? destinations.join(', ')
    : t('pages.admin.governance.scope.noDestinations', 'no destinations');
}

/**
 * Renders a row's scope as a sentence.
 *
 * `model_config` is described differently on purpose: for that type the
 * provider and model lists are the ALLOWLIST, not the selector, so describing
 * them as "applies to" would state the opposite of what the row does.
 */
export function describeScope(row: GovernanceRow): string {
  const scope = (row.data as Record<string, unknown>).scope;
  const record = typeof scope === 'object' && scope !== null ? (scope as Record<string, unknown>) : {};
  const projects = list(record.project_ids);
  const providers = list(record.providers);
  const models = list(record.models);

  // An egress allowlist has no scope at all: it is global by construction, and
  // the server refuses a scoped one. Falling through to "all projects" would be
  // true but useless — the column would repeat the same three words for every
  // egress row while the thing the operator wants to see, the destinations, is
  // nowhere on the list.
  if (row.type === 'egress_allowlist') return describeEgress(row);

  // Composed rather than interpolated. A `{{ids}}` placeholder in the fallback
  // is a trap here: once the key is backfilled into en.json the BUNDLE value
  // wins over the call-site fallback, and i18next then owns an interpolation
  // this function resolves by hand — so the braces render literally. Joining a
  // translated noun to the id list keeps both halves translatable and leaves
  // no placeholder for the bundle to disagree about.
  const projectPart =
    projects.length > 0
      ? `${t('pages.admin.governance.scope.projects', 'projects')} ${projects.join(', ')}`
      : t('pages.admin.governance.scope.allProjects', 'all projects');

  if (row.type === 'model_config') {
    const permitted = [
      providers.length > 0 ? providers.join(', ') : t('pages.admin.governance.scope.allProviders', 'every provider'),
      models.length > 0 ? models.join(', ') : t('pages.admin.governance.scope.allModels', 'every model'),
    ].join(' · ');
    return `${projectPart} → ${permitted}`;
  }

  const parts = [projectPart];
  if (providers.length > 0) parts.push(providers.join(', '));
  if (models.length > 0) parts.push(models.join(', '));
  const agents = list(record.agent_ids);
  if (agents.length > 0) parts.push(`${t('pages.admin.governance.scope.agents', 'agents')} ${agents.join(', ')}`);
  const users = list(record.user_ids);
  if (users.length > 0) parts.push(`${t('pages.admin.governance.scope.users', 'users')} ${users.join(', ')}`);
  return parts.join(' · ');
}

const governanceKey = (row: GovernanceGridRow): string => row.id;

export const GovernanceTable = memo(function GovernanceTable({
  rows,
  search,
  onSearchChange,
  onEdit,
  onDelete,
}: GovernanceTableProps) {
  // View-only mode (R3.4b, issue 2613): the row actions stay, disabled.
  const viewOnly = useAdminWriteControl().disabled;
  const gridRows: GovernanceGridRow[] = useMemo(
    () =>
      rows.map((row) => ({
        id: row.id,
        name: row.name,
        type: row.type,
        scope: describeScope(row),
        enabled: row.enabled,
        editable: isEditableGovernanceRow(row),
        source: row,
      })),
    [rows],
  );

  const columns: GridTableColumn<GovernanceGridRow>[] = useMemo(
    () => [
      { field: 'name', label: t('pages.admin.governance.column.name', 'Name'), width: 'minmax(9rem, 1fr)' },
      {
        field: 'type',
        label: t('pages.admin.governance.column.type', 'Type'),
        width: 'minmax(9rem, 1fr)',
        hideBelow: 700,
        render: (row) => <StatusChip variant="chip" tone="neutral" label={row.type} />,
      },
      {
        field: 'scope',
        label: t('pages.admin.governance.column.scope', 'Applies to'),
        width: 'minmax(12rem, 2fr)',
        hideBelow: 600,
        render: (row) => (
          <Typography variant="bodySmall" noWrap title={row.scope}>
            {shortenIds(row.scope)}
          </Typography>
        ),
      },
      {
        field: 'enabled',
        label: t('pages.admin.governance.column.enabled', 'Enabled'),
        width: '7rem',
        render: (row) => (
          <StatusChip
            variant="chip"
            tone={row.enabled ? 'success' : 'neutral'}
            label={row.enabled ? t('common.yes', 'Yes') : t('common.no', 'No')}
          />
        ),
      },
      {
        field: 'actions',
        // Named, not blank. An empty column header is an axe `empty-table-header`
        // violation (caught by checkA11y in journey J37b).
        label: t('common.actions', 'Actions'),
        width: '6.5rem',
        align: 'right',
        render: (row) => {
          // A row another surface owns is shown and NOT offered an editor. The
          // reason is on the row rather than in a runbook: this page's editor
          // has no field for that row's keys, so saving it here would drop
          // them. Hiding the row instead would leave an operator hunting for a
          // definition that does exist.
          if (!row.editable) {
            const reason = t(
              'pages.admin.governance.readOnlyRow',
              'This entry is authored on the budget-alerts surface. Editing it here would discard its settings.',
            );
            // `titleAccess` renders an SVG <title>, so the reason has an
            // accessible name of its own. A Tooltip alone is hover-only.
            return (
              <Tooltip title={reason}>
                <LockOutlinedIcon
                  fontSize="small"
                  color="disabled"
                  titleAccess={reason}
                  data-testid="governance-row-readonly"
                />
              </Tooltip>
            );
          }
          return (
            <RowActions
              data-testid="governance-row-actions"
              rowName={row.name}
              actions={[
                {
                  kind: 'edit',
                  disabled: viewOnly,
                  disabledReason: viewOnlyReason(viewOnly),
                  onClick: () => onEdit(row.source),
                },
                {
                  kind: 'delete',
                  disabled: viewOnly,
                  disabledReason: viewOnlyReason(viewOnly),
                  onClick: () => onDelete(row.source),
                },
              ]}
            />
          );
        },
      },
    ],
    [onDelete, onEdit, viewOnly],
  );

  return (
    <AdminTable
      bar={{
        search: (
          <SimpleSearchBar
            value={search}
            onChange={onSearchChange}
            placeholder={t('pages.admin.governance.search', 'Search by name or type')}
            data-testid="governance-search"
          />
        ),
      }}
      label={t('pages.admin.governance.tableLabel', 'Model limits and rules')}
      columns={columns}
      rows={gridRows}
      getRowKey={governanceKey}
      emptyMessage={t(
        'pages.admin.governance.empty',
        'No governance definitions. Every project uses its own budget, every model is permitted, and no rate limit applies.',
      )}
      data-testid="governance-table"
    />
  );
});
