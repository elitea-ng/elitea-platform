/**
 * The native client registry table (Console › Configuration › Native clients).
 *
 * A row from the `NATIVE_CLIENTS_PATH` FILE layer carries no controls: the file
 * is the deployment's own configuration, and nothing this page saves can change
 * or remove it. Saving a client with the same id would create a database row
 * that shadows it — a deliberate act the "Register" dialog still allows, but
 * not one an "Edit" button on the file row should perform behind the
 * operator's back. A database row that shadows a file entry says so, because
 * removing it brings the file entry back.
 */
import { useMemo } from 'react';

import Box from '@mui/material/Box';
import Switch from '@mui/material/Switch';
import Typography from '@mui/material/Typography';

import { monoFontFamily } from '@/shared/brand/typeScale';
import type { NativeClient } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DataTable, RowActions, formatNumber, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import { isEditableNativeClient, nativeClientKindLabel } from './adminNativeClientForm';
import { ADMIN_ACTION } from './adminItemIds';
import { useAdminActionControl } from './adminWriteAccess';

const stackSx = { display: 'flex', flexDirection: 'column', minWidth: 0, gap: 0.25 } as const;

function SourceCell({ client }: { readonly client: NativeClient }) {
  const file = !isEditableNativeClient(client);
  const note = file
    ? t('pages.admin.nativeClients.source.fileNote', 'Read-only: set in the NATIVE_CLIENTS_PATH file.')
    : client.overridden_file
      ? t('pages.admin.nativeClients.source.overrides', 'Overrides a file entry with the same ID.')
      : null;
  return (
    <Box sx={stackSx}>
      <StatusChip
        variant="chip"
        tone="neutral"
        label={
          file
            ? t('pages.admin.nativeClients.source.file', 'File')
            : t('pages.admin.nativeClients.source.db', 'Database')
        }
      />
      {note === null ? null : (
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
          {note}
        </Typography>
      )}
    </Box>
  );
}

export interface NativeClientTableProps {
  readonly clients: readonly NativeClient[];
  /** Client ids whose write is in flight; their controls are disabled. */
  readonly busyIds: ReadonlySet<string>;
  readonly onEdit: (client: NativeClient) => void;
  readonly onToggleEnabled: (client: NativeClient) => void;
  readonly onRemove: (client: NativeClient) => void;
}

const clientKey = (client: NativeClient): string => client.client_id;

const clientName = (client: NativeClient): string =>
  client.display_name !== '' ? client.display_name : client.client_id;

export function NativeClientTable({ clients, busyIds, onEdit, onToggleEnabled, onRemove }: NativeClientTableProps) {
  // View-only mode (R3.4b, issue 2613): every row control is disabled, not hidden.
  const viewOnly = useAdminActionControl(ADMIN_ACTION.nativeClients).disabled;
  const columns = useMemo<GridTableColumn<NativeClient>[]>(
    () => [
      {
        field: 'name',
        label: t('pages.admin.nativeClients.column.name', 'Name'),
        width: 'minmax(9rem, 1fr)',
        render: (client) => (
          <Box sx={stackSx}>
            <Typography variant="bodyMedium" component="div">
              {clientName(client)}
            </Typography>
            <Typography
              variant="bodySmall"
              component="div"
              sx={{ color: 'role.textMuted', fontFamily: monoFontFamily, overflowWrap: 'anywhere' }}
            >
              {client.client_id}
            </Typography>
          </Box>
        ),
      },
      {
        field: 'kind',
        label: t('pages.admin.nativeClients.column.kind', 'Kind'),
        width: '8rem',
        hideBelow: 900,
        render: (client) => nativeClientKindLabel(client.kind),
      },
      {
        field: 'redirect_uris',
        label: t('pages.admin.nativeClients.column.redirectUris', 'Redirect URIs'),
        width: 'minmax(12rem, 1.6fr)',
        hideBelow: 760,
        render: (client) => (
          <Box sx={{ ...stackSx, overflowWrap: 'anywhere' }}>
            {client.redirect_uris.map((uri) => (
              <Typography key={uri} variant="bodySmall" sx={{ fontFamily: monoFontFamily }}>
                {uri}
              </Typography>
            ))}
            {client.metadata_document_url !== '' ? (
              <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
                {t('pages.admin.nativeClients.metadataDocument', 'Metadata document: {{url}}', {
                  url: client.metadata_document_url,
                })}
              </Typography>
            ) : null}
          </Box>
        ),
      },
      {
        field: 'min_version',
        label: t('pages.admin.nativeClients.column.minVersion', 'Minimum version'),
        width: '8rem',
        hideBelow: 1100,
        render: (client) =>
          client.min_client_version !== ''
            ? client.min_client_version
            : t('pages.admin.nativeClients.noMinVersion', 'None'),
      },
      {
        field: 'devices',
        label: t('pages.admin.nativeClients.column.devices', 'Signed-in devices'),
        width: '8rem',
        align: 'right',
        hideBelow: 1000,
        render: (client) => (
          <span data-testid={`native-client-devices-${client.client_id}`}>{formatNumber(client.active_devices)}</span>
        ),
      },
      {
        field: 'source',
        label: t('pages.admin.nativeClients.column.source', 'Source'),
        width: 'minmax(9rem, 1fr)',
        hideBelow: 1200,
        render: (client) => <SourceCell client={client} />,
      },
      {
        field: 'enabled',
        label: t('pages.admin.nativeClients.column.enabled', 'Enabled'),
        width: '6rem',
        render: (client) => (
          <Switch
            size="small"
            checked={client.enabled}
            disabled={!isEditableNativeClient(client) || viewOnly || busyIds.has(client.client_id)}
            onChange={() => {
              onToggleEnabled(client);
            }}
            slotProps={{
              input: {
                'aria-label': t('pages.admin.nativeClients.toggleLabel', 'Enable {{name}}', {
                  name: clientName(client),
                }),
              },
            }}
          />
        ),
      },
      {
        field: 'actions',
        label: t('pages.admin.nativeClients.column.actions', 'Actions'),
        width: '6rem',
        align: 'right',
        // A row from the file layer carries no controls.
        render: (client) => {
          if (!isEditableNativeClient(client)) return null;
          const busy = viewOnly || busyIds.has(client.client_id);
          return (
            <RowActions
              rowName={clientName(client)}
              actions={[
                { kind: 'edit', disabled: busy, onClick: () => onEdit(client) },
                { kind: 'remove', disabled: busy, onClick: () => onRemove(client) },
              ]}
            />
          );
        },
      },
    ],
    [viewOnly, busyIds, onEdit, onToggleEnabled, onRemove],
  );
  return (
    <DataTable
      label={t('pages.admin.nativeClients.tableLabel', 'Native clients')}
      columns={columns}
      rows={clients}
      getRowKey={clientKey}
      getRowTestId={(client) => `native-client-row-${client.client_id}`}
      data-testid="admin-native-clients-table"
    />
  );
}
