/**
 * The hosts the platform's outbound HTTP reached and refused (ADR-0044
 * decision 2, #1490), shown under the Worker Egress section of the
 * Configuration page. An operator reads it before switching `mode` to
 * `allowlist`: "Copy as allowlist" puts one entry per reached host on the
 * clipboard, ready to paste into the section's allowlist field. Only the
 * worker's own hosts are listed: sandbox runs reach the egress proxy, which
 * has its own per-project allowlists, and copying them here would widen the
 * worker's list.
 */
import { useEffect, useState } from 'react';
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import MenuItem from '@mui/material/MenuItem';
import Select from '@mui/material/Select';
import Typography from '@mui/material/Typography';
import { handleCopy } from '@/shared/lib/clipboard';
import { t } from '@/shared/i18n';
import { ShortIds } from '@/shared/ui/IdText';
import { DataTable, formatDateTime, type DataTableError, type GridTableColumn } from '@/shared/ui/grid-table';
import { allowlistFromReached, useWorkerEgressHosts } from './api/adminWorkerEgressApi';
import type { AgentId } from '@elitea/client-core/ids';

const WINDOWS = [7, 30, 90] as const;

/** How long the button says "Copied" after a copy. */
const COPIED_MS = 2000;

function agentLabel(agentId: AgentId | null): string {
  return agentId === null ? t('pages.admin.workerEgress.noAgent', 'No agent') : String(agentId);
}

type Hosts = ReturnType<typeof useWorkerEgressHosts>['data'];

export function WorkerEgressHostsPanel() {
  const [days, setDays] = useState<number>(30);
  const hosts = useWorkerEgressHosts(days);
  const truncated = hosts.data?.reached_truncated === true || hosts.data?.refused_truncated === true;

  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: '0.75rem' }} data-testid="worker-egress-hosts">
      <Typography variant="headingSmall" component="h2">
        {t('pages.admin.workerEgress.title', 'Hosts reached')}
      </Typography>
      <Typography variant="bodySmall" color="text.secondary">
        {t(
          'pages.admin.workerEgress.description',
          'Public hosts that agent tools reached from the worker, and the hosts the allowlist refused. Sandbox runs go through the egress proxy and are not listed. Review this before switching to allowlist mode, so the list holds what your agents already use.',
        )}
      </Typography>
      <Toolbar days={days} onDays={setDays} data={hosts.data} />
      {truncated && (
        <Alert severity="info">
          {t(
            'pages.admin.workerEgress.truncated',
            'Only the most used hosts are shown. Narrow the time window to see the rest.',
          )}
        </Alert>
      )}
      <ReachedTable
        data={hosts.data}
        loading={hosts.isLoading}
        fetching={hosts.isFetching}
        error={
          hosts.isError
            ? {
                message: t('pages.admin.workerEgress.loadError', 'Could not read the reached hosts.'),
                onRetry: () => void hosts.refetch(),
              }
            : undefined
        }
      />
      <RefusedTable data={hosts.data} />
    </Box>
  );
}

function Toolbar({
  days,
  onDays,
  data,
}: {
  readonly days: number;
  readonly onDays: (days: number) => void;
  readonly data: Hosts;
}) {
  // "Copied" belongs to the list that was copied: another window, or a
  // refetch that changed the list, shows the button again, as does the timeout.
  const [copiedFrom, setCopiedFrom] = useState<Hosts>(undefined);
  const copied = copiedFrom !== undefined && copiedFrom === data;
  useEffect(() => {
    if (copiedFrom === undefined) return undefined;
    const timer = setTimeout(() => setCopiedFrom(undefined), COPIED_MS);
    return () => clearTimeout(timer);
  }, [copiedFrom]);
  const reached = data?.reached ?? [];
  return (
    <Box sx={{ display: 'flex', gap: '0.5rem', alignItems: 'center' }}>
      <Select
        size="small"
        value={days}
        onChange={(event) => onDays(Number(event.target.value))}
        inputProps={{ 'aria-label': t('pages.admin.workerEgress.window', 'Time window') }}
      >
        {WINDOWS.map((window) => (
          <MenuItem key={window} value={window}>
            {t('pages.admin.workerEgress.days', 'Last {{days}} days', { days: window })}
          </MenuItem>
        ))}
      </Select>
      <Button
        size="small"
        variant="secondary"
        disabled={reached.length === 0}
        onClick={() => {
          void handleCopy(allowlistFromReached(reached).join('\n')).then(() => setCopiedFrom(data));
        }}
        sx={{ textTransform: 'none' }}
      >
        {copied
          ? t('pages.admin.workerEgress.copied', 'Copied')
          : t('pages.admin.workerEgress.copy', 'Copy as allowlist')}
      </Button>
    </Box>
  );
}

type Reached = NonNullable<Hosts>['reached'][number];
type Refused = NonNullable<Hosts>['refused'][number];

function hostColumns<Row extends Reached | Refused>(
  hostLabel: string,
  extra: readonly GridTableColumn<Row>[],
  last: GridTableColumn<Row>,
): GridTableColumn<Row>[] {
  return [
    { field: 'host', label: hostLabel, width: 'minmax(10rem, 1.4fr)', render: (row) => row.host },
    {
      field: 'port',
      label: t('pages.admin.workerEgress.column.port', 'Port'),
      width: '5rem',
      align: 'right',
      render: (row) => String(row.port),
    },
    ...extra,
    {
      field: 'project',
      label: t('pages.admin.workerEgress.column.project', 'Project'),
      width: 'minmax(8rem, 1fr)',
      hideBelow: 760,
      render: (row) => <ShortIds text={row.project_id} />,
    },
    {
      field: 'agent',
      label: t('pages.admin.workerEgress.column.agent', 'Agent'),
      width: 'minmax(8rem, 1fr)',
      hideBelow: 900,
      render: (row) => agentLabel(row.agent_id),
    },
    last,
    {
      field: 'lastSeen',
      label: t('pages.admin.workerEgress.column.lastSeen', 'Last seen'),
      width: '11rem',
      render: (row) => <span data-testid="worker-egress-time">{formatDateTime(row.last_seen)}</span>,
    },
  ];
}

function ReachedTable({
  data,
  loading,
  fetching,
  error,
}: {
  readonly data: Hosts;
  readonly loading: boolean;
  readonly fetching: boolean;
  readonly error: DataTableError | undefined;
}) {
  const columns = hostColumns<Reached>(t('pages.admin.workerEgress.column.host', 'Host'), [], {
    field: 'runs',
    label: t('pages.admin.workerEgress.column.runs', 'Runs'),
    width: '5rem',
    align: 'right',
    render: (row) => String(row.executions),
  });
  return (
    <DataTable
      label={t('pages.admin.workerEgress.reached', 'Reached hosts')}
      columns={columns}
      rows={data?.reached ?? []}
      getRowKey={(row) => `${row.project_id}-${row.agent_id ?? 'none'}-${row.host}-${row.port}`}
      isLoading={loading}
      isFetching={fetching}
      error={error}
      emptyMessage={t('pages.admin.workerEgress.emptyReached', 'No public host was reached in this window.')}
      data-testid="worker-egress-reached"
    />
  );
}

function RefusedTable({ data }: { readonly data: Hosts }) {
  const refused = data?.refused ?? [];
  if (refused.length === 0) return null;
  const columns = hostColumns<Refused>(
    t('pages.admin.workerEgress.column.refusedHost', 'Refused host'),
    [
      {
        field: 'reason',
        label: t('pages.admin.workerEgress.column.reason', 'Reason'),
        width: 'minmax(8rem, 1fr)',
        render: (row) => row.reason,
      },
    ],
    {
      field: 'count',
      label: t('pages.admin.workerEgress.column.count', 'Refusals'),
      width: '6rem',
      align: 'right',
      render: (row) => String(row.count),
    },
  );
  return (
    <DataTable
      label={t('pages.admin.workerEgress.refused', 'Refused hosts')}
      columns={columns}
      rows={refused}
      getRowKey={(row) => `${row.project_id}-${row.agent_id ?? 'none'}-${row.host}-${row.port}-${row.reason}`}
      data-testid="worker-egress-refused"
    />
  );
}
