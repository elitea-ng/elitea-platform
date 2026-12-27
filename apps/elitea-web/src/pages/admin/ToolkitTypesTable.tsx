/**
 * The toolkit TYPE listing for the admin Toolkits page (shared migration 0114).
 *
 * One row per type this deployment can serve. The columns answer the four
 * questions an operator has about a tile in the "+ Toolkit" chooser: what it is
 * called, what was decided about it, WHICH LAYER decided, and whether an
 * admitted worker can actually build it.
 *
 * ## The capability chip is advisory, and it says so
 *
 * `unverified` does NOT mean the type fails. It means neither the pinned Python
 * worker image nor the Rust worker is KNOWN to carry it. The server sends a
 * sentence with every verdict and this table puts it in the chip's title, so
 * the chip cannot be read as a refusal on its own. Nothing here filters on it:
 * the served catalogue is decided by the policy, never by this column.
 *
 * ## A row with a decision this build does not know renders it verbatim
 *
 * The server can gain an availability before this page does, and rendering an
 * unfamiliar one as "Default" would be a confident wrong answer where the raw
 * word is a correct one.
 */
import { memo, useMemo } from 'react';

import FolderOpenOutlinedIcon from '@mui/icons-material/FolderOpenOutlined';
import Tooltip from '@mui/material/Tooltip';

import { t } from '@/shared/i18n';
import { DataTable, RowActions, useTableSort, type GridTableColumn, type RowAction } from '@/shared/ui/grid-table';
import { StatusChip, type StatusTone } from '@/shared/ui/status-chip';

import { toolkitCategoryLabel } from './toolkitCategoryLabel';
import { ADMIN_ACTION } from './adminItemIds';
import { useAdminActionControl } from './adminWriteAccess';
import type { AdminToolkitType } from './api/adminToolkitTypesApi';

export interface AdminToolkitTypesTableProps {
  readonly types: readonly AdminToolkitType[];
  /** Asked to decide about one type. */
  readonly onDecide?: (toolkitType: AdminToolkitType) => void;
  /** Asked to open the per-project exceptions for one type. */
  readonly onProjects?: (toolkitType: AdminToolkitType) => void;
}

interface ToolkitTypeGridRow extends AdminToolkitType {
  readonly id: string;
  /** The text of "Decided by", so the column sorts by what it shows. */
  readonly decidedBy: string;
}

const AVAILABILITY_CHIPS: Record<string, { readonly tone: StatusTone; readonly label: () => string }> = {
  default: {
    tone: 'neutral',
    label: () => t('pages.admin.toolkitTypes.availability.default', 'Default'),
  },
  enabled: {
    tone: 'success',
    label: () => t('pages.admin.toolkitTypes.availability.enabled', 'Enabled'),
  },
  disabled: {
    tone: 'danger',
    label: () => t('pages.admin.toolkitTypes.availability.disabled', 'Disabled'),
  },
  restricted: {
    tone: 'warning',
    label: () => t('pages.admin.toolkitTypes.availability.restricted', 'Restricted'),
  },
};

function availabilityChip(value: unknown): { tone: StatusTone; label: string } {
  const key = typeof value === 'string' && value !== '' ? value : 'default';
  const known = AVAILABILITY_CHIPS[key];
  return known ? { tone: known.tone, label: known.label() } : { tone: 'neutral', label: key };
}

const SOURCE_LABELS: Record<string, () => string> = {
  default: () => t('pages.admin.toolkitTypes.source.default', 'Not decided'),
  deployment: () => t('pages.admin.toolkitTypes.source.deployment', 'Deployment'),
  project: () => t('pages.admin.toolkitTypes.source.project', 'Project'),
};

function sourceLabel(value: unknown): string {
  const key = typeof value === 'string' ? value : '';
  const known = SOURCE_LABELS[key];
  return known ? known() : key;
}

const toolkitTypeKey = (row: ToolkitTypeGridRow): string => row.id;

/** The text of "Decided by": the source, and who decided when it is known. */
function decidedBy(row: AdminToolkitType): string {
  return row.decided_by === '' ? sourceLabel(row.source) : `${sourceLabel(row.source)} · ${row.decided_by}`;
}

export const AdminToolkitTypesTable = memo(function AdminToolkitTypesTable({
  types,
  onDecide,
  onProjects,
}: AdminToolkitTypesTableProps) {
  // View-only mode (R3.4b, issue 2613): Decide is disabled; Projects stays,
  // because its dialog lists the exceptions (a read) and disables its writes.
  const viewOnly = useAdminActionControl(ADMIN_ACTION.toolkitTypeManage).disabled;
  const { sort, handleSort, sortRows } = useTableSort<ToolkitTypeGridRow>({ defaultField: 'label' });
  const rows = useMemo<ToolkitTypeGridRow[]>(
    () =>
      sortRows(
        types.map((toolkitType) => ({
          ...toolkitType,
          id: toolkitType.type,
          decidedBy: decidedBy(toolkitType),
        })),
      ),
    [types, sortRows],
  );

  const columns = useMemo<GridTableColumn<ToolkitTypeGridRow>[]>(
    () => [
      {
        field: 'label',
        label: t('pages.admin.toolkitTypes.column.name', 'Toolkit'),
        width: 'minmax(9rem, 1.2fr)',
        sortable: true,
      },
      {
        field: 'type',
        label: t('pages.admin.toolkitTypes.column.type', 'Type key'),
        width: 'minmax(8rem, 1fr)',
        sortable: true,
        hideBelow: 760,
      },
      {
        field: 'category',
        label: t('pages.admin.toolkitTypes.column.category', 'Category'),
        width: 'minmax(7rem, 0.9fr)',
        sortable: true,
        render: (row) => toolkitCategoryLabel(row.category),
        hideBelow: 900,
      },
      {
        field: 'availability',
        label: t('pages.admin.toolkitTypes.column.availability', 'Availability'),
        width: '9rem',
        sortable: true,
        render: (row) => {
          const chip = availabilityChip(row.availability);
          return (
            <Tooltip title={row.reason}>
              <span>
                <StatusChip variant="chip" tone={chip.tone} label={chip.label} />
              </span>
            </Tooltip>
          );
        },
      },
      {
        field: 'decidedBy',
        label: t('pages.admin.toolkitTypes.column.decidedBy', 'Decided by'),
        width: 'minmax(8rem, 1fr)',
        sortable: true,
        hideBelow: 1000,
      },
      {
        field: 'capability',
        label: t('pages.admin.toolkitTypes.column.worker', 'Worker support'),
        width: '9rem',
        hideBelow: 1100,
        render: (row) => {
          const supported = row.capability?.verdict === 'supported';
          return (
            <Tooltip title={row.capability?.reason ?? ''}>
              <span>
                <StatusChip
                  variant="chip"
                  tone={supported ? 'info' : 'neutral'}
                  label={
                    supported
                      ? t('pages.admin.toolkitTypes.worker.supported', 'Carried')
                      : t('pages.admin.toolkitTypes.worker.unverified', 'Unverified')
                  }
                />
              </span>
            </Tooltip>
          );
        },
      },
      {
        field: 'project_grants',
        label: t('pages.admin.toolkitTypes.column.exceptions', 'Project exceptions'),
        width: '9rem',
        align: 'right',
        hideBelow: 1200,
        render: (row) => String(row.project_grants.length),
      },
      // The actions column is APPENDED, not rendered inert. Without both
      // handlers there is no write to make, and a disabled button would imply
      // there was one.
      ...(onDecide && onProjects
        ? [
            {
              field: 'actions',
              label: t('pages.admin.toolkitTypes.column.actions', 'Actions'),
              width: '6rem',
              align: 'right' as const,
              render: (row: ToolkitTypeGridRow) => {
                const actions: RowAction[] = [
                  {
                    kind: 'custom',
                    label: t('pages.admin.toolkitTypes.action.decide', 'Decide'),
                    showLabel: true,
                    disabled: viewOnly,
                    onClick: () => onDecide(row),
                  },
                ];
                // Exceptions hang off a decision, so a type at its default
                // offers no projects control: the server answers 409 for a
                // grant with no decision, and a button whose only outcome is a
                // refusal is worse than no button.
                if (row.availability !== 'default') {
                  actions.push({
                    kind: 'custom',
                    label: t('pages.admin.toolkitTypes.action.projects', 'Projects'),
                    icon: <FolderOpenOutlinedIcon fontSize="small" />,
                    onClick: () => onProjects(row),
                  });
                }
                return <RowActions rowName={row.label} actions={actions} />;
              },
            },
          ]
        : []),
    ],
    [onDecide, onProjects, viewOnly],
  );

  return (
    <DataTable
      label={t('pages.admin.toolkitTypes.tableLabel', 'Toolkit types this platform can serve')}
      columns={columns}
      rows={rows}
      getRowKey={toolkitTypeKey}
      sort={sort}
      onSort={handleSort}
      emptyMessage={t('pages.admin.toolkitTypes.empty', 'No toolkit type matches these filters.')}
      data-testid="admin-toolkit-types-table"
    />
  );
});
