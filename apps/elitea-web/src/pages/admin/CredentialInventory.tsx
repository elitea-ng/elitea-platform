/**
 * Console › Credential inventory (ADR-0044 decision 5, #1501): every credential
 * an agent can use — personal access tokens, toolkit secrets, MCP OAuth
 * tokens, provider OAuth grants, ADR-0039 credential references and use
 * grants — with owner, project, scope, dates, last use, the agents that use
 * it and the stale flag of the Credential Review policy. Never a secret
 * value. Revoke is offered for the two kinds the platform issues (personal
 * access tokens and use grants) and is audited; the others are issued
 * elsewhere and are flagged only. Behind `credentials.inventory.read`, like
 * the server route; Revoke needs `credentials.inventory.manage`.
 */
import { useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { CredentialInventoryCredential, CredentialKind } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DrawerPage } from '@/shared/ui/settings/DrawerPage';

import { EMPTY_INVENTORY_FILTERS, useCredentialInventory, type InventoryFilters } from './api/adminCredentialReviewApi';
import { useItemTabs } from './AdminItemTabs';
import { AdminTable } from './AdminTable';
import { credentialKindLabel, inventoryColumns } from './CredentialInventoryColumns';
import { AdminViewOnlyNotice, AdminWritable } from './AdminWritable';
import { ADMIN_ITEM } from './adminItemIds';
import { useAdminWriteControl } from './adminWriteAccess';
import { CredentialRevokeDialog } from './CredentialRevokeDialog';
import { useAdminListUrlState, useClampOffset } from './useAdminListUrlState';

/** Rows per page when the address names no size. */
const DEFAULT_PAGE_SIZE = 100;

const KINDS: readonly CredentialKind[] = [
  'pat',
  'toolkit_secret',
  'mcp_oauth_token',
  'provider_oauth_grant',
  'credential_reference',
  'credential_grant',
];

const FILTER_VALUES = { kind: ['', ...KINDS], stale: ['any', 'stale', 'fresh'] } as const;

export function AdminCredentialInventory(): ReactNode {
  return (
    <AdminWritable itemId={ADMIN_ITEM.credentialInventory}>
      <CredentialInventoryPage />
    </AdminWritable>
  );
}

function CredentialInventoryPage(): ReactNode {
  const itemTabs = useItemTabs();
  const { filters, setFilter, offset, setOffset, pageSize, setPageSize } = useAdminListUrlState(
    EMPTY_INVENTORY_FILTERS,
    DEFAULT_PAGE_SIZE,
    FILTER_VALUES,
  );
  const [revoking, setRevoking] = useState<CredentialInventoryCredential>();
  const viewOnly = useAdminWriteControl().disabled;
  const list = useCredentialInventory(filters, { limit: pageSize, offset });
  const rows = list.data?.rows ?? [];
  const total = list.data?.total ?? 0;

  useClampOffset(list.data !== undefined, { offset, pageSize, shown: rows.length, total }, setOffset);

  return (
    <DrawerPage sx={{ padding: '1rem 1.5rem' }}>
      <Typography variant="headingLarge" component="h1" sx={titleSx}>
        {t('pages.admin.credentialInventory.title', 'Credential inventory')}
      </Typography>
      <Typography variant="bodyMedium" color="text.secondary" sx={subtitleSx}>
        {list.data === undefined
          ? t(
              'pages.admin.credentialInventory.subtitleLoading',
              'Every credential an agent can use, with its owner, last use and the agents that use it.',
            )
          : t(
              'pages.admin.credentialInventory.subtitle',
              'Every credential an agent can use, with its owner, last use and the agents that use it. Stale: unused for {{days}} days (policy: {{action}}).',
              {
                days: list.data.stale_after_days,
                action: list.data.stale_action,
              },
            )}
      </Typography>

      <AdminViewOnlyNotice />

      {itemTabs}

      <AdminTable
        label={t('pages.admin.credentialInventory.tableLabel', 'Credential inventory')}
        columns={inventoryColumns(viewOnly, setRevoking)}
        rows={rows}
        getRowKey={(row) => `${row.kind}:${row.credential_id}`}
        getRowTestId={(row) => `credential-inventory-row-${row.kind}-${row.credential_id}`}
        isLoading={list.isLoading}
        isFetching={list.isFetching}
        error={
          list.isError
            ? {
                message: t('pages.admin.credentialInventory.loadError', 'Could not read the credential inventory.'),
                onRetry: () => void list.refetch(),
              }
            : undefined
        }
        emptyMessage={t('pages.admin.credentialInventory.empty', 'No credential matches these filters.')}
        data-testid="credential-inventory-table"
        bar={{
          filters: (
            <Box sx={toolbarSx} data-testid="credential-inventory-filters">
              <TextField
                select
                size="small"
                label={t('pages.admin.credentialInventory.filter.kind', 'Kind')}
                value={filters.kind}
                onChange={(event) => setFilter('kind', event.target.value as CredentialKind | '')}
                sx={selectSx}
                slotProps={{
                  htmlInput: { 'data-testid': 'credential-inventory-filter-kind' },
                }}
              >
                <MenuItem value="">{t('pages.admin.credentialInventory.any', 'Any')}</MenuItem>
                {KINDS.map((kind) => (
                  <MenuItem key={kind} value={kind}>
                    {credentialKindLabel(kind)}
                  </MenuItem>
                ))}
              </TextField>
              <TextField
                size="small"
                label={t('pages.admin.credentialInventory.filter.project', 'Project id')}
                value={filters.projectId}
                onChange={(event) => setFilter('projectId', event.target.value)}
                slotProps={{
                  htmlInput: {
                    inputMode: 'text',
                    'data-testid': 'credential-inventory-filter-project',
                  },
                }}
                sx={idSx}
              />
              <TextField
                select
                size="small"
                label={t('pages.admin.credentialInventory.filter.stale', 'Stale')}
                value={filters.stale}
                onChange={(event) => setFilter('stale', event.target.value as InventoryFilters['stale'])}
                sx={selectSx}
                slotProps={{
                  htmlInput: { 'data-testid': 'credential-inventory-filter-stale' },
                }}
              >
                <MenuItem value="any">{t('pages.admin.credentialInventory.any', 'Any')}</MenuItem>
                <MenuItem value="stale">{t('pages.admin.credentialInventory.staleOnly', 'Stale only')}</MenuItem>
                <MenuItem value="fresh">{t('pages.admin.credentialInventory.freshOnly', 'In use')}</MenuItem>
              </TextField>
            </Box>
          ),
        }}
        pager={{
          offset,
          pageSize,
          shown: rows.length,
          total,
          onOffset: setOffset,
          onPageSize: setPageSize,
          testId: 'credential-inventory-pager',
        }}
      />
      <CredentialRevokeDialog row={revoking} onClose={() => setRevoking(undefined)} />
    </DrawerPage>
  );
}

const titleSx: SxProps<Theme> = { marginBottom: '0.25rem' };
const subtitleSx: SxProps<Theme> = { marginBottom: '1rem' };
const toolbarSx: SxProps<Theme> = {
  display: 'flex',
  flexWrap: 'wrap',
  gap: '0.75rem',
};
const selectSx: SxProps<Theme> = { minWidth: '12rem' };
const idSx: SxProps<Theme> = { width: '9rem' };
