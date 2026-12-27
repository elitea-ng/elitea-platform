/**
 * The descriptor listing for the admin Service Descriptors page (unit A14).
 *
 * Reference: `frontends/admin_ui/frontend/src/pages/ServiceDescriptorsPage/
 * ServiceDescriptorsTable.jsx` (read-only). A rewrite, not a copy: the console's
 * shared `DataTable` (issue 4789), as `AdminSecretsTable`. The rows are all
 * here, so a click on a header sorts them in the page.
 *
 * ## Why this exists when the endpoint always refuses
 *
 * Because the alternative is worse. `ServiceDescriptors.tsx` renders the SERVER's
 * refusal rather than a hardcoded sentence, precisely so the explanation cannot
 * outlive its truth — and that property is only real if a 200 with rows produces
 * a listing. Without this component, a future stub answering 200 would render a
 * blank page and nobody would find out. With it, the rows appear and the
 * unavailability notice does not.
 *
 * It is about sixty lines and it is exercised: `ServiceDescriptors.test.tsx`
 * serves rows and asserts they render, with the notice absent.
 *
 * ## The delete action is still absent; ACTIVATION is not
 *
 * The reference puts a delete icon on every row, behind a `window.confirm`,
 * calling `DELETE /elitea_core/register_descriptor/{project_id}`. That verb
 * REVOKES on this platform — terminal, with a recorded revoker — and no page
 * control issues it. The rule this unit follows is "implement the write for
 * real, or render it unavailable — never a no-op control".
 *
 * The actions column added by migration 0109 follows the same rule in the other
 * direction: Activate and Deactivate are real writes against real routes, and
 * each appears only on the rows where the server would accept it. An inactive
 * row gets Activate; an active row gets Deactivate; a revoked or unregistered
 * row gets neither, because there is nothing the operator can do to it here and
 * a disabled button would imply there was.
 *
 * ACTIVATE CARRIES THE ROW'S OWN DIGEST. The dialog sends
 * `published_manifest_digest` as `expected_digest`, so the request asserts what
 * the operator was looking at when they decided. A digest re-read at click time
 * would assert nothing — it would agree with whatever the provider had just
 * published, which is the case the compare-and-swap exists to catch. A row with
 * no digest therefore offers no Activate: there is nothing to assert.
 */
import { memo, useMemo } from 'react';

import PauseCircleOutlineOutlinedIcon from '@mui/icons-material/PauseCircleOutlineOutlined';
import PlayCircleOutlineOutlinedIcon from '@mui/icons-material/PlayCircleOutlineOutlined';

import { t } from '@/shared/i18n';
import { DataTable, RowActions, useTableSort, type GridTableColumn, type RowAction } from '@/shared/ui/grid-table';
import { StatusChip, type StatusTone } from '@/shared/ui/status-chip';

import { ADMIN_ACTION } from './adminItemIds';
import { ProjectRef } from './ProjectRef';
import { useAdminActionControl } from './adminWriteAccess';
import type { AdminServiceDescriptor } from './api/adminServiceDescriptorsApi';

export interface AdminServiceDescriptorsTableProps {
  readonly descriptors: readonly AdminServiceDescriptor[];
  /**
   * Asked to activate one row. Optional: without both handlers the actions
   * column is not rendered at all, rather than rendered inert.
   */
  readonly onActivate?: (descriptor: AdminServiceDescriptor) => void;
  readonly onDeactivate?: (descriptor: AdminServiceDescriptor) => void;
}

interface DescriptorGridRow extends AdminServiceDescriptor {
  readonly id: string;
}

/**
 * The row key is the descriptor's own identity — the legacy runtime keyed the
 * stored row on exactly this triple (`json.dumps({project_id, provider_name,
 * service_location_url}, sort_keys=True)`), so one provider registered at two
 * URLs, or in two projects, is two rows and must not collapse into one.
 */
function rowKey(descriptor: AdminServiceDescriptor): string {
  return JSON.stringify([descriptor.project_id, descriptor.provider_name, descriptor.service_location_url]);
}

/**
 * The THREE presentations of the `healthy` column, each pairing its colour with
 * its label. `label` is a function because `t` must be called at render time,
 * not at module load, or a locale switch would not reach it.
 *
 * The third one is the reason this is a lookup and not a ternary. The server
 * answers `null` for "no health projection is fresh enough to say", which is a
 * different statement from "down" — the legacy runtime could not make it, and
 * reading that `null` as `false` here would put the lie back on the screen
 * after the server stopped telling it. A two-state column FORCES the server to
 * choose, which is why the API type is `boolean | null` and this map has three
 * entries.
 */
const HEALTH_CHIPS = {
  yes: {
    tone: 'success',
    label: () => t('pages.admin.serviceDescriptors.healthy.yes', 'Yes'),
  },
  no: {
    tone: 'danger',
    label: () => t('pages.admin.serviceDescriptors.healthy.no', 'No'),
  },
  unknown: {
    tone: 'neutral',
    label: () => t('pages.admin.serviceDescriptors.healthy.unknown', 'Unknown'),
  },
} as const;

/**
 * `undefined` joins `null` in the unknown bucket. A row that omits the field
 * entirely says exactly as little as one that sends null, and only `true` and
 * `false` are claims.
 */
function healthChip(value: boolean | null | undefined) {
  if (value === true) return HEALTH_CHIPS.yes;
  if (value === false) return HEALTH_CHIPS.no;
  return HEALTH_CHIPS.unknown;
}

/**
 * The admission states, and the one column that makes a REVOKE visible.
 *
 * The listing is driven by every origin ever registered, and DELETE revokes
 * rather than deleting — an admission that was once in force is a fact about
 * what this deployment ran. So a revoked provider stays in the table. Without
 * this column it stays there looking exactly like a live one, and an operator
 * who revokes it, reloads, and sees no change concludes the revoke failed.
 *
 * `unregistered` is not an error: it is an origin with no admitted revision
 * yet, which is a real state and the one an operator is usually looking for.
 */
const STATUS_CHIPS: Record<string, { readonly tone: StatusTone; readonly label: () => string }> = {
  active: {
    tone: 'success',
    label: () => t('pages.admin.serviceDescriptors.status.active', 'Active'),
  },
  inactive: {
    tone: 'warning',
    label: () => t('pages.admin.serviceDescriptors.status.inactive', 'Inactive'),
  },
  revoked: {
    tone: 'danger',
    label: () => t('pages.admin.serviceDescriptors.status.revoked', 'Revoked'),
  },
  unregistered: {
    tone: 'neutral',
    label: () => t('pages.admin.serviceDescriptors.status.unregistered', 'Not registered'),
  },
};

/**
 * A state this build does not know is shown VERBATIM rather than mapped to a
 * default. The admission plane can gain a state before this page does, and
 * rendering an unfamiliar one as "Not registered" would be a confident wrong
 * answer where the raw word is a correct one.
 */
function statusChip(value: unknown): { tone: StatusTone; label: string } {
  const key = typeof value === 'string' && value !== '' ? value : 'unregistered';
  const known = STATUS_CHIPS[key];
  return known ? { tone: known.tone, label: known.label() } : { tone: 'neutral', label: key };
}

const descriptorKey = (row: DescriptorGridRow): string => row.id;

export const AdminServiceDescriptorsTable = memo(function AdminServiceDescriptorsTable({
  descriptors,
  onActivate,
  onDeactivate,
}: AdminServiceDescriptorsTableProps) {
  // View-only mode (R3.4b, issue 2613): Activate and Deactivate are disabled.
  const viewOnly = useAdminActionControl(ADMIN_ACTION.descriptorActivate).disabled;
  const { sort, handleSort, sortRows } = useTableSort<DescriptorGridRow>({ defaultField: 'provider_name' });
  const rows = useMemo<DescriptorGridRow[]>(
    () => sortRows(descriptors.map((descriptor) => ({ ...descriptor, id: rowKey(descriptor) }))),
    [descriptors, sortRows],
  );

  const columns = useMemo<GridTableColumn<DescriptorGridRow>[]>(
    () => [
      {
        field: 'project_id',
        label: t('pages.admin.serviceDescriptors.column.project', 'Project'),
        width: '11rem',
        sortable: true,
        render: (row) => <ProjectRef projectId={String(row.project_id)} />,
      },
      {
        field: 'provider_name',
        label: t('pages.admin.serviceDescriptors.column.provider', 'Provider'),
        width: 'minmax(9rem, 1fr)',
        sortable: true,
      },
      {
        field: 'service_location_url',
        label: t('pages.admin.serviceDescriptors.column.url', 'Service URL'),
        width: 'minmax(12rem, 2fr)',
        sortable: true,
        hideBelow: 760,
      },
      {
        field: 'status',
        label: t('pages.admin.serviceDescriptors.column.status', 'Admission'),
        width: '9rem',
        sortable: true,
        render: (row) => {
          const status = statusChip(row.status);
          return (
            <span title={row.reason === undefined || row.reason === '' ? undefined : row.reason}>
              <StatusChip variant="chip" tone={status.tone} label={status.label} />
            </span>
          );
        },
      },
      {
        field: 'healthy',
        label: t('pages.admin.serviceDescriptors.column.healthy', 'Healthy'),
        width: '8rem',
        sortable: true,
        hideBelow: 640,
        // The tone and the label come from ONE selection, not two ternaries.
        // Two would be two places to flip, and a green chip reading "No" is a
        // defect no reasonable assertion can catch. Selecting the pair together
        // makes the pair impossible to disagree with itself.
        render: (row) => {
          const health = healthChip(row.healthy);
          return <StatusChip variant="chip" tone={health.tone} label={health.label()} />;
        },
      },
      ...(onActivate && onDeactivate
        ? [
            {
              field: 'actions',
              label: t('pages.admin.serviceDescriptors.column.actions', 'Actions'),
              width: '6rem',
              align: 'right' as const,
              render: (row: DescriptorGridRow) => {
                const actions: RowAction[] = [];
                if (row.status === 'active') {
                  actions.push({
                    kind: 'custom',
                    label: t('pages.admin.serviceDescriptors.action.deactivate', 'Deactivate'),
                    icon: <PauseCircleOutlineOutlinedIcon fontSize="small" />,
                    disabled: viewOnly,
                    onClick: () => onDeactivate(row),
                  });
                } else if (row.status === 'inactive' && row.published_manifest_digest) {
                  // Only `inactive` can be activated, and only with a digest to
                  // assert. `revoked` is terminal and `unregistered` has no
                  // revision — offering a control on either would be a button
                  // whose only outcome is a refusal.
                  actions.push({
                    kind: 'custom',
                    label: t('pages.admin.serviceDescriptors.action.activate', 'Activate'),
                    icon: <PlayCircleOutlineOutlinedIcon fontSize="small" />,
                    disabled: viewOnly,
                    onClick: () => onActivate(row),
                  });
                }
                return actions.length === 0 ? null : <RowActions rowName={row.provider_name} actions={actions} />;
              },
            },
          ]
        : []),
    ],
    [onActivate, onDeactivate, viewOnly],
  );

  return (
    <DataTable
      label={t('pages.admin.serviceDescriptors.tableLabel', 'Registered service descriptors')}
      columns={columns}
      rows={rows}
      getRowKey={descriptorKey}
      sort={sort}
      onSort={handleSort}
      emptyMessage={t('pages.admin.serviceDescriptors.empty', 'No service descriptors are registered.')}
      data-testid="admin-service-descriptors-table"
    />
  );
});
