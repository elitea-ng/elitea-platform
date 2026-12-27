/**
 * The Microsoft app registry table (Admin › Configuration › Microsoft apps).
 *
 * One row per app: what it serves, which client it is, its state, whether a secret is
 * set (and how close it is to expiring), and which projects may use it. The client
 * secret is never shown, only that one is stored. A row that Helm seeds says so, so
 * an administrator knows a change here is overwritten at the next release only for
 * the values the chart sets.
 */
import { useMemo } from 'react';

import ScienceOutlinedIcon from '@mui/icons-material/ScienceOutlined';
import Box from '@mui/material/Box';
import Switch from '@mui/material/Switch';
import Typography from '@mui/material/Typography';

import { monoFontFamily } from '@/shared/brand/typeScale';
import type { MicrosoftApp } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DataTable, RowActions, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip, type StatusTone } from '@/shared/ui/status-chip';

import { typeLabel } from './AdminMicrosoftAppFields';
import { ADMIN_ACTION } from './adminItemIds';
import { useAdminActionControl } from './adminWriteAccess';

const stackSx = { display: 'flex', flexDirection: 'column', alignItems: 'flex-start', minWidth: 0, gap: 0.25 } as const;

export interface AdminMicrosoftAppsTableProps {
  readonly apps: readonly MicrosoftApp[];
  /** App ids whose write is in flight; their controls are disabled. */
  readonly busyIds: ReadonlySet<string>;
  readonly onEdit: (app: MicrosoftApp) => void;
  readonly onTest: (app: MicrosoftApp) => void;
  readonly onToggle: (app: MicrosoftApp) => void;
}

function stateLabel(app: MicrosoftApp): string {
  switch (app.state) {
    case 'active':
      return t('pages.admin.microsoftApps.state.active', 'Active');
    case 'draft':
      return t('pages.admin.microsoftApps.state.draft', 'Draft: no secret yet');
    case 'disabled':
      return t('pages.admin.microsoftApps.state.disabled', 'Disabled');
    default:
      return t('pages.admin.microsoftApps.state.needsAttention', 'Needs attention');
  }
}

function stateTone(state: string): StatusTone {
  if (state === 'active') return 'success';
  if (state === 'needs_attention') return 'danger';
  return state === 'draft' ? 'warning' : 'neutral';
}

function SecretCell({ app }: { readonly app: MicrosoftApp }) {
  if (!app.secret_set) {
    return <Typography variant="bodySmall">{t('pages.admin.microsoftApps.secret.none', 'Not set')}</Typography>;
  }
  const expiry = app.checklist.secret_expiry;
  return (
    <Box sx={stackSx}>
      <Typography variant="bodySmall">{t('pages.admin.microsoftApps.secret.set', 'Stored, hidden')}</Typography>
      {expiry === 'expired' || expiry === 'expiring' ? (
        <StatusChip
          variant="chip"
          tone={expiry === 'expired' ? 'danger' : 'warning'}
          label={
            expiry === 'expired'
              ? t('pages.admin.microsoftApps.secret.expired', 'Expired')
              : t('pages.admin.microsoftApps.secret.expiring', 'Expires in {{count}} days', {
                  count: Math.max(app.checklist.secret_days_left, 0),
                })
          }
        />
      ) : null}
    </Box>
  );
}

function ProjectsCell({ app }: { readonly app: MicrosoftApp }) {
  return (
    <Typography variant="bodySmall">
      {app.project_scope === 'selected'
        ? t('pages.admin.microsoftApps.projects.selected', '{{count}} projects', { count: app.project_ids.length })
        : t('pages.admin.microsoftApps.projects.all', 'Every project')}
    </Typography>
  );
}

const appId = (app: MicrosoftApp): string => app.id;

export function AdminMicrosoftAppsTable({ apps, busyIds, onEdit, onTest, onToggle }: AdminMicrosoftAppsTableProps) {
  // View-only mode (R3.4b, issue 2613): every row control is disabled, not hidden.
  const viewOnly = useAdminActionControl(ADMIN_ACTION.microsoftApps).disabled;
  const columns = useMemo<GridTableColumn<MicrosoftApp>[]>(
    () => [
      {
        field: 'name',
        label: t('pages.admin.microsoftApps.column.name', 'Name'),
        width: 'minmax(10rem, 1.2fr)',
        render: (app) => (
          <Box sx={stackSx}>
            <Typography variant="bodyMedium" component="div">
              {app.name}
            </Typography>
            <Typography
              variant="bodySmall"
              component="div"
              sx={{ color: 'role.textMuted', fontFamily: monoFontFamily, overflowWrap: 'anywhere' }}
            >
              {app.client_id}
            </Typography>
            {app.managed_by === 'helm' ? (
              <StatusChip
                variant="chip"
                tone="neutral"
                label={t('pages.admin.microsoftApps.managedByHelm', 'Seeded from Helm')}
              />
            ) : null}
          </Box>
        ),
      },
      {
        field: 'types',
        label: t('pages.admin.microsoftApps.column.types', 'Serves'),
        width: 'minmax(9rem, 1fr)',
        hideBelow: 900,
        render: (app) => (
          <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 0.5 }}>
            {app.credential_types.map((type) => (
              <StatusChip key={type} variant="chip" tone="neutral" label={typeLabel(type)} />
            ))}
          </Box>
        ),
      },
      {
        field: 'state',
        label: t('pages.admin.microsoftApps.column.state', 'State'),
        width: 'minmax(9rem, 1fr)',
        render: (app) => <StatusChip variant="chip" tone={stateTone(app.state)} label={stateLabel(app)} />,
      },
      {
        field: 'secret',
        label: t('pages.admin.microsoftApps.column.secret', 'Client secret'),
        width: 'minmax(9rem, 1fr)',
        hideBelow: 760,
        render: (app) => <SecretCell app={app} />,
      },
      {
        field: 'projects',
        label: t('pages.admin.microsoftApps.column.projects', 'Projects'),
        width: '8rem',
        hideBelow: 1100,
        render: (app) => <ProjectsCell app={app} />,
      },
      {
        field: 'enabled',
        label: t('pages.admin.microsoftApps.column.enabled', 'Enabled'),
        width: '6rem',
        render: (app) => (
          <Switch
            size="small"
            checked={app.state !== 'disabled'}
            disabled={viewOnly || busyIds.has(app.id)}
            onChange={() => {
              onToggle(app);
            }}
            slotProps={{
              input: {
                'aria-label': t('pages.admin.microsoftApps.toggleLabel', 'Enable {{name}}', { name: app.name }),
              },
            }}
          />
        ),
      },
      {
        field: 'actions',
        label: t('pages.admin.microsoftApps.column.actions', 'Actions'),
        width: '6rem',
        align: 'right',
        render: (app) => {
          const busy = viewOnly || busyIds.has(app.id);
          return (
            <RowActions
              rowName={app.name}
              actions={[
                {
                  kind: 'custom',
                  label: t('pages.admin.microsoftApps.test', 'Test'),
                  icon: <ScienceOutlinedIcon fontSize="small" />,
                  disabled: busy,
                  onClick: () => onTest(app),
                },
                { kind: 'edit', disabled: busy, onClick: () => onEdit(app) },
              ]}
            />
          );
        },
      },
    ],
    [viewOnly, busyIds, onEdit, onTest, onToggle],
  );
  return (
    <DataTable
      label={t('pages.admin.microsoftApps.tableLabel', 'Microsoft apps')}
      columns={columns}
      rows={apps}
      getRowKey={appId}
      getRowTestId={(app) => `microsoft-app-row-${app.id}`}
      data-testid="admin-microsoft-apps-table"
    />
  );
}
