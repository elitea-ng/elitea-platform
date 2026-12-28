/**
 * The identity provider listing table.
 *
 * Its own file because the editor was over the 400-line gate, and because a
 * row's rendering — the mask, the live/not-in-use chip, the actions — is the
 * part most likely to change independently of the page's state machine.
 */
import { useMemo } from 'react';

import LinkOutlinedIcon from '@mui/icons-material/LinkOutlined';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { monoFontFamily } from '@/shared/brand/typeScale';
import { t } from '@/shared/i18n';
import { DataTable, RowActions, type GridTableColumn, type RowAction } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import { useIdentityTrustLocked } from './AdminIdentityTrustNotice';
import { useAdminWriteControl, viewOnlyReason } from './adminWriteAccess';
import type { AdminIdentityProvider } from './api/adminIdentityProvidersApi';

function protocolLabel(kind: AdminIdentityProvider['kind']): string {
  return kind === 'oidc'
    ? t('pages.admin.identityProviders.kind.oidc', 'OpenID Connect')
    : t('pages.admin.identityProviders.kind.saml', 'SAML 2.0');
}

/** The endpoint an operator identifies a provider by, whichever protocol it is. */
function providerEndpoint(provider: AdminIdentityProvider): string {
  return provider.kind === 'oidc' ? (provider.oidc?.issuer ?? '') : (provider.saml?.idp_sso_url ?? '');
}

const providerKey = (provider: AdminIdentityProvider): string => provider.key;

/** The provider table. */
export function ProviderTable({
  providers,
  onEdit,
  onRemove,
  onRebind,
}: {
  readonly providers: readonly AdminIdentityProvider[];
  readonly onEdit: (provider: AdminIdentityProvider) => void;
  readonly onRemove: (provider: AdminIdentityProvider) => void;
  /** Move accounts onto this provider's current issuer (#2624). */
  readonly onRebind: (provider: AdminIdentityProvider) => void;
}) {
  const viewOnly = useAdminWriteControl().disabled;
  // Removing a provider is a trust action (ADR-0059 R0.4c, R3.6).
  const trustLocked = useIdentityTrustLocked();
  const columns = useMemo<GridTableColumn<AdminIdentityProvider>[]>(
    () => [
      {
        field: 'name',
        label: t('pages.admin.identityProviders.column.name', 'Name'),
        width: 'minmax(9rem, 1.2fr)',
        render: (provider) => (
          <Box sx={{ display: 'flex', flexDirection: 'column', minWidth: 0 }}>
            <Typography variant="bodyMedium" sx={{ overflowWrap: 'anywhere' }}>
              {provider.display_name}
            </Typography>
            <Typography variant="bodySmall" sx={{ color: 'role.textMuted', overflowWrap: 'anywhere' }}>
              {provider.key}
            </Typography>
          </Box>
        ),
      },
      {
        field: 'protocol',
        label: t('pages.admin.identityProviders.column.protocol', 'Protocol'),
        width: '9rem',
        hideBelow: 760,
        render: (provider) => protocolLabel(provider.kind),
      },
      {
        field: 'endpoint',
        label: t('pages.admin.identityProviders.column.endpoint', 'Endpoint'),
        width: 'minmax(10rem, 1.6fr)',
        hideBelow: 640,
        render: (provider) => providerEndpoint(provider),
      },
      {
        field: 'secret',
        label: t('pages.admin.identityProviders.column.secret', 'Secret'),
        width: '9rem',
        hideBelow: 900,
        render: (provider) =>
          // The mask, exactly as the server sent it. There is no reveal
          // control because there is nothing to reveal.
          provider.secret !== undefined && provider.secret !== '' ? (
            <Typography variant="bodySmall" sx={{ fontFamily: monoFontFamily }}>
              {provider.secret}
            </Typography>
          ) : (
            t('pages.admin.identityProviders.noSecret', 'None')
          ),
      },
      {
        field: 'status',
        label: t('pages.admin.identityProviders.column.status', 'Status'),
        width: '8rem',
        render: (provider) => (
          <StatusChip
            variant="chip"
            tone={provider.enabled ? 'success' : 'neutral'}
            label={
              provider.enabled
                ? t('pages.admin.identityProviders.enabled', 'Live')
                : t('pages.admin.identityProviders.disabled', 'Not in use')
            }
          />
        ),
      },
      {
        field: 'actions',
        label: t('pages.admin.identityProviders.column.actions', 'Actions'),
        width: '8rem',
        align: 'right',
        render: (provider) => {
          const actions: RowAction[] = [
            {
              kind: 'edit',
              disabled: viewOnly,
              disabledReason: viewOnlyReason(viewOnly),
              onClick: () => onEdit(provider),
            },
            {
              kind: 'custom',
              label: t('pages.admin.identityProviders.rebind.action', 'Re-bind accounts'),
              icon: <LinkOutlinedIcon fontSize="small" />,
              disabled: viewOnly || trustLocked,
              'data-testid': `admin-identity-providers-rebind-${provider.key}`,
              onClick: () => onRebind(provider),
            },
            {
              kind: 'remove',
              disabled: viewOnly || trustLocked,
              disabledReason: viewOnlyReason(viewOnly),
              onClick: () => onRemove(provider),
            },
          ];
          return <RowActions rowName={provider.display_name} actions={actions} />;
        },
      },
    ],
    [viewOnly, trustLocked, onEdit, onRebind, onRemove],
  );
  return (
    <DataTable
      label={t('pages.admin.identityProviders.tableLabel', 'Identity providers')}
      columns={columns}
      rows={providers}
      getRowKey={providerKey}
      data-testid="admin-identity-providers-table"
    />
  );
}
