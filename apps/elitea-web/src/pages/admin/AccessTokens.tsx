/**
 * Access › Tokens (ADR-0059 decision 7; R1.3a and R3.9c, issues 2507 and
 * 2616): every personal access token that carries administration access,
 * `scoped`, with its owner, its scopes, when it expires and when it was last
 * used. Read from `GET /console/access/tokens`. The value `inherit` ended with
 * ADR-0059 R4.2: a row a stale server still sends as `inherit` holds nothing
 * and is shown as "None" with no scopes.
 *
 * NO SECRET: the route sends no token value, hint, digest or uuid, and this
 * tab shows a token by its name and id.
 */
import { useState, type ReactNode } from 'react';

import { keepPreviousData } from '@tanstack/react-query';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { useListAdministrationAccessTokens } from '@/shared/api/generated/admin/admin';
import type { AdministrationAccessToken } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { ShortIds } from '@/shared/ui/IdText';
import { DataTable, formatDate, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import { AccessReadState } from './accessRead';
import { AdminPager } from './AdminPager';
import { useClampOffset } from './useAdminListUrlState';

const PAGE_SIZE = 50;

function accessLabel(token: AdministrationAccessToken): string {
  return token.admin_access === 'scoped'
    ? t('pages.admin.access.tokens.scoped', 'Scoped')
    : t('pages.admin.access.tokens.none', 'None');
}

function Scopes({ token }: { readonly token: AdministrationAccessToken }): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 0.5 }}>
      {(token.admin_access === 'scoped' ? token.admin_scopes : []).map((scope) => (
        <StatusChip key={scope} variant="chip" tone="neutral" label={scope} />
      ))}
    </Box>
  );
}

function tokenColumns(): GridTableColumn<AdministrationAccessToken>[] {
  return [
    {
      field: 'token',
      label: t('pages.admin.access.tokens.token', 'Token'),
      width: 'minmax(10rem, 1fr)',
      render: (token) => (
        <Box sx={{ minWidth: 0 }}>
          <Typography variant="bodyMedium" component="div">
            {token.name ?? t('pages.admin.access.tokens.unnamed', 'Unnamed token')}
          </Typography>
          <Typography variant="bodySmall" component="div" sx={{ color: 'role.textMuted' }}>
            <ShortIds text={t('pages.admin.access.tokens.id', 'Token {{id}}', { id: token.id })} />
          </Typography>
        </Box>
      ),
    },
    {
      field: 'owner',
      label: t('pages.admin.access.tokens.owner', 'Owner'),
      width: 'minmax(10rem, 1fr)',
      render: (token) => (
        <Box sx={{ display: 'flex', flexDirection: 'column', alignItems: 'flex-start', minWidth: 0, gap: 0.5 }}>
          <Typography variant="bodyMedium" component="div">
            {token.owner_name === '' ? token.owner_email : token.owner_name}
          </Typography>
          <Typography variant="bodySmall" component="div" sx={{ color: 'role.textMuted' }}>
            {token.owner_email}
          </Typography>
          {token.owner_suspended ? (
            <StatusChip variant="chip" tone="warning" label={t('pages.admin.access.holders.suspended', 'Suspended')} />
          ) : null}
        </Box>
      ),
    },
    {
      field: 'access',
      label: t('pages.admin.access.tokens.access', 'Administration access'),
      width: '9rem',
      hideBelow: 900,
      render: accessLabel,
    },
    {
      field: 'scopes',
      label: t('pages.admin.access.tokens.scopes', 'Scopes'),
      width: 'minmax(10rem, 1.4fr)',
      hideBelow: 760,
      render: (token) => <Scopes token={token} />,
    },
    {
      field: 'expires',
      label: t('pages.admin.access.tokens.expires', 'Expires'),
      width: '9rem',
      hideBelow: 1000,
      render: (token) =>
        token.expires === null ? t('pages.admin.access.tokens.never', 'Never') : formatDate(token.expires),
    },
    {
      field: 'last_used',
      label: t('pages.admin.access.tokens.lastUsed', 'Last used'),
      width: '9rem',
      render: (token) => (
        <span data-testid={`admin-access-token-used-${token.id}`}>
          {token.last_used_at === null || token.last_used_at === undefined
            ? t('pages.admin.access.tokens.notUsed', 'Not seen')
            : formatDate(token.last_used_at)}
        </span>
      ),
    },
  ];
}

const tokenKey = (token: AdministrationAccessToken): string => token.id;

function TokensTable({ rows }: { readonly rows: readonly AdministrationAccessToken[] }): ReactNode {
  return (
    <DataTable
      label={t('pages.admin.access.tokens.label', 'Tokens with administration access')}
      columns={tokenColumns()}
      rows={rows}
      getRowKey={tokenKey}
      getRowTestId={(token) => `admin-access-token-${token.id}`}
      getRowData={(token) => ({ 'data-access': token.admin_access })}
      data-testid="admin-access-tokens-table"
    />
  );
}

export function AccessTokens(): ReactNode {
  const [offset, setOffset] = useState(0);
  const query = useListAdministrationAccessTokens(
    { limit: PAGE_SIZE, offset },
    {
      query: {
        // Keep the current page on screen while the next one loads.
        placeholderData: keepPreviousData,
        select: (response) => (response.status === 200 ? response.data : undefined),
      },
    },
  );
  useClampOffset(
    query.data !== undefined,
    { offset, pageSize: PAGE_SIZE, shown: query.data?.rows.length ?? 0, total: query.data?.total ?? 0 },
    setOffset,
  );
  if (query.data === undefined) {
    return <AccessReadState tab="tokens" pending={query.isPending} error={query.error} />;
  }
  const { rows, total } = query.data;
  if (total === 0) {
    return (
      <Typography variant="bodyMedium" color="role.text" data-testid="admin-access-tokens-empty">
        {t('pages.admin.access.tokens.empty', 'No personal access token carries administration access.')}
      </Typography>
    );
  }
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
      <Typography variant="bodySmall" color="role.text">
        {t(
          'pages.admin.access.tokens.subtitleScoped',
          'Tokens are shown by name and id only. A scoped token can do what its scopes allow, and nothing more.',
        )}
      </Typography>
      <TokensTable rows={rows} />
      <AdminPager
        offset={offset}
        pageSize={PAGE_SIZE}
        shown={rows.length}
        total={total}
        onOffset={setOffset}
        testId="admin-access-tokens-pager"
      />
    </Box>
  );
}
