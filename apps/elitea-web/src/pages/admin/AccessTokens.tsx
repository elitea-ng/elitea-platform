/**
 * Access › Tokens (ADR-0059 decision 7; R1.3a and R3.9c, issues 2507 and
 * 2616): every personal access token that carries administration access,
 * `scoped` or `inherit`, with its owner, its scopes, when it expires, when
 * it was last used and, for an `inherit` token, the date it ends once the
 * sunset date is set. Read from `GET /admin/access/tokens`.
 *
 * NO SECRET: the route sends no token value, hint, digest or uuid, and this
 * tab shows a token by its name and id. While the sunset date is not set the
 * route sends no end date and the tab shows none: it never invents one.
 */
import { useEffect, useState, type ReactNode } from 'react';

import { keepPreviousData } from '@tanstack/react-query';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import Table from '@mui/material/Table';
import TableBody from '@mui/material/TableBody';
import TableCell from '@mui/material/TableCell';
import TableHead from '@mui/material/TableHead';
import TableRow from '@mui/material/TableRow';
import Typography from '@mui/material/Typography';

import { useListAdministrationAccessTokens } from '@/shared/api/generated/admin/admin';
import type { AdministrationAccessToken } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { AccessReadState } from './accessRead';

const PAGE_SIZE = 50;

/** The offset of the last page of `total` rows (0 when there are none). */
function lastPageOffset(total: number | undefined): number {
  return total === undefined || total === 0 ? 0 : Math.floor((total - 1) / PAGE_SIZE) * PAGE_SIZE;
}

function day(value: string | null | undefined): string {
  return value === null || value === undefined ? '' : new Date(value).toLocaleDateString();
}

function accessLabel(token: AdministrationAccessToken): string {
  return token.admin_access === 'inherit'
    ? t('pages.admin.access.tokens.inherit', 'All of the owner’s access')
    : t('pages.admin.access.tokens.scoped', 'Scoped');
}

function Scopes({ token }: { readonly token: AdministrationAccessToken }): ReactNode {
  if (token.admin_access === 'inherit') {
    return token.inherit_ends_on === undefined ? null : (
      <Typography variant="bodySmall" color="role.text" data-testid={`admin-access-token-ends-${token.id}`}>
        {t('pages.admin.access.tokens.endsOn', 'Ends on {{date}}', { date: day(token.inherit_ends_on) })}
      </Typography>
    );
  }
  return (
    <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 0.5 }}>
      {token.admin_scopes.map((scope) => (
        <Chip key={scope} size="small" variant="outlined" label={scope} />
      ))}
    </Box>
  );
}

function TokenRow({ token }: { readonly token: AdministrationAccessToken }): ReactNode {
  return (
    <TableRow data-testid={`admin-access-token-${token.id}`} data-access={token.admin_access}>
      <TableCell>
        <Typography variant="bodyMedium" component="div">
          {token.name ?? t('pages.admin.access.tokens.unnamed', 'Unnamed token')}
        </Typography>
        <Typography variant="bodySmall" component="div" color="role.text">
          {t('pages.admin.access.tokens.id', 'Token {{id}}', { id: token.id })}
        </Typography>
      </TableCell>
      <TableCell>
        <Typography variant="bodyMedium" component="div">
          {token.owner_name === '' ? token.owner_email : token.owner_name}
        </Typography>
        <Typography variant="bodySmall" component="div" color="role.text">
          {token.owner_email}
        </Typography>
        {token.owner_suspended ? (
          <Chip size="small" label={t('pages.admin.access.holders.suspended', 'Suspended')} />
        ) : null}
      </TableCell>
      <TableCell>{accessLabel(token)}</TableCell>
      <TableCell>
        <Scopes token={token} />
      </TableCell>
      <TableCell>{token.expires === null ? t('pages.admin.access.tokens.never', 'Never') : day(token.expires)}</TableCell>
      <TableCell data-testid={`admin-access-token-used-${token.id}`}>
        {token.last_used_at === null || token.last_used_at === undefined
          ? t('pages.admin.access.tokens.notUsed', 'Not seen')
          : day(token.last_used_at)}
      </TableCell>
    </TableRow>
  );
}

function TokensTable({ rows }: { readonly rows: readonly AdministrationAccessToken[] }): ReactNode {
  return (
    <Table size="small" aria-label={t('pages.admin.access.tokens.label', 'Tokens with administration access')}>
      <TableHead>
        <TableRow>
          <TableCell>{t('pages.admin.access.tokens.token', 'Token')}</TableCell>
          <TableCell>{t('pages.admin.access.tokens.owner', 'Owner')}</TableCell>
          <TableCell>{t('pages.admin.access.tokens.access', 'Administration access')}</TableCell>
          <TableCell>{t('pages.admin.access.tokens.scopes', 'Scopes')}</TableCell>
          <TableCell>{t('pages.admin.access.tokens.expires', 'Expires')}</TableCell>
          <TableCell>{t('pages.admin.access.tokens.lastUsed', 'Last used')}</TableCell>
        </TableRow>
      </TableHead>
      <TableBody>
        {rows.map((token) => (
          <TokenRow key={token.id} token={token} />
        ))}
      </TableBody>
    </Table>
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
  const lastPageStart = lastPageOffset(query.data?.total);
  const pastTheEnd = query.data !== undefined && query.data.rows.length === 0 && offset > lastPageStart;
  useEffect(() => {
    // Tokens went away while the reader was on a later page: go to the last page that exists.
    if (pastTheEnd) setOffset(lastPageStart);
  }, [pastTheEnd, lastPageStart]);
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
          'pages.admin.access.tokens.subtitle',
          'Tokens are shown by name and id only. A scoped token can do what its scopes allow; a token with all of its owner’s access can do whatever the owner can.',
        )}
      </Typography>
      <TokensTable rows={rows} />
      {total > PAGE_SIZE ? (
        <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, justifyContent: 'flex-end' }}>
          <Typography variant="bodySmall" color="role.text" data-testid="admin-access-tokens-range">
            {t('pages.admin.access.tokens.range', '{{from}}–{{to}} of {{total}}', {
              from: offset + 1,
              to: offset + rows.length,
              total,
            })}
          </Typography>
          <Button size="small" disabled={offset === 0} onClick={() => setOffset(Math.max(0, offset - PAGE_SIZE))}>
            {t('pages.admin.access.tokens.previous', 'Previous')}
          </Button>
          <Button size="small" disabled={offset + PAGE_SIZE >= total} onClick={() => setOffset(offset + PAGE_SIZE)}>
            {t('pages.admin.access.tokens.next', 'Next')}
          </Button>
        </Box>
      ) : null}
    </Box>
  );
}
