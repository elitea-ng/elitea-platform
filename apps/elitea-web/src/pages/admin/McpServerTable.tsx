/**
 * The MCP server catalogue table (issue 4789): the console's shared
 * `DataTable`, with Edit and Remove as row actions named after the server.
 */
import Chip from '@mui/material/Chip';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { DataTable, RowActions, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import { ADMIN_ACTION } from './adminItemIds';
import { useAdminActionControl, viewOnlyReason } from './adminWriteAccess';
import type { AdminMcpServer } from './api/adminMcpServersApi';

function serverColumns(
  disabled: boolean,
  onEdit: (server: AdminMcpServer) => void,
  onRemove: (server: AdminMcpServer) => void,
): GridTableColumn<AdminMcpServer>[] {
  return [
    {
      field: 'name',
      label: t('pages.admin.mcpServers.column.name', 'Name'),
      width: 'minmax(9rem, 1fr)',
      render: (server) => (
        <div>
          <Typography variant="bodyMedium" component="div">
            {server.display_name}
          </Typography>
          <Typography variant="bodySmall" component="div" sx={{ color: 'role.textMuted' }}>
            {server.key}
          </Typography>
        </div>
      ),
    },
    {
      field: 'url',
      label: t('pages.admin.mcpServers.column.url', 'Server URL'),
      width: 'minmax(12rem, 2fr)',
      render: (server) => (
        <span style={{ wordBreak: 'break-all' }}>
          {server.url}
          {server.token_url_required === true ? (
            <Chip
              size="small"
              color="warning"
              variant="outlined"
              sx={{ marginLeft: '0.5rem' }}
              data-testid={`admin-mcp-server-token-url-required-${server.key}`}
              label={t('pages.admin.mcpServers.tokenUrlRequired', 'Token URL required')}
            />
          ) : null}
        </span>
      ),
    },
    {
      field: 'secret',
      label: t('pages.admin.mcpServers.column.secret', 'Client secret'),
      width: 'minmax(8rem, 1fr)',
      hideBelow: 760,
      // The mask, exactly as the server sent it. There is no reveal control
      // because there is nothing to reveal.
      render: (server) =>
        server.client_secret !== undefined && server.client_secret !== ''
          ? server.client_secret
          : t('pages.admin.mcpServers.noSecret', 'None'),
    },
    {
      field: 'status',
      label: t('pages.admin.mcpServers.column.status', 'Status'),
      width: '8rem',
      render: (server) => (
        <StatusChip
          variant="chip"
          tone={server.enabled ? 'success' : 'neutral'}
          label={
            server.enabled
              ? t('pages.admin.mcpServers.enabled', 'Offered')
              : t('pages.admin.mcpServers.disabled', 'Withdrawn')
          }
        />
      ),
    },
    {
      field: 'actions',
      label: t('pages.admin.mcpServers.column.actions', 'Actions'),
      width: '6rem',
      align: 'right',
      render: (server) => (
        <RowActions
          rowName={server.display_name}
          actions={[
            { kind: 'edit', disabled, disabledReason: viewOnlyReason(disabled), onClick: () => onEdit(server) },
            { kind: 'remove', disabled, disabledReason: viewOnlyReason(disabled), onClick: () => onRemove(server) },
          ]}
        />
      ),
    },
  ];
}

export function McpServerTable({
  servers,
  onEdit,
  onRemove,
}: {
  readonly servers: readonly AdminMcpServer[];
  readonly onEdit: (server: AdminMcpServer) => void;
  readonly onRemove: (server: AdminMcpServer) => void;
}) {
  const viewOnly = useAdminActionControl(ADMIN_ACTION.mcpCatalogueManage).disabled;
  return (
    <DataTable
      label={t('pages.admin.mcpServers.tableLabel', 'MCP servers')}
      columns={serverColumns(viewOnly, onEdit, onRemove)}
      rows={servers}
      getRowKey={(server) => server.key}
      data-testid="admin-mcp-servers-table"
    />
  );
}
