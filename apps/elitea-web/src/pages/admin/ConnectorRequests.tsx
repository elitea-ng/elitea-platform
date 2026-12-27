/**
 * Console › Connector requests (ADR-0044 decision 1, #1501): the approval
 * queue of the default-deny connector catalogue. Each request shows what an
 * approver needs to judge it: the requester, the connector, the projects (or
 * the whole platform), the declared tools with their ADR-0041 categories,
 * the egress hosts and the data classes. Approve writes the toolkit-type
 * grants and the worker egress allowlist entries in one transaction; reject
 * needs a reason. The requester can never decide their own request (the
 * server refuses it). Behind `connector.approve`, like the server routes.
 *
 * "Create requests for connectors in use" is the on-ramp to approved_only:
 * one submitted request per toolkit type or MCP server already configured in
 * a project, for ANOTHER approver to decide (the creator cannot).
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Dialog from '@mui/material/Dialog';
import DialogActions from '@mui/material/DialogActions';
import DialogContent from '@mui/material/DialogContent';
import DialogTitle from '@mui/material/DialogTitle';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { ConnectorRequest, ConnectorRequestState } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DrawerPage } from '@/shared/ui/settings/DrawerPage';
import { ShortIds } from '@/shared/ui/IdText';

import { AdminTable } from './AdminTable';
import { requestColumns } from './ConnectorRequestsColumns';
import { AdminViewOnlyNotice, AdminWritable } from './AdminWritable';
import { ADMIN_ITEM } from './adminItemIds';
import { connectorStateLabel } from './connectorRequestLabels';
import { useAdminWritable, useAdminWriteControl } from './adminWriteAccess';
import {
  describeDecisionError,
  useAdminConnectorRequests,
  useConnectorInventory,
  useCreateInventoryRequests,
  useDecideConnectorRequest,
} from './api/adminConnectorRequestsApi';
import { useAdminListUrlState, useClampOffset } from './useAdminListUrlState';

const STATES: readonly (ConnectorRequestState | '')[] = ['submitted', 'approved', 'rejected', 'withdrawn', 'draft', ''];

/** The queue opens on what waits for a decision; `''` is every state. */
const LIST_DEFAULTS: { readonly state: ConnectorRequestState | '' } = { state: 'submitted' };
const FILTER_VALUES = { state: STATES } as const;
/** Rows per page when the address names no size. */
const DEFAULT_PAGE_SIZE = 50;

function stateLabel(state: ConnectorRequestState | ''): string {
  return state === '' ? t('pages.admin.connectorRequests.state.all', 'All') : connectorStateLabel(state);
}

interface Pending {
  readonly row: ConnectorRequest;
  readonly approve: boolean;
}

export function AdminConnectorRequests(): ReactNode {
  return (
    <AdminWritable itemId={ADMIN_ITEM.connectorRequests}>
      <ConnectorRequestsPage />
    </AdminWritable>
  );
}

function ConnectorRequestsPage(): ReactNode {
  const { filters, setFilter, offset, setOffset, pageSize, setPageSize } = useAdminListUrlState(
    LIST_DEFAULTS,
    DEFAULT_PAGE_SIZE,
    FILTER_VALUES,
  );
  const [pending, setPending] = useState<Pending>();
  const viewOnly = useAdminWriteControl().disabled;
  const inventoryRequests = useInventoryRequests();
  const list = useAdminConnectorRequests(filters.state, { limit: pageSize, offset });
  const rows = list.data?.rows ?? [];
  const total = list.data?.total ?? 0;
  useClampOffset(list.data !== undefined, { offset, pageSize, shown: rows.length, total }, setOffset);

  return (
    <DrawerPage sx={{ padding: '1rem 1.5rem' }}>
      <Typography variant="headingLarge" component="h1" sx={titleSx}>
        {t('pages.admin.connectorRequests.title', 'Connector requests')}
      </Typography>
      <Typography variant="bodyMedium" color="text.secondary" sx={subtitleSx}>
        {t(
          'pages.admin.connectorRequests.subtitle',
          'With the connector catalogue set to approved only, a toolkit type or MCP server is usable once a request for it is approved here. Approving grants the type and adds the egress hosts.',
        )}
      </Typography>

      <AdminViewOnlyNotice />

      <InventoryResult create={inventoryRequests} />

      <AdminTable
        label={t('pages.admin.connectorRequests.tableLabel', 'Connector requests')}
        columns={requestColumns(viewOnly, (row, approve) => setPending({ row, approve }))}
        rows={rows}
        getRowKey={(row) => String(row.id)}
        getRowTestId={(row) => `connector-request-row-${row.id}`}
        isLoading={list.isLoading}
        isFetching={list.isFetching}
        error={
          list.isError
            ? {
                message: t('pages.admin.connectorRequests.loadError', 'Could not read the connector requests.'),
                onRetry: () => void list.refetch(),
              }
            : undefined
        }
        emptyMessage={t('pages.admin.connectorRequests.empty', 'No connector request in this state.')}
        data-testid="connector-requests-table"
        bar={{
          action: <InventoryAction create={inventoryRequests} />,
          filters: (
            <TextField
              select
              size="small"
              label={t('pages.admin.connectorRequests.filter.state', 'State')}
              value={filters.state}
              onChange={(event) => setFilter('state', event.target.value as ConnectorRequestState | '')}
              sx={filterSx}
              slotProps={{ htmlInput: { 'data-testid': 'connector-requests-state' } }}
            >
              {STATES.map((value) => (
                <MenuItem key={value === '' ? 'all' : value} value={value}>
                  {stateLabel(value)}
                </MenuItem>
              ))}
            </TextField>
          ),
        }}
        pager={{
          offset,
          pageSize,
          shown: rows.length,
          total,
          onOffset: setOffset,
          onPageSize: setPageSize,
          testId: 'connector-requests-pager',
        }}
      />

      {pending !== undefined && <DecisionDialog pending={pending} onClose={() => setPending(undefined)} />}
    </DrawerPage>
  );
}

/**
 * The on-ramp to approved_only: how many connectors in use no approved
 * request covers, and the button that creates a submitted request for each
 * one without an open or approved request.
 */
function useInventoryRequests() {
  const access = useAdminWritable(ADMIN_ITEM.connectorRequests);
  return access.guard(useCreateInventoryRequests());
}

type InventoryRequests = ReturnType<typeof useInventoryRequests>;

/** The button, and beside it how many connectors still have no approved request. */
function InventoryAction({ create }: { readonly create: InventoryRequests }): ReactNode {
  const inventory = useConnectorInventory();
  const access = useAdminWritable(ADMIN_ITEM.connectorRequests);
  const missing = inventory.data?.without_approval;

  return (
    <Box sx={inventoryRowSx} data-testid="connector-inventory">
      {missing !== undefined && (
        <Typography variant="bodySmall" color="text.secondary" data-testid="connector-inventory-count">
          {t(
            'pages.admin.connectorRequests.inventory.count',
            '{{missing}} of {{inUse}} connectors in use have no approved request.',
            { missing, inUse: inventory.data?.in_use ?? 0 },
          )}
        </Typography>
      )}
      <Button
        size="small"
        variant="contained"
        disabled={!access.writable || create.isPending || missing === 0}
        onClick={() => create.mutate()}
        data-testid="connector-inventory-create"
      >
        {t('pages.admin.connectorRequests.inventory.create', 'Create requests for connectors in use')}
      </Button>
    </Box>
  );
}

/** What the button did: created, skipped, failed. */
function InventoryResult({ create }: { readonly create: InventoryRequests }): ReactNode {
  if (!create.isSuccess && !create.isError) return null;
  return (
    <Box sx={inventorySx}>
      {create.isSuccess && (
        <Alert severity="success" onClose={() => create.reset()} data-testid="connector-inventory-created">
          {t(
            'pages.admin.connectorRequests.inventory.created',
            'Created {{created}} request(s); {{skipped}} connector(s) already had an open or approved request. Another connector approver must decide them.',
            { created: create.data.created, skipped: create.data.skipped },
          )}
        </Alert>
      )}
      {create.isSuccess && create.data.failed.length > 0 && (
        <Alert severity="warning" data-testid="connector-inventory-failed">
          {t(
            'pages.admin.connectorRequests.inventory.failed',
            'No request could be created for {{count}} connector(s); request them by hand:',
            { count: create.data.failed.length },
          )}
          <Box component="ul" sx={{ m: 0, pl: 2 }}>
            {create.data.failed.map((failure) => (
              <li key={`${failure.target_kind}:${failure.target}`}>
                {failure.target}: {failure.reason}
              </li>
            ))}
          </Box>
        </Alert>
      )}
      {create.isError && <Alert severity="error">{describeDecisionError(create.error)}</Alert>}
    </Box>
  );
}

/** Approve (reason optional) or reject (reason required) one request. */
function DecisionDialog({ pending, onClose }: { readonly pending: Pending; readonly onClose: () => void }): ReactNode {
  const [reason, setReason] = useState('');
  const access = useAdminWritable(ADMIN_ITEM.connectorRequests);
  const decide = access.guard(useDecideConnectorRequest());
  const { row, approve } = pending;
  const confirm = (): void => decide.mutate({ id: row.id, approve, reason: reason.trim() }, { onSuccess: onClose });

  return (
    <Dialog open onClose={onClose} fullWidth maxWidth="sm">
      <DialogTitle>
        <ShortIds
          text={
            approve
              ? t('pages.admin.connectorRequests.approveTitle', 'Approve connector request #{{id}}?', { id: row.id })
              : t('pages.admin.connectorRequests.rejectTitle', 'Reject connector request #{{id}}?', { id: row.id })
          }
        />
      </DialogTitle>
      <DialogContent>
        <TextField
          fullWidth
          multiline
          minRows={2}
          margin="normal"
          required={!approve}
          label={t('pages.admin.connectorRequests.reason', 'Reason')}
          value={reason}
          onChange={(event) => setReason(event.target.value)}
          slotProps={{ htmlInput: { maxLength: 1000, 'data-testid': 'connector-request-reason' } }}
        />
        {decide.isError && <Alert severity="error">{describeDecisionError(decide.error)}</Alert>}
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose}>{t('common.cancel', 'Cancel')}</Button>
        <Button
          variant="contained"
          color={approve ? 'primary' : 'error'}
          disabled={!access.writable || decide.isPending || (!approve && reason.trim() === '')}
          onClick={confirm}
          data-testid="connector-request-confirm"
        >
          {approve
            ? t('pages.admin.connectorRequests.approve', 'Approve')
            : t('pages.admin.connectorRequests.reject', 'Reject')}
        </Button>
      </DialogActions>
    </Dialog>
  );
}

const titleSx: SxProps<Theme> = { marginBottom: '0.25rem' };
const subtitleSx: SxProps<Theme> = { marginBottom: '1rem' };
const filterSx: SxProps<Theme> = { minWidth: '12rem' };
const inventorySx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: '0.5rem', marginBottom: '1rem' };
const inventoryRowSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: '0.75rem' };
