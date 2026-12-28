/**
 * The queue table for the admin App Requests page (unit A14).
 *
 * Reference: `frontends/admin_ui/frontend/src/pages/AppRequestsPage/AppRequestsPage.jsx`
 * (read-only). A rewrite, not a copy: the console's shared `DataTable`
 * (issue 4789), as `./AdminProjectsTable` and `./AdminUsersTable`. The order
 * is the server's.
 *
 * ## Two columns the reference gets wrong, corrected here
 *
 *  - "Application" renders `entity_id`, underscores replaced by spaces and
 *    capitalised. `entity_id` is an opaque catalogue key with no requirement to
 *    be legible: the shipped clients send `wikis_Wikis` (which renders as "Wikis
 *    Wikis") and, from elitea-web, a synthetic numeric hash. `issue_type` is the
 *    label the requesting client actually displayed for the entry, so that is
 *    what this column shows, with the key beneath it — the operator needs both,
 *    and neither is guessed at.
 *  - The reference has no column for `rejection_comment` at all, so a rejection
 *    reason is write-only: the moderator types it, the requester is told, and
 *    the queue itself can never show it again. It is rendered here on the
 *    rejected rows.
 *
 * ## The model-connection request `entity_id` convention
 *
 * `entity_id` is genuinely opaque for most issue types (`wikis_Wikis`, a
 * synthetic hash), so the subtitle above renders it verbatim. Model
 * connection requests encode it as `provider:<type>` or `model:<name>`
 * instead — `describeEntityId` below recognises those two prefixes and
 * renders a readable label ("Provider: openai", "Model: gpt-4o"); anything
 * that does not match either prefix falls through unchanged, which is every
 * `entity_id` this deployment has ever produced before this convention.
 */
import { memo, useMemo } from 'react';

import CancelOutlinedIcon from '@mui/icons-material/CancelOutlined';
import CheckCircleOutlineIcon from '@mui/icons-material/CheckCircleOutlineOutlined';
import Box from '@mui/material/Box';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { StatusChip, type StatusTone } from '@/shared/ui/status-chip';
import {
  DataTable,
  RowActions,
  formatDateTime,
  type DataTableError,
  type GridTableColumn,
  type GridTableSort,
  type RowAction,
} from '@/shared/ui/grid-table';

import { ProjectRef } from './ProjectRef';

import { useAdminWriteControl } from './adminWriteAccess';
import type { AppRequestRow, AppRequestStatus } from './api/adminAppRequestsApi';

export interface AppRequestsTableProps {
  requests: readonly AppRequestRow[];
  isLoading: boolean;
  sortField: string;
  sortDirection: 'asc' | 'desc';
  onSort: (field: string, direction: 'asc' | 'desc') => void;
  /** Absent ⇒ the control is not rendered at all (this user may not decide). */
  onApprove: ((request: AppRequestRow) => void) | undefined;
  onOpenReject: ((request: AppRequestRow) => void) | undefined;
  /** Ids whose decision is in flight. */
  pendingIds: ReadonlySet<string>;
  /** The queue could not be read: the reason and the way to ask again. */
  error?: DataTableError | undefined;
}

const STATUS_TONE: Record<AppRequestStatus, StatusTone> = {
  pending: 'warning',
  approved: 'success',
  rejected: 'danger',
};

/** "Wikis, ada@example.com": two requests of one kind are told apart by who asked. */
function requestName(request: {
  readonly issue_type: string;
  readonly user_email?: string | null | undefined;
}): string {
  const asked = request.user_email;
  return asked === undefined || asked === null || asked === '' ? request.issue_type : `${request.issue_type}, ${asked}`;
}

function statusLabel(status: AppRequestStatus): string {
  switch (status) {
    case 'approved':
      return t('pages.admin.appRequests.status.approved', 'Approved');
    case 'rejected':
      return t('pages.admin.appRequests.status.rejected', 'Rejected');
    case 'pending':
      return t('pages.admin.appRequests.status.pending', 'Pending');
  }
}

/**
 * Timestamps arrive as the server's naive UTC strings (the column is `TIMESTAMP`
 * WITHOUT time zone, matching the legacy model). `Z` is appended so the browser
 * reads them as UTC rather than as local time — the same correction the Audit
 * Trail port makes, and without it every row is off by the viewer's offset.
 */
function formatTimestamp(value: string): string {
  if (!value) return '—';
  return formatDateTime(/[Z+]|-\d\d:\d\d$/.test(value) ? value : `${value}Z`);
}

/**
 * Renders `provider:<type>` / `model:<name>` as a readable label; anything
 * else (every non-model-request `entity_id` today) passes through unchanged.
 * See this module's header for the convention.
 *
 * The name half is `encodeURIComponent`-ed at the point this address is built
 * (`features/settings/ui/ai-configuration/RequestModelConnection.tsx`'s
 * `buildModelConnectionEntityId` — `entity_id` travels as a raw path segment,
 * so an unescaped `/` in a vendor-prefixed model id would split it), so it is
 * decoded back here for display. `decodeURIComponent` throws on a malformed
 * escape; falling back to the raw value on that keeps a corrupt one visible
 * instead of blanking the row.
 */
function describeEntityId(entityId: string): string {
  const separator = entityId.indexOf(':');
  if (separator <= 0) return entityId;
  const prefix = entityId.slice(0, separator);
  const rawValue = entityId.slice(separator + 1);
  if (!rawValue) return entityId;
  let value = rawValue;
  try {
    value = decodeURIComponent(rawValue);
  } catch {
    // Malformed percent-encoding — show the raw value rather than throw.
  }
  if (prefix === 'provider') {
    return `${t('pages.admin.appRequests.entity.provider', 'Provider')}: ${value}`;
  }
  if (prefix === 'model') {
    return `${t('pages.admin.appRequests.entity.model', 'Model')}: ${value}`;
  }
  return entityId;
}

function Muted({ text, title }: { readonly text: string; readonly title?: string }): React.ReactElement {
  return (
    <Tooltip title={title ?? text} placement="top-start">
      <Typography
        variant="bodyMedium"
        sx={{ color: 'role.textMuted', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}
      >
        {text || '—'}
      </Typography>
    </Tooltip>
  );
}

function DescriptionCell({ row }: { readonly row: AppRequestRow }): React.ReactElement {
  const { description, rejection_comment: reason, created_project_id: projectId } = row;
  // A Project Request's approval (#871) causes something the six other issue
  // types never do: a real project. Surfacing the id here is the only place an
  // operator can see WHICH project one of their approvals created.
  if (projectId !== undefined) {
    return (
      <Box sx={cellColumnSx}>
        <Muted text={description} />
        <Typography variant="bodySmall" sx={{ color: 'role.success' }}>
          {t('pages.admin.appRequests.projectCreatedLabel', 'Project created:')}{' '}
          <ProjectRef projectId={String(projectId)} />
        </Typography>
      </Box>
    );
  }
  if (reason === null || reason === '') return <Muted text={description} />;
  // A rejection reason has nowhere else to go: the operator's own words would
  // be invisible the moment the dialog closes.
  return (
    <Box sx={cellColumnSx}>
      <Muted text={description} />
      <Tooltip title={reason} placement="top-start">
        <Typography
          variant="bodySmall"
          sx={{ color: 'role.danger', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}
        >
          {t('pages.admin.appRequests.reasonPrefix', 'Reason:')} {reason}
        </Typography>
      </Tooltip>
    </Box>
  );
}

const cellColumnSx = { display: 'flex', flexDirection: 'column', justifyContent: 'center', minWidth: 0 } as const;

const requestId = (request: AppRequestRow): string => request.id;

export const AppRequestsTable = memo(function AppRequestsTable({
  requests,
  isLoading,
  sortField,
  sortDirection,
  onSort,
  onApprove,
  onOpenReject,
  pendingIds,
  error,
}: AppRequestsTableProps) {
  // View-only mode (R3.4b, issue 2613): the decisions are disabled, not hidden.
  const viewOnly = useAdminWriteControl().disabled;

  const sort: GridTableSort | undefined = sortField ? { field: sortField, direction: sortDirection } : undefined;

  const columns: GridTableColumn<AppRequestRow>[] = useMemo(
    () => [
      {
        field: 'issue_type',
        label: t('pages.admin.appRequests.column.application', 'Application'),
        width: 'minmax(9rem, 1fr)',
        sortable: true,
        render: (request) => (
          <Box sx={cellColumnSx}>
            <Typography variant="bodyMedium" sx={{ overflow: 'hidden', textOverflow: 'ellipsis' }}>
              {request.issue_type || '—'}
            </Typography>
            <Typography
              variant="bodySmall"
              sx={{ color: 'role.textMuted', overflow: 'hidden', textOverflow: 'ellipsis' }}
            >
              {describeEntityId(request.entity_id) || '—'}
            </Typography>
          </Box>
        ),
      },
      {
        field: 'user_email',
        label: t('pages.admin.appRequests.column.user', 'Requesting User'),
        width: 'minmax(10rem, 1fr)',
        // Not on the server's sort allow-list — it is a joined column, not one of
        // this table's own — and an unknown `sort_by` there falls back to
        // `created_at`. A header that silently sorted by something else is worse
        // than one that does not sort.
        render: (request) => <Muted text={request.user_email} />,
      },
      {
        field: 'project_id',
        label: t('pages.admin.appRequests.column.project', 'Project'),
        width: '10rem',
        sortable: true,
        hideBelow: 900,
        render: (request) => <ProjectRef projectId={String(request.project_id)} />,
      },
      {
        field: 'description',
        label: t('pages.admin.appRequests.column.description', 'Description'),
        width: 'minmax(11rem, 1.6fr)',
        hideBelow: 760,
        render: (request) => <DescriptionCell row={request} />,
      },
      {
        field: 'status',
        label: t('pages.admin.appRequests.column.status', 'Status'),
        width: '7.5rem',
        sortable: true,
        render: (request) => (
          <StatusChip variant="chip" tone={STATUS_TONE[request.status]} label={statusLabel(request.status)} />
        ),
      },
      {
        field: 'created_at',
        label: t('pages.admin.appRequests.column.requestedAt', 'Requested At'),
        width: '11rem',
        sortable: true,
        hideBelow: 1000,
        render: (request) => formatTimestamp(request.created_at),
      },
      {
        field: 'actions',
        label: t('pages.admin.appRequests.column.actions', 'Actions'),
        width: '6.5rem',
        align: 'right',
        render: (request) => {
          // A decided request has nothing left to decide. The server would
          // accept a second approval, but re-notifying the requester of a
          // decision they already have is not a control worth offering.
          if (request.status !== 'pending') return null;
          const busy = viewOnly || pendingIds.has(request.id);
          const actions: RowAction[] = [];
          if (onApprove) {
            actions.push({
              kind: 'custom',
              label: t('pages.admin.appRequests.action.approve', 'Approve request'),
              icon: <CheckCircleOutlineIcon fontSize="small" color="success" />,
              disabled: busy,
              onClick: () => onApprove(request),
            });
          }
          if (onOpenReject) {
            actions.push({
              kind: 'custom',
              label: t('pages.admin.appRequests.action.reject', 'Reject request'),
              icon: <CancelOutlinedIcon fontSize="small" color="error" />,
              danger: true,
              disabled: busy,
              onClick: () => onOpenReject(request),
            });
          }
          return <RowActions rowName={requestName(request)} actions={actions} />;
        },
      },
    ],
    [onApprove, onOpenReject, pendingIds, viewOnly],
  );

  return (
    <DataTable
      label={t('pages.admin.appRequests.tableLabel', 'Access requests')}
      columns={columns}
      rows={requests}
      getRowKey={requestId}
      isLoading={isLoading && requests.length === 0}
      isFetching={isLoading && requests.length > 0}
      error={error}
      emptyMessage={t('pages.admin.appRequests.emptyAccess', 'No access requests')}
      sort={sort}
      onSort={(field) => onSort(field, field === sortField && sortDirection === 'asc' ? 'desc' : 'asc')}
      data-testid="admin-app-requests-table"
    />
  );
});
