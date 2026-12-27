/**
 * The columns of the connector requests table (issue 4789): Approve and Reject
 * are the row's actions, shown while a request waits for a decision.
 */
import CheckOutlinedIcon from '@mui/icons-material/CheckOutlined';
import CloseOutlinedIcon from '@mui/icons-material/CloseOutlined';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { ConnectorRequest } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { RowActions, type GridTableColumn } from '@/shared/ui/grid-table';
import { ShortIds } from '@/shared/ui/IdText';
import { StatusChip } from '@/shared/ui/status-chip';
import { connectorStateLabel } from './connectorRequestLabels';

function requester(row: ConnectorRequest): string {
  const who = row.requester_name ?? row.requester_email ?? `#${row.requested_by ?? row.created_by ?? ''}`;
  return row.origin === 'inventory'
    ? t('pages.admin.connectorRequests.inventoryOrigin', 'Connectors in use (created by {{who}})', { who })
    : who;
}

function scope(row: ConnectorRequest): string {
  return row.platform_wide
    ? t('pages.admin.connectorRequests.platformWide', 'Every project')
    : row.project_ids.join(', ');
}

const wrapSx = { overflowWrap: 'anywhere' } as const;

export function requestColumns(
  viewOnly: boolean,
  onDecide: (row: ConnectorRequest, approve: boolean) => void,
): GridTableColumn<ConnectorRequest>[] {
  return [
    {
      field: 'connector',
      label: t('pages.admin.connectorRequests.column.connector', 'Connector'),
      width: 'minmax(12rem, 1.6fr)',
      render: (row) => (
        <div>
          <Typography variant="bodyMedium" component="div" sx={wrapSx}>
            {row.target}
          </Typography>
          <Typography variant="bodySmall" component="div" sx={{ color: 'role.textMuted' }}>
            {row.target_kind} #{row.id}
          </Typography>
          {row.justification !== '' && (
            <Typography variant="bodySmall" component="div" sx={{ color: 'role.textMuted', ...wrapSx }}>
              {row.justification}
            </Typography>
          )}
        </div>
      ),
    },
    {
      field: 'requester',
      label: t('pages.admin.connectorRequests.column.requester', 'Requester'),
      width: 'minmax(9rem, 1fr)',
      hideBelow: 760,
      render: (row) => <ShortIds text={requester(row)} />,
    },
    {
      field: 'projects',
      label: t('pages.admin.connectorRequests.column.projects', 'Projects'),
      width: 'minmax(8rem, 1fr)',
      hideBelow: 900,
      render: scope,
    },
    {
      field: 'tools',
      label: t('pages.admin.connectorRequests.column.tools', 'Tools'),
      width: 'minmax(10rem, 1.2fr)',
      hideBelow: 1000,
      render: (row) => (
        <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 0.5 }}>
          {row.tools.map((tool) => (
            <StatusChip key={tool.name} variant="chip" tone="neutral" label={`${tool.name} · ${tool.category}`} />
          ))}
        </Box>
      ),
    },
    {
      field: 'egress',
      label: t('pages.admin.connectorRequests.column.egress', 'Egress hosts'),
      width: 'minmax(9rem, 1fr)',
      hideBelow: 1100,
      render: (row) => (row.egress_hosts.length === 0 ? '—' : row.egress_hosts.join(', ')),
    },
    {
      field: 'dataClasses',
      label: t('pages.admin.connectorRequests.column.dataClasses', 'Data classes'),
      width: 'minmax(8rem, 1fr)',
      hideBelow: 1200,
      render: (row) => (row.data_classes.length === 0 ? '—' : row.data_classes.join(', ')),
    },
    {
      field: 'state',
      label: t('pages.admin.connectorRequests.column.state', 'State'),
      width: 'minmax(8rem, 1fr)',
      render: (row) => (
        <div>
          {connectorStateLabel(row.state)}
          {row.decision_reason !== '' && (
            <Typography variant="bodySmall" component="div" sx={{ color: 'role.textMuted', ...wrapSx }}>
              {row.decision_reason}
            </Typography>
          )}
        </div>
      ),
    },
    {
      field: 'actions',
      label: t('pages.admin.connectorRequests.column.actions', 'Actions'),
      width: '7rem',
      align: 'right',
      render: (row) =>
        row.state === 'submitted' ? (
          <RowActions
            rowName={row.target}
            actions={[
              {
                kind: 'custom',
                label: t('pages.admin.connectorRequests.approve', 'Approve'),
                icon: <CheckOutlinedIcon fontSize="small" />,
                disabled: viewOnly,
                onClick: () => onDecide(row, true),
                'data-testid': `connector-request-approve-${row.id}`,
              },
              {
                kind: 'custom',
                label: t('pages.admin.connectorRequests.reject', 'Reject'),
                icon: <CloseOutlinedIcon fontSize="small" />,
                danger: true,
                disabled: viewOnly,
                onClick: () => onDecide(row, false),
                'data-testid': `connector-request-reject-${row.id}`,
              },
            ]}
          />
        ) : null,
    },
  ];
}
