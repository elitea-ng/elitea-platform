/**
 * The notification routes of Admin › Security signals › Rules (ADR-0058
 * decision 9, E5.6d, issue 2673): a table of the routes, the default first,
 * and, for a caller who may change rules (`security_signals_manage`), New
 * route, Edit and Delete. A reader sees the table only.
 *
 * The default route has no Delete control, and its form blocks every change
 * that would leave a floor type without a route. Deleting another route
 * confirms first and says it raises `platform.control_disabled`
 * (`route_removed`). The server is the gate of every write.
 *
 * A failed read says so with a retry, never as "no routes".
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal/BaseModal';
import { GridTable, GridTableBody, GridTableHeader, GridTableRow, type GridTableColumn } from '@/shared/ui/grid-table';

import { adminWritableWhen } from './adminWriteAccess';
import { useAdminConsole } from './api/adminConsoleApi';
import {
  useDeleteSecuritySignalRoute,
  useSaveSecuritySignalRoute,
  useSecuritySignalRoutes,
  type SecuritySignalRoute,
} from './api/securitySignalRoutesApi';
import { SecuritySignalRouteForm } from './SecuritySignalRouteForm';
import { channelLabel, recipientsText, routeWeakeningText } from './securitySignalRoutesCopy';
import { rulesWritable } from './securityRulesModel';
import { confidenceLabel, severityLabel } from './securitySignalLabels';

const ITEM = 'security-signals';

/** The form's target: a route, `'new'`, or closed. */
type Editing = SecuritySignalRoute | 'new' | null;

function NameCell({ route }: { readonly route: SecuritySignalRoute }): ReactNode {
  return (
    <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, minWidth: 0 }}>
      <Typography variant="bodyMedium" component="span" sx={{ overflowWrap: 'anywhere' }}>{route.name}</Typography>
      {route.is_default ? <Chip size="small" label={t('pages.admin.securityRoutes.default', 'Default')} data-testid="security-route-default" /> : null}
      {route.enabled ? null : <Chip size="small" variant="outlined" label={t('pages.admin.securityRules.state.off', 'Off')} />}
    </Box>
  );
}

function matchText(route: SecuritySignalRoute): string {
  const parts = [
    t('pages.admin.securityRoutes.match.threshold', '{{severity}} and up, {{confidence}} confidence', {
      severity: severityLabel(route.min_severity),
      confidence: confidenceLabel(route.min_confidence),
    }),
  ];
  if (route.include_floor_types) parts.push(t('pages.admin.securityRoutes.match.floor', 'every floor type'));
  if (route.include_derived) parts.push(t('pages.admin.securityRoutes.match.derived', 'every derived signal'));
  if (route.categories.length > 0) parts.push(route.categories.join(', '));
  if (route.project_ids.length > 0) {
    parts.push(t('pages.admin.securityRoutes.match.projects', '{{count}} projects', { count: route.project_ids.length }));
  }
  return parts.join('; ');
}

interface Actions {
  readonly writable: boolean;
  readonly onEdit: (route: SecuritySignalRoute) => void;
  readonly onDelete: (route: SecuritySignalRoute) => void;
}

function RowActions({ route, actions }: { readonly route: SecuritySignalRoute; readonly actions: Actions }): ReactNode {
  if (!actions.writable) return null;
  return (
    <Box sx={{ display: 'flex', gap: 1 }}>
      <Button size="small" variant="secondary" data-testid={`security-route-edit-${route.id}`} onClick={() => actions.onEdit(route)}>
        {t('pages.admin.securityRoutes.edit', 'Edit')}
      </Button>
      {route.is_default ? null : (
        <Button size="small" variant="secondary" data-testid={`security-route-delete-${route.id}`} onClick={() => actions.onDelete(route)}>
          {t('pages.admin.securityRoutes.delete', 'Delete')}
        </Button>
      )}
    </Box>
  );
}

function columns(actions: Actions): readonly GridTableColumn<SecuritySignalRoute>[] {
  return [
    { field: 'name', label: t('pages.admin.securityRoutes.column.name', 'Route'), width: '1.6fr', render: (r) => <NameCell route={r} /> },
    { field: 'match', label: t('pages.admin.securityRoutes.column.match', 'Sends'), width: '2fr', render: matchText },
    { field: 'recipients', label: t('pages.admin.securityRoutes.column.recipients', 'To'), width: '1.4fr', render: recipientsText },
    { field: 'channels', label: t('pages.admin.securityRoutes.column.channels', 'Channels'), width: '1.4fr', render: (r) => r.channels.map(channelLabel).join(', ') },
    { field: 'cap', label: t('pages.admin.securityRoutes.column.cap', 'Per hour'), width: '5rem', render: (r) => String(r.rate_cap_per_hour) },
    { field: 'actions', label: '', width: '10rem', render: (r) => <RowActions route={r} actions={actions} /> },
  ];
}

function DeleteConfirm({ route, onClose }: { readonly route: SecuritySignalRoute | null; readonly onClose: () => void }): ReactNode {
  const remove = adminWritableWhen(ITEM, rulesWritable(useAdminConsole())).guard(useDeleteSecuritySignalRoute());
  return (
    <BaseModal open={route !== null} data-testid="security-route-delete-dialog" onClose={onClose}
      title={t('pages.admin.securityRoutes.deleteTitle', 'Delete the route?')}
      onConfirm={() => { if (route !== null) remove.mutate(route.id, { onSuccess: onClose }); }}
      actions={{ confirmText: t('pages.admin.securityRoutes.delete', 'Delete'), alarm: true, confirming: remove.isPending }}
      content={
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1.5 }}>
          <Typography variant="bodyMedium">{routeWeakeningText('route_removed')}</Typography>
          {remove.isError ? (
            <Alert severity="error" data-testid="security-route-delete-error">
              {serverErrorMessage(remove.error, t('pages.admin.securityRoutes.deleteError', 'The route could not be deleted.'))}
            </Alert>
          ) : null}
        </Box>
      }
    />
  );
}

function RouteEditor({ editing, onClose }: { readonly editing: Editing; readonly onClose: () => void }): ReactNode {
  const save = adminWritableWhen(ITEM, rulesWritable(useAdminConsole())).guard(useSaveSecuritySignalRoute());
  if (editing === null) return null;
  const route = editing === 'new' ? undefined : editing;
  return (
    <SecuritySignalRouteForm key={route?.id ?? 'new'} route={route} busy={save.isPending} error={save.error} onClose={onClose}
      onSave={(body) => save.mutate({ id: route?.id, body }, { onSuccess: onClose })} />
  );
}

export function SecuritySignalRoutes({ writable }: { readonly writable: boolean }): ReactNode {
  const list = useSecuritySignalRoutes();
  const [editing, setEditing] = useState<Editing>(null);
  const [deleting, setDeleting] = useState<SecuritySignalRoute | null>(null);
  const cols = columns({ writable, onEdit: setEditing, onDelete: setDeleting });
  const template = cols.map((column) => column.width ?? '1fr').join(' ');
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1.5 }} data-testid="security-routes">
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
        {t('pages.admin.securityRoutes.intro', 'Who is told about which signals, and how. The default route carries every floor-type signal and cannot be deleted.')}
      </Typography>
      {list.isPending ? <LinearProgress data-testid="security-routes-loading" /> : null}
      {list.isError ? (
        <Alert severity="error" data-testid="security-routes-error"
          action={<Button color="inherit" size="small" onClick={() => void list.refetch()}>{t('pages.admin.securitySignals.retry', 'Retry')}</Button>}>
          {t('pages.admin.securityRoutes.error', 'The notification routes could not be read.')}
        </Alert>
      ) : null}
      {list.data === undefined ? null : (
        <Box component="section" tabIndex={0} sx={{ overflowX: 'auto' }} aria-label={t('pages.admin.securityRoutes.title', 'Notification routes')}>
          <GridTable data-testid="security-routes-table">
            <GridTableHeader columns={cols} gridTemplateColumns={template} />
            <GridTableBody>
              {list.data.routes.map((route) => (
                <GridTableRow key={route.id} row={route} columns={cols} gridTemplateColumns={template} data-testid={`security-route-row-${route.id}`} />
              ))}
            </GridTableBody>
          </GridTable>
        </Box>
      )}
      {writable ? (
        <Box>
          <Button size="small" data-testid="security-route-new" onClick={() => setEditing('new')}>
            {t('pages.admin.securityRoutes.new', 'New route')}
          </Button>
        </Box>
      ) : null}
      <RouteEditor editing={editing} onClose={() => setEditing(null)} />
      <DeleteConfirm route={deleting} onClose={() => setDeleting(null)} />
    </Box>
  );
}
