/**
 * Security > Break-glass > the reserved account and its sealed credentials
 * (ADR-0059 decision 5, "The reserved break-glass account"; R2.17 and R3.9c,
 * issues 2610 and 2616; moved here from a tab of Access by issue 4200).
 *
 * The one place the console shows the reserved account
 * `break-glass@centry.user`, which the Users page hides. Its only source is
 * the sealed credential list, `GET /console/access/sealed_credentials`: the
 * account is the bound user of an unbound credential, and the first unbound
 * credential creates it. That route is for a holder of
 * `access.breakglass.manage`, so the page mounts this section for that
 * holder only (owner decision on issue 2616).
 *
 * Metadata only: the route carries no selector, verifier or digest, and
 * this section shows none. Every read is recorded as a security audit event,
 * so the list is read once each time the section mounts (no refetch on focus
 * or reconnect, no cached copy on a later opening) and never polled.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Paper from '@mui/material/Paper';
import Typography from '@mui/material/Typography';

import { useListSealedCredentials } from '@/shared/api/generated/admin/admin';
import type { SealedCredential, SealedCredentialBoundUser } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DataTable, formatDate, type GridTableColumn } from '@/shared/ui/grid-table';

import { AccessReadState } from './accessRead';

function day(value: string | null): string {
  return value === null ? '' : formatDate(value);
}

function stateLabel(state: string): string {
  switch (state) {
    case 'active':
      return t('pages.admin.access.breakGlass.state.active', 'Ready to use');
    case 'used':
      return t('pages.admin.access.breakGlass.state.used', 'Used');
    case 'revoked':
      return t('pages.admin.access.breakGlass.state.revoked', 'Revoked');
    case 'expired':
      return t('pages.admin.access.breakGlass.state.expired', 'Expired');
    default:
      return state;
  }
}

/** The elevation level a credential starts, by the server's level name (not a role check). */
const LEVEL_LABELS: Readonly<Record<string, () => string>> = {
  super_admin: () => t('pages.admin.access.breakGlass.level.superAdmin', 'Global administrator'),
  admin: () => t('pages.admin.access.breakGlass.level.admin', 'Platform administrator'),
};

function levelLabel(level: string): string {
  return LEVEL_LABELS[level]?.() ?? level;
}

/** The reserved account: the bound user of an unbound credential, if one exists. */
export function reservedAccountOf(rows: readonly SealedCredential[]): SealedCredentialBoundUser | undefined {
  return rows.find((row) => row.unbound)?.bound_user;
}

function ReservedAccount({ account }: { readonly account: SealedCredentialBoundUser | undefined }): ReactNode {
  if (account === undefined) {
    return (
      <Typography variant="bodyMedium" color="role.text" data-testid="admin-access-break-glass-no-account">
        {t(
          'pages.admin.access.breakGlass.noAccount',
          'The reserved break-glass account does not exist yet. The first unbound sealed credential an operator issues creates it.',
        )}
      </Typography>
    );
  }
  return (
    <Paper variant="outlined" sx={{ padding: 2 }} data-testid="admin-access-break-glass-account">
      <Typography variant="headingSmall" component="h3">
        {account.name === '' ? account.email : account.name}
      </Typography>
      <Typography variant="bodySmall" component="div" color="role.text">
        {account.email}
      </Typography>
      <Typography variant="bodySmall" component="p" sx={{ marginTop: 1 }}>
        {t(
          'pages.admin.access.breakGlass.accountRules',
          'Reserved for emergencies. It holds no role, cannot create a token, belongs to no project and signs in only with an unbound sealed credential. It is read-only here.',
        )}
      </Typography>
    </Paper>
  );
}

function boundTo(row: SealedCredential): string {
  if (row.unbound) return t('pages.admin.access.breakGlass.reserved', 'Reserved account');
  return row.bound_user.email === ''
    ? t('pages.admin.access.breakGlass.deleted', 'Deleted account')
    : row.bound_user.email;
}

function credentialColumns(): GridTableColumn<SealedCredential>[] {
  return [
    {
      field: 'label',
      label: t('pages.admin.access.breakGlass.label', 'Label'),
      width: 'minmax(8rem, 1fr)',
      render: (row) => (row.label === '' ? t('pages.admin.access.breakGlass.noLabel', 'No label') : row.label),
    },
    {
      field: 'level',
      label: t('pages.admin.access.breakGlass.column.level', 'Level'),
      width: '7rem',
      render: (row) => levelLabel(row.level),
    },
    {
      field: 'boundTo',
      label: t('pages.admin.access.breakGlass.boundTo', 'Signs in as'),
      width: 'minmax(9rem, 1fr)',
      hideBelow: 760,
      render: boundTo,
    },
    {
      field: 'state',
      label: t('pages.admin.access.breakGlass.column.state', 'State'),
      width: '7rem',
      render: (row) => stateLabel(row.state),
    },
    {
      field: 'form',
      label: t('pages.admin.access.breakGlass.form', 'Form'),
      width: '8rem',
      hideBelow: 900,
      render: (row) =>
        row.split
          ? t('pages.admin.access.breakGlass.split', 'Two halves')
          : t('pages.admin.access.breakGlass.whole', 'One piece'),
    },
    {
      field: 'issued',
      label: t('pages.admin.access.breakGlass.issued', 'Issued'),
      width: '8rem',
      hideBelow: 640,
      render: (row) => day(row.issued_at),
    },
    {
      field: 'expires',
      label: t('pages.admin.access.breakGlass.expires', 'Expires'),
      width: '8rem',
      render: (row) => day(row.expires_at),
    },
    {
      field: 'ended',
      label: t('pages.admin.access.breakGlass.ended', 'Used or revoked'),
      width: '9rem',
      hideBelow: 1000,
      render: (row) => day(row.used_at ?? row.revoked_at),
    },
  ];
}

function Credentials({ rows }: { readonly rows: readonly SealedCredential[] }): ReactNode {
  return (
    <DataTable
      label={t('pages.admin.access.breakGlass.credentials', 'Sealed credentials')}
      columns={credentialColumns()}
      rows={rows}
      getRowKey={(row) => String(row.id)}
      getRowTestId={(row) => `admin-access-sealed-${row.id}`}
      getRowData={(row) => ({ 'data-state': row.state })}
      emptyMessage={t('pages.admin.access.breakGlass.noCredentials', 'No sealed credential has been issued.')}
      data-testid="admin-access-sealed-table"
    />
  );
}

export function BreakGlassSealedCredentials(): ReactNode {
  const query = useListSealedCredentials({
    query: {
      // Each read is an audit event: one read per opening of the tab, never a
      // refetch behind the reader's back, and no cached list shown on a later
      // opening (gcTime 0 drops it when the tab closes, so reopening reads
      // and records again).
      staleTime: Number.POSITIVE_INFINITY,
      gcTime: 0,
      refetchOnWindowFocus: false,
      refetchOnReconnect: false,
      select: (response) => (response.status === 200 ? response.data.rows : undefined),
    },
  });
  if (query.data === undefined) {
    return <AccessReadState tab="break-glass" pending={query.isPending} error={query.error} />;
  }
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }}>
      <ReservedAccount account={reservedAccountOf(query.data)} />
      <Typography variant="headingSmall" component="h3">
        {t('pages.admin.access.breakGlass.credentials', 'Sealed credentials')}
      </Typography>
      <Typography variant="bodySmall" color="role.text">
        {t(
          'pages.admin.access.breakGlass.credentialsNote',
          'Metadata only: no part of a credential is ever shown. Operators issue and revoke credentials with the elitea-main break-glass command. Each view of this list is recorded in the security audit.',
        )}
      </Typography>
      <Credentials rows={query.data} />
    </Box>
  );
}
