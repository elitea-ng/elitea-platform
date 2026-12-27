/**
 * Console › Configuration › Authentication — the SCIM client table.
 *
 * A row never carries a secret. It shows the last four characters so an
 * operator can match a row to the value configured in the identity provider,
 * and nothing that would let the secret be reconstructed.
 *
 * Rotate and Revoke are offered on an ACTIVE client only: a revoked client is
 * kept as a record of what existed, and Delete removes it.
 */
import { useMemo } from 'react';

import AutorenewOutlinedIcon from '@mui/icons-material/AutorenewOutlined';
import Typography from '@mui/material/Typography';

import { monoFontFamily } from '@/shared/brand/typeScale';
import { t } from '@/shared/i18n';
import { DataTable, RowActions, formatDateTime, type GridTableColumn, type RowAction } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import { useIdentityTrustLocked } from './AdminIdentityTrustNotice';
import { ScimClientExpiryCell } from './AdminScimClientExpiry';
import type { AdminScimClient, ScimClientAuthMethod } from './api/adminScimClientsApi';

/** The method's operator-facing name, shared with the create dialog. */
export function scimMethodLabel(method: ScimClientAuthMethod): string {
  return method === 'client_credentials'
    ? t('pages.admin.scimClients.method.clientCredentials', 'OAuth2 client credentials')
    : t('pages.admin.scimClients.method.bearer', 'Secret token (Bearer)');
}

function createdText(client: AdminScimClient): string {
  const when = formatDateTime(client.created_at);
  const by = client.created_by_name;
  return by === undefined || by === ''
    ? when
    : t('pages.admin.scimClients.table.createdBy', '{{date}} by {{name}}', { date: when, name: by });
}

export type AdminScimClientAction = 'rotate' | 'revoke' | 'delete';

export interface AdminScimClientTableProps {
  readonly clients: readonly AdminScimClient[];
  readonly busy: boolean;
  readonly onAction: (action: AdminScimClientAction, client: AdminScimClient) => void;
}

const clientId = (client: AdminScimClient): string => client.id;

function statusLabel(client: AdminScimClient): string {
  if (client.status === 'active') return t('pages.admin.scimClients.status.active', 'Active');
  return client.status === 'expired'
    ? t('pages.admin.scimClients.status.expired', 'Expired')
    : t('pages.admin.scimClients.status.revoked', 'Revoked');
}

export function AdminScimClientTable({ clients, busy, onAction }: AdminScimClientTableProps) {
  // Rotating and deleting a SCIM client are trust actions (ADR-0059 R0.4c);
  // revoking one is a settings action.
  const trustLocked = useIdentityTrustLocked();
  const columns = useMemo<GridTableColumn<AdminScimClient>[]>(
    () => [
      { field: 'name', label: t('pages.admin.scimClients.table.name', 'Name'), width: 'minmax(8rem, 1fr)' },
      {
        field: 'method',
        label: t('pages.admin.scimClients.table.method', 'Method'),
        width: 'minmax(8rem, 1fr)',
        hideBelow: 900,
        render: (client) => scimMethodLabel(client.auth_method),
      },
      {
        field: 'client_id',
        label: t('pages.admin.scimClients.table.clientId', 'Client ID'),
        width: 'minmax(8rem, 1fr)',
        hideBelow: 1100,
        render: (client) =>
          client.auth_method === 'client_credentials' && client.client_id !== undefined ? (
            <Typography variant="bodySmall" sx={{ fontFamily: monoFontFamily }}>
              {client.client_id}
            </Typography>
          ) : null,
      },
      {
        field: 'secret',
        label: t('pages.admin.scimClients.table.secret', 'Secret ending'),
        width: '8rem',
        hideBelow: 1000,
        render: (client) => (
          <Typography variant="bodySmall" sx={{ fontFamily: monoFontFamily }}>
            {`…${client.secret_hint}`}
          </Typography>
        ),
      },
      {
        field: 'created',
        label: t('pages.admin.scimClients.table.created', 'Created'),
        width: 'minmax(10rem, 1.2fr)',
        hideBelow: 1200,
        render: createdText,
      },
      {
        field: 'last_used',
        label: t('pages.admin.scimClients.table.lastUsed', 'Last used'),
        width: '10rem',
        hideBelow: 1300,
        render: (client) => formatDateTime(client.last_used_at) || t('pages.admin.scimClients.table.never', 'Never'),
      },
      {
        field: 'expires',
        label: t('pages.admin.scimClients.table.expires', 'Expires'),
        width: '9rem',
        hideBelow: 760,
        render: (client) => <ScimClientExpiryCell expiresAt={client.expires_at} />,
      },
      {
        field: 'status',
        label: t('pages.admin.scimClients.table.status', 'Status'),
        width: '7.5rem',
        render: (client) => (
          <StatusChip
            variant="chip"
            tone={client.status === 'active' ? 'success' : 'neutral'}
            label={statusLabel(client)}
          />
        ),
      },
      {
        field: 'actions',
        label: t('pages.admin.scimClients.table.actions', 'Actions'),
        width: '8rem',
        align: 'right',
        render: (client) => {
          const actions: RowAction[] = [];
          if (client.status === 'active') {
            actions.push({
              kind: 'custom',
              label: t('pages.admin.scimClients.action.rotate', 'Rotate'),
              icon: <AutorenewOutlinedIcon fontSize="small" />,
              disabled: busy || trustLocked,
              'data-testid': `admin-scim-client-rotate-${client.id}`,
              onClick: () => onAction('rotate', client),
            });
            actions.push({
              kind: 'revoke',
              disabled: busy,
              'data-testid': `admin-scim-client-revoke-${client.id}`,
              onClick: () => onAction('revoke', client),
            });
          }
          actions.push({
            kind: 'delete',
            disabled: busy || trustLocked,
            'data-testid': `admin-scim-client-delete-${client.id}`,
            onClick: () => onAction('delete', client),
          });
          return <RowActions rowName={client.name} actions={actions} />;
        },
      },
    ],
    [busy, trustLocked, onAction],
  );
  if (clients.length === 0) return null;
  return (
    <DataTable
      label={t('pages.admin.scimClients.table.label', 'SCIM clients')}
      columns={columns}
      rows={clients}
      getRowKey={clientId}
      getRowTestId={(client) => `admin-scim-client-row-${client.id}`}
      data-testid="admin-scim-clients-table"
    />
  );
}
