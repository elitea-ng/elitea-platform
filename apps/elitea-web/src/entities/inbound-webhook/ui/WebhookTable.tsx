import type { ReactNode } from 'react';
import { useMemo } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { InboundWebhook } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { handleCopy } from '@/shared/lib/clipboard';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { ControlsDropdown, type ControlsDropdownItem } from '@/shared/ui/ControlsDropdown';
import {
  GridTable,
  GridTableBody,
  GridTableHeader,
  GridTableRow,
  useResponsiveColumns,
  type GridTableColumn,
} from '@/shared/ui/grid-table';
import { StatusChip, type StatusTone } from '@/shared/ui/status-chip';

import { fullAddress, whenText } from '../model/address';
import { approvalRuleLabel, authModeLabel, providerLabel } from '../model/kinds';

export type WebhookRowAction = 'pause' | 'resume' | 'rotate' | 'regenerate' | 'move' | 'revoke';

export interface WebhookTableProps {
  readonly webhooks: readonly InboundWebhook[];
  /** The person may read but not change: every action is off. */
  readonly isReadOnly: boolean;
  readonly busy: boolean;
  readonly onAction: (action: WebhookRowAction, webhook: InboundWebhook) => void;
}

function stateTone(state: InboundWebhook['state']): StatusTone {
  switch (state) {
    case 'active':
      return 'success';
    case 'suspended':
      return 'danger';
    case 'pending_acceptance':
      return 'warning';
    case 'paused':
    case 'revoked':
      return 'neutral';
  }
}

export function stateLabel(state: InboundWebhook['state']): string {
  switch (state) {
    case 'active':
      return t('entities.inboundWebhook.state.active', 'Active');
    case 'paused':
      return t('entities.inboundWebhook.state.paused', 'Paused');
    case 'suspended':
      return t('entities.inboundWebhook.state.suspended', 'Suspended');
    case 'pending_acceptance':
      return t('entities.inboundWebhook.state.pending', 'Waiting for its new owner');
    case 'revoked':
      return t('entities.inboundWebhook.state.revoked', 'Revoked');
  }
}

/** What a state means for the sender, and what the person should do about it. */
function stateNote(webhook: InboundWebhook): string | undefined {
  switch (webhook.state) {
    case 'suspended':
      return webhook.suspended_reason === 'owner_access'
        ? t(
            'entities.inboundWebhook.state.suspendedOwner',
            'Suspended because its owner can no longer run this version. Give the owner access again, then choose Resume. Resume makes a new secret and the old one stops working.',
          )
        : t(
            'entities.inboundWebhook.state.suspendedOther',
            'Suspended by the platform because its secret may have been exposed. Choose Resume to make a new secret; the old one stops working.',
          );
    case 'paused':
      return t('entities.inboundWebhook.state.pausedNote', 'Paused. Calls get the same answer as for an unknown address, and start nothing. Choose Resume to run it again.');
    case 'pending_acceptance':
      return t('entities.inboundWebhook.state.pendingNote', 'It answers like an unknown address until its new owner accepts it.');
    case 'active':
    case 'revoked':
      return undefined;
  }
}

function rowActions(webhook: InboundWebhook, disabled: boolean, onAction: WebhookTableProps['onAction']): ControlsDropdownItem[] {
  const item = (action: WebhookRowAction, label: string): ControlsDropdownItem => ({
    key: action,
    label,
    disabled,
    onClick: () => onAction(action, webhook),
  });
  const rotate = item('rotate', t('entities.inboundWebhook.action.rotate', 'Rotate secret'));
  const regenerate = item('regenerate', t('entities.inboundWebhook.action.regenerate', 'Regenerate secret'));
  const move = item('move', t('entities.inboundWebhook.action.move', 'Move to version'));
  const revoke = item('revoke', t('entities.inboundWebhook.action.revoke', 'Revoke'));
  switch (webhook.state) {
    case 'active':
      return [item('pause', t('entities.inboundWebhook.action.pause', 'Pause')), rotate, regenerate, move, revoke];
    case 'paused':
      return [item('resume', t('entities.inboundWebhook.action.resume', 'Resume')), rotate, regenerate, move, revoke];
    case 'suspended':
      return [item('resume', t('entities.inboundWebhook.action.resumeNew', 'Resume with a new secret')), regenerate, move, revoke];
    case 'pending_acceptance':
      return [revoke];
    case 'revoked':
      return [];
  }
}

function NameCell({ webhook }: { readonly webhook: InboundWebhook }): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', minWidth: 0 }}>
      <Typography variant="bodyMedium" sx={{ overflowWrap: 'anywhere' }}>
        {webhook.name}
      </Typography>
      {webhook.description !== undefined && webhook.description !== '' && (
        <Typography variant="bodySmall" color="role.textMuted" sx={{ overflowWrap: 'anywhere' }}>
          {webhook.description}
        </Typography>
      )}
    </Box>
  );
}

function TypeCell({ webhook }: { readonly webhook: InboundWebhook }): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column' }}>
      <Typography variant="bodyMedium">{providerLabel(webhook.provider)}</Typography>
      <Typography variant="bodySmall" color="role.textMuted">
        {authModeLabel(webhook.auth_mode)}
      </Typography>
      <Typography variant="bodySmall" color="role.textMuted">
        {t('entities.inboundWebhook.table.approvalLine', 'At an approval step: {{rule}}', { rule: approvalRuleLabel(webhook.on_approval_required) })}
      </Typography>
    </Box>
  );
}

function StateCell({ webhook }: { readonly webhook: InboundWebhook }): ReactNode {
  const note = stateNote(webhook);
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 0.5 }}>
      <StatusChip tone={stateTone(webhook.state)} label={stateLabel(webhook.state)} data-testid={`inbound-webhook-state-${webhook.id}`} />
      {note !== undefined && (
        <Typography variant="bodySmall" color="role.textMuted" data-testid={`inbound-webhook-note-${webhook.id}`}>
          {note}
        </Typography>
      )}
      {webhook.previous_secret_valid_until !== undefined && (
        <Typography variant="bodySmall" color="role.warning" data-testid={`inbound-webhook-overlap-${webhook.id}`}>
          {t('entities.inboundWebhook.table.overlap', 'The old secret works until {{when}}', { when: whenText(webhook.previous_secret_valid_until, '') })}
        </Typography>
      )}
    </Box>
  );
}

function AddressCell({ webhook }: { readonly webhook: InboundWebhook }): ReactNode {
  const address = fullAddress(webhook.address);
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 0.5, minWidth: 0 }}>
      <Typography variant="bodySmall" sx={{ wordBreak: 'break-all' }}>
        {address}
      </Typography>
      <Box>
        <BaseBtn
          variant="text"
          size="small"
          onClick={() => void handleCopy(address)}
          aria-label={t('entities.inboundWebhook.table.copyAddress', 'Copy the address of {{name}}', { name: webhook.name })}
        >
          {t('entities.inboundWebhook.table.copy', 'Copy address')}
        </BaseBtn>
      </Box>
    </Box>
  );
}

/** The six columns: the name, the sender and mode, the state, the address, the last call and the actions. */
export function WebhookTable({ webhooks, isReadOnly, busy, onAction }: WebhookTableProps): ReactNode {
  const columns = useMemo(
    (): GridTableColumn<InboundWebhook>[] => [
      { field: 'name', label: t('entities.inboundWebhook.table.name', 'Name'), width: '1.2fr', render: (row) => <NameCell webhook={row} /> },
      { field: 'type', label: t('entities.inboundWebhook.table.type', 'Sender'), width: '1.2fr', render: (row) => <TypeCell webhook={row} /> },
      { field: 'state', label: t('entities.inboundWebhook.table.state', 'State'), width: '1.6fr', render: (row) => <StateCell webhook={row} /> },
      { field: 'address', label: t('entities.inboundWebhook.table.address', 'Address'), width: '1.6fr', render: (row) => <AddressCell webhook={row} /> },
      {
        field: 'last',
        label: t('entities.inboundWebhook.table.lastCall', 'Last call'),
        width: '1fr',
        render: (row) => whenText(row.last_used_at, t('entities.inboundWebhook.table.never', 'Never')),
      },
      {
        field: 'actions',
        label: t('entities.inboundWebhook.table.actions', 'Actions'),
        width: '5rem',
        align: 'right',
        render: (row) => (
          <ControlsDropdown
            items={rowActions(row, isReadOnly || busy, onAction)}
            triggerAriaLabel={t('entities.inboundWebhook.table.actionsFor', 'Actions for {{name}}', { name: row.name })}
            disabled={isReadOnly}
          />
        ),
      },
    ],
    [isReadOnly, busy, onAction],
  );
  const { visibleColumns, gridTemplateColumns } = useResponsiveColumns({ columns });
  return (
    <GridTable isEmpty={webhooks.length === 0} emptyMessage={t('entities.inboundWebhook.table.empty', 'This version has no webhooks yet.')} data-testid="inbound-webhook-table">
      <GridTableHeader columns={visibleColumns} gridTemplateColumns={gridTemplateColumns} />
      <GridTableBody>
        {webhooks.map((webhook) => (
          <GridTableRow
            key={webhook.id}
            row={webhook}
            columns={visibleColumns}
            gridTemplateColumns={gridTemplateColumns}
            rowKey={webhook.id}
            data-testid={`inbound-webhook-row-${webhook.id}`}
          />
        ))}
      </GridTableBody>
    </GridTable>
  );
}
