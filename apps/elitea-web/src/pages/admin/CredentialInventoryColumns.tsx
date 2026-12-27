/**
 * The columns of the credential inventory table (issue 4789): Revoke is the
 * row's action where the server says the credential can be revoked.
 */
import { type ReactNode } from 'react';

import Typography from '@mui/material/Typography';

import type { CredentialInventoryCredential, CredentialKind } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { RowActions, formatDate, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import type { AgentId, ProjectId } from '@elitea/client-core/ids';

export function credentialKindLabel(kind: CredentialKind): string {
  switch (kind) {
    case 'pat':
      return t('pages.admin.credentialInventory.kind.pat', 'Personal access token');
    case 'toolkit_secret':
      return t('pages.admin.credentialInventory.kind.toolkitSecret', 'Toolkit secret');
    case 'mcp_oauth_token':
      return t('pages.admin.credentialInventory.kind.mcpOauthToken', 'MCP OAuth token');
    case 'provider_oauth_grant':
      return t('pages.admin.credentialInventory.kind.providerOauthGrant', 'Provider OAuth grant');
    case 'credential_reference':
      return t('pages.admin.credentialInventory.kind.credentialReference', 'Credential reference');
    case 'credential_grant':
      return t('pages.admin.credentialInventory.kind.credentialGrant', 'Credential use grant');
  }
}

function when(value: string | null | undefined): string {
  return value === null || value === undefined ? '—' : formatDate(value);
}

/** The owning agent in the main app; the `/:projectId/` prefix switches to its project first (ROUTE-070). */
function agentHref(projectId: ProjectId, applicationId: AgentId): string {
  return `/${projectId}/agents/all/${applicationId}`;
}

function AgentLinks({ row }: { readonly row: CredentialInventoryCredential }): ReactNode {
  if (row.agents.length === 0) return '—';
  return row.agents.map((agent, index) => (
    <span key={`${agent.project_id}:${agent.application_id}`}>
      {index > 0 && ', '}
      <a href={agentHref(agent.project_id, agent.application_id)}>{agent.name}</a>
    </span>
  ));
}

export function inventoryColumns(
  viewOnly: boolean,
  onRevoke: (row: CredentialInventoryCredential) => void,
): GridTableColumn<CredentialInventoryCredential>[] {
  return [
    {
      field: 'kind',
      label: t('pages.admin.credentialInventory.column.kind', 'Kind'),
      width: 'minmax(9rem, 1fr)',
      render: (row) => credentialKindLabel(row.kind),
    },
    {
      field: 'name',
      label: t('pages.admin.credentialInventory.column.name', 'Credential'),
      width: 'minmax(10rem, 1.4fr)',
      render: (row) => (
        <div>
          {row.name}
          {row.stale && (
            <span data-testid="credential-inventory-stale" style={{ marginInlineStart: '0.5rem' }}>
              <StatusChip variant="chip" tone="warning" label={t('pages.admin.credentialInventory.stale', 'Stale')} />
            </span>
          )}
          {row.state !== '' && row.state !== 'active' && (
            <Typography variant="bodySmall" component="div" sx={{ color: 'role.textMuted' }}>
              {row.state}
            </Typography>
          )}
        </div>
      ),
    },
    {
      field: 'owner',
      label: t('pages.admin.credentialInventory.column.owner', 'Owner'),
      width: '7rem',
      hideBelow: 900,
      render: (row) => String(row.owner_id ?? '—'),
    },
    {
      field: 'project',
      label: t('pages.admin.credentialInventory.column.project', 'Project'),
      width: '7rem',
      hideBelow: 1000,
      render: (row) => String(row.project_id ?? '—'),
    },
    {
      field: 'scope',
      label: t('pages.admin.credentialInventory.column.scope', 'Scope'),
      width: 'minmax(6rem, 1fr)',
      hideBelow: 1100,
      render: (row) => (row.scope === '' ? '—' : row.scope),
    },
    {
      field: 'created',
      label: t('pages.admin.credentialInventory.column.created', 'Created'),
      width: '8rem',
      hideBelow: 1200,
      render: (row) => when(row.created_at),
    },
    {
      field: 'expires',
      label: t('pages.admin.credentialInventory.column.expires', 'Expires'),
      width: '8rem',
      hideBelow: 1200,
      render: (row) => when(row.expires_at),
    },
    {
      field: 'lastUsed',
      label: t('pages.admin.credentialInventory.column.lastUsed', 'Last used'),
      width: '8rem',
      hideBelow: 760,
      render: (row) => when(row.last_used_at),
    },
    {
      field: 'agents',
      label: t('pages.admin.credentialInventory.column.agents', 'Agents'),
      width: 'minmax(8rem, 1fr)',
      hideBelow: 640,
      render: (row) => <AgentLinks row={row} />,
    },
    {
      field: 'actions',
      label: t('pages.admin.credentialInventory.column.actions', 'Actions'),
      width: '7rem',
      align: 'right',
      render: (row) =>
        row.revocable ? (
          <RowActions
            rowName={row.name}
            actions={[
              {
                kind: 'revoke',
                disabled: viewOnly,
                onClick: () => onRevoke(row),
                'data-testid': `credential-inventory-revoke-${row.kind}-${row.credential_id}`,
              },
            ]}
          />
        ) : (
          t('pages.admin.credentialInventory.flagOnly', 'Flag only')
        ),
    },
  ];
}
