/**
 * Console › Agent registry (ADR-0040 decision 1, #1497): every agent of every
 * project with its owners, risk tier and certification, filtered by tier,
 * certification state, owner and project, with CSV and JSON export for a GRC
 * tool or an auditor. Read-only: the record is edited from the agent's own
 * ⋮ › Governance dialog. Behind `configuration.governance`, like the server
 * route.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { AgentRegistryRecord } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DrawerPage } from '@/shared/ui/settings/DrawerPage';
import { ShortIds } from '@/shared/ui/IdText';
import { formatDate, type GridTableColumn } from '@/shared/ui/grid-table';

import { AdminTable } from './AdminTable';
import { useItemTabs } from './AdminItemTabs';
import { AGENT_CERTIFICATION_STATES, AGENT_RISK_TIERS, AgentRegistryFiltersBar } from './AgentRegistryFiltersBar';
import {
  EMPTY_REGISTRY_FILTERS,
  downloadRegistryCsv,
  downloadRegistryJson,
  useAdminAgentRegistry,
} from './api/adminAgentRegistryApi';
import { useAdminListUrlState, useClampOffset } from './useAdminListUrlState';

/** Rows per page when the address names no size. */
const DEFAULT_PAGE_SIZE = 100;
const FILTER_VALUES = { tier: ['', ...AGENT_RISK_TIERS], state: ['', ...AGENT_CERTIFICATION_STATES] } as const;

function when(value: string | null): string {
  return value === null ? '—' : formatDate(value);
}

function owner(id: string | null): string {
  return id === null ? '—' : String(id);
}

function registryColumns(): GridTableColumn<AgentRegistryRecord>[] {
  return [
    {
      field: 'project',
      label: t('pages.admin.agentRegistry.column.project', 'Project'),
      width: 'minmax(8rem, 1fr)',
      hideBelow: 760,
      render: (row) => <ShortIds text={row.project_id} />,
    },
    {
      field: 'agent',
      label: t('pages.admin.agentRegistry.column.agent', 'Agent'),
      width: 'minmax(10rem, 1.4fr)',
      render: (row) => (
        <>
          {row.application_name}{' '}
          <Typography variant="bodySmall" component="span" sx={{ color: 'role.textMuted' }}>
            #{row.application_id}
          </Typography>
        </>
      ),
    },
    {
      field: 'tier',
      label: t('pages.admin.agentRegistry.column.tier', 'Risk tier'),
      width: '7rem',
      render: (row) => row.risk_tier,
    },
    {
      field: 'state',
      label: t('pages.admin.agentRegistry.column.state', 'Certification'),
      width: 'minmax(7rem, 1fr)',
      render: (row) => row.certification_state,
    },
    {
      field: 'recertifyBy',
      label: t('pages.admin.agentRegistry.column.recertifyBy', 'Recertify by'),
      width: '9rem',
      hideBelow: 900,
      render: (row) => when(row.recertify_by),
    },
    {
      field: 'owners',
      label: t('pages.admin.agentRegistry.column.owners', 'Business / technical owner'),
      width: 'minmax(9rem, 1fr)',
      hideBelow: 1000,
      render: (row) => `${owner(row.business_owner_id)} / ${owner(row.technical_owner_id)}`,
    },
    {
      field: 'dataClasses',
      label: t('pages.admin.agentRegistry.column.dataClasses', 'Data classes'),
      width: 'minmax(8rem, 1fr)',
      hideBelow: 1100,
      render: (row) => (row.data_classes.length === 0 ? '—' : row.data_classes.join(', ')),
    },
  ];
}

export function AdminAgentRegistry(): ReactNode {
  const itemTabs = useItemTabs();
  const { filters, setFilters, offset, setOffset, pageSize, setPageSize } = useAdminListUrlState(
    EMPTY_REGISTRY_FILTERS,
    DEFAULT_PAGE_SIZE,
    FILTER_VALUES,
  );
  const [exportError, setExportError] = useState<string>();
  const [exporting, setExporting] = useState(false);
  const list = useAdminAgentRegistry(filters, { limit: pageSize, offset });
  const rows = list.data?.rows ?? [];
  const total = list.data?.total ?? 0;

  useClampOffset(list.data !== undefined, { offset, pageSize, shown: rows.length, total }, setOffset);
  const runExport = (download: () => Promise<unknown>): void => {
    setExportError(undefined);
    setExporting(true);
    download()
      .catch(() => setExportError(t('pages.admin.agentRegistry.exportError', 'The export could not be downloaded.')))
      .finally(() => setExporting(false));
  };

  return (
    <DrawerPage sx={{ padding: '1rem 1.5rem' }}>
      <Typography variant="headingLarge" component="h1" sx={titleSx}>
        {t('pages.admin.agentRegistry.title', 'Agent registry')}
      </Typography>
      <Typography variant="bodyMedium" color="text.secondary" sx={subtitleSx}>
        {t(
          'pages.admin.agentRegistry.subtitle',
          'Every agent across projects with its owners, risk tier and certification. Edit a record from the agent’s ⋮ › Governance.',
        )}
      </Typography>

      {itemTabs}

      {exportError !== undefined && (
        <Alert severity="error" onClose={() => setExportError(undefined)}>
          {exportError}
        </Alert>
      )}

      <AdminTable
        label={t('pages.admin.agentRegistry.tableLabel', 'Agent registry')}
        columns={registryColumns()}
        rows={rows}
        getRowKey={(row) => `${row.project_id}:${row.application_id}`}
        getRowTestId={(row) => `agent-registry-row-${row.project_id}-${row.application_id}`}
        isLoading={list.isLoading}
        isFetching={list.isFetching}
        error={
          list.isError
            ? {
                message: t('pages.admin.agentRegistry.loadError', 'Could not read the agent registry.'),
                onRetry: () => void list.refetch(),
              }
            : undefined
        }
        emptyMessage={t('pages.admin.agentRegistry.empty', 'No agent matches these filters.')}
        data-testid="agent-registry-table"
        bar={{
          filters: (
            <AgentRegistryFiltersBar
              filters={filters}
              onChange={setFilters}
              exporting={exporting}
              onExportCsv={() => runExport(() => downloadRegistryCsv(filters))}
              onExportJson={() =>
                runExport(async () => {
                  const { truncated } = await downloadRegistryJson(filters);
                  if (truncated) {
                    setExportError(
                      t(
                        'pages.admin.agentRegistry.truncated',
                        'The JSON export stopped at its row limit. Narrow the filters.',
                      ),
                    );
                  }
                })
              }
            />
          ),
        }}
        pager={{
          offset,
          pageSize,
          shown: rows.length,
          total,
          onOffset: setOffset,
          onPageSize: setPageSize,
          testId: 'agent-registry-pager',
        }}
      />
    </DrawerPage>
  );
}

const titleSx: SxProps<Theme> = { marginBottom: '0.25rem' };
const subtitleSx: SxProps<Theme> = { marginBottom: '1rem' };
