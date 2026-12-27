/**
 * The Legal holds section of Admin > Data retention (issue 1495).
 *
 * A hold on a project, an agent (the agent's own project and its id) or a
 * user (the conversation owner) suspends every deletion of the conversations
 * it covers: by the retention sweep and by the user's own delete. A release
 * resumes deletion on the next sweep. A hold is released once.
 */
import { useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Dialog from '@mui/material/Dialog';
import DialogActions from '@mui/material/DialogActions';
import DialogContent from '@mui/material/DialogContent';
import DialogTitle from '@mui/material/DialogTitle';
import FormControlLabel from '@mui/material/FormControlLabel';
import LinearProgress from '@mui/material/LinearProgress';
import MenuItem from '@mui/material/MenuItem';
import Switch from '@mui/material/Switch';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import type { LegalHold, LegalHoldCreate } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { SHORT_ID_LENGTH, ShortIds } from '@/shared/ui/IdText';
import { DataTable, RowActions, formatDateTime, type GridTableColumn } from '@/shared/ui/grid-table';
import LockOpenOutlinedIcon from '@mui/icons-material/LockOpenOutlined';

import { AdminDangerousActionDialog } from './AdminDangerousActionDialog';
import { ADMIN_ACTION, ADMIN_ITEM } from './adminItemIds';
import { useAdminActionControl, useAdminWritable } from './adminWriteAccess';
import {
  retentionFailureReason,
  useCreateLegalHold,
  useLegalHolds,
  useReleaseLegalHold,
} from './api/adminRetentionApi';
import { parseObjectId } from '@elitea/client-core/ids';

type HoldScope = 'project' | 'agent' | 'user';

function subject(hold: LegalHold): string {
  switch (hold.scope) {
    case 'project':
      return t('pages.admin.retention.holds.subject.project', 'Project {{project}}', {
        project: hold.project_id ?? '',
      });
    case 'agent':
      return t('pages.admin.retention.holds.subject.agent', 'Agent {{agent}} in project {{project}}', {
        agent: hold.agent_id ?? '',
        project: hold.project_id ?? '',
      });
    case 'user':
      return t('pages.admin.retention.holds.subject.user', 'User {{user}}', { user: hold.user_id ?? '' });
    default:
      return hold.scope;
  }
}

/** A project or agent id as typed: a GUID. */
function objectIdOf(value: string): string | undefined {
  return parseObjectId(value.trim()) ?? undefined;
}

function CreateHoldDialog({ open, onClose }: { readonly open: boolean; readonly onClose: () => void }) {
  const access = useAdminWritable(ADMIN_ITEM.dataRetention);
  const locked = useAdminActionControl(ADMIN_ACTION.legalHoldManage).disabled;
  const create = access.guard(useCreateLegalHold());
  const [scope, setScope] = useState<HoldScope>('project');
  const [projectId, setProjectId] = useState('');
  const [agentId, setAgentId] = useState('');
  const [userId, setUserId] = useState('');
  const [reason, setReason] = useState('');
  const [error, setError] = useState('');

  const close = () => {
    setError('');
    onClose();
  };

  const onSubmit = () => {
    const body: LegalHoldCreate = { scope, reason: reason.trim() };
    const project = objectIdOf(projectId);
    const agent = objectIdOf(agentId);
    const user = objectIdOf(userId);
    if (scope === 'project' || scope === 'agent') {
      if (project === undefined) {
        setError(t('pages.admin.retention.holds.error.project', 'Enter a project id.'));
        return;
      }
      body.project_id = project;
    }
    if (scope === 'agent') {
      if (agent === undefined) {
        setError(t('pages.admin.retention.holds.error.agent', 'Enter an agent id.'));
        return;
      }
      body.agent_id = agent;
    }
    if (scope === 'user') {
      if (user === undefined) {
        setError(t('pages.admin.retention.holds.error.user', 'Enter a user id.'));
        return;
      }
      body.user_id = user;
    }
    if (body.reason === '') {
      setError(t('pages.admin.retention.holds.error.reason', 'Enter a reason.'));
      return;
    }
    create.mutate(body, {
      onSuccess: () => {
        setProjectId('');
        setAgentId('');
        setUserId('');
        setReason('');
        close();
      },
      onError: (failure) =>
        setError(
          retentionFailureReason(failure) ??
            t('pages.admin.retention.holds.error.create', 'Failed to place the legal hold.'),
        ),
    });
  };

  return (
    <Dialog open={open} onClose={close} fullWidth maxWidth="sm">
      <DialogTitle>{t('pages.admin.retention.holds.create', 'Place a legal hold')}</DialogTitle>
      <DialogContent sx={{ display: 'flex', flexDirection: 'column', gap: '0.75rem', paddingTop: '0.5rem' }}>
        <Typography variant="bodySmall" color="text.secondary">
          {t(
            'pages.admin.retention.holds.createHelp',
            'The hold stops every deletion of the conversations it covers, including a user deleting their own conversation, until it is released.',
          )}
        </Typography>
        {error !== '' ? <Alert severity="error">{error}</Alert> : null}
        <TextField
          select
          label={t('pages.admin.retention.holds.scope', 'Scope')}
          value={scope}
          onChange={(event) => setScope(event.target.value as HoldScope)}
        >
          <MenuItem value="project">{t('pages.admin.retention.holds.scope.project', 'Project')}</MenuItem>
          <MenuItem value="agent">{t('pages.admin.retention.holds.scope.agent', 'Agent')}</MenuItem>
          <MenuItem value="user">{t('pages.admin.retention.holds.scope.user', 'User')}</MenuItem>
        </TextField>
        {scope !== 'user' ? (
          <TextField
            label={t('pages.admin.retention.override.project', 'Project id')}
            value={projectId}
            onChange={(event) => setProjectId(event.target.value)}
          />
        ) : null}
        {scope === 'agent' ? (
          <TextField
            label={t('pages.admin.retention.holds.agentId', 'Agent id')}
            value={agentId}
            onChange={(event) => setAgentId(event.target.value)}
          />
        ) : null}
        {scope === 'user' ? (
          <TextField
            label={t('pages.admin.retention.holds.userId', 'User id')}
            value={userId}
            onChange={(event) => setUserId(event.target.value)}
          />
        ) : null}
        <TextField
          label={t('pages.admin.retention.holds.reason', 'Reason')}
          value={reason}
          multiline
          minRows={2}
          onChange={(event) => setReason(event.target.value)}
        />
      </DialogContent>
      <DialogActions>
        <Button onClick={close}>{t('pages.admin.retention.cancel', 'Cancel')}</Button>
        <Button variant="contained" disabled={locked || create.isPending} onClick={onSubmit}>
          {t('pages.admin.retention.holds.place', 'Place hold')}
        </Button>
      </DialogActions>
    </Dialog>
  );
}

/**
 * What the operator types to release a hold: the first 8 characters of the id that the hold is on,
 * as the row shows them. The whole id is 36 characters, which nobody types.
 */
function typedTarget(hold: LegalHold): string {
  const held = { project: hold.project_id, agent: hold.agent_id, user: hold.user_id }[hold.scope];
  return (held ?? '').slice(0, SHORT_ID_LENGTH);
}

function ReleaseHoldDialog({ hold, onClose }: { readonly hold: LegalHold | null; readonly onClose: () => void }) {
  const access = useAdminWritable(ADMIN_ITEM.dataRetention);
  const locked = useAdminActionControl(ADMIN_ACTION.legalHoldManage).disabled;
  const release = access.guard(useReleaseLegalHold());
  const [error, setError] = useState('');

  const close = () => {
    setError('');
    onClose();
  };

  if (hold === null) return null;
  // The one dangerous-action dialog (ADR-0059 R3.8b): its reason text is the
  // hold's release reason, recorded on the hold and in the audit log.
  return (
    <AdminDangerousActionDialog
      open
      action="POST /api/v2/admin/legal_holds/{id}/release"
      title={t('pages.admin.retention.holds.releaseTitle', 'Release the legal hold?')}
      change={t(
        'pages.admin.retention.holds.releaseHelp',
        'Deletion of what this hold covers resumes on the next retention sweep. A released hold cannot be placed again; place a new one if you need it.',
      )}
      reach={hold.scope === 'user' ? { count: 1, unit: 'people' } : { count: 1, unit: 'projects' }}
      target={typedTarget(hold)}
      confirmLabel={t('pages.admin.retention.holds.release', 'Release')}
      pending={release.isPending}
      locked={locked}
      error={error === '' ? null : error}
      onClose={close}
      onConfirm={(reason) =>
        release.mutate(
          { id: hold.id, reason },
          {
            onSuccess: close,
            onError: (failure) =>
              setError(
                retentionFailureReason(failure) ??
                  t('pages.admin.retention.holds.error.release', 'Failed to release the legal hold.'),
              ),
          },
        )
      }
    >
      <Typography variant="bodyMedium">
        <ShortIds text={subject(hold)} />
      </Typography>
    </AdminDangerousActionDialog>
  );
}

function holdColumns(viewOnly: boolean, onRelease: (hold: LegalHold) => void): GridTableColumn<LegalHold>[] {
  return [
    {
      field: 'subject',
      label: t('pages.admin.retention.holds.column.subject', 'Covers'),
      width: 'minmax(10rem, 1.2fr)',
      render: (hold) => <ShortIds text={subject(hold)} />,
    },
    {
      field: 'reason',
      label: t('pages.admin.retention.holds.reason', 'Reason'),
      width: 'minmax(10rem, 1.6fr)',
      hideBelow: 640,
      render: (hold) => hold.reason,
    },
    {
      field: 'placed',
      label: t('pages.admin.retention.holds.column.placed', 'Placed'),
      width: '11rem',
      hideBelow: 760,
      render: (hold) => formatDateTime(hold.created_at),
    },
    {
      field: 'status',
      label: t('pages.admin.retention.holds.column.status', 'Status'),
      width: '8rem',
      render: (hold) =>
        hold.active
          ? t('pages.admin.retention.holds.status.active', 'Active')
          : t('pages.admin.retention.holds.status.released', 'Released'),
    },
    {
      field: 'actions',
      label: t('pages.admin.retention.holds.column.actions', 'Actions'),
      width: '6rem',
      align: 'right',
      render: (hold) =>
        hold.active ? (
          <RowActions
            rowName={subject(hold)}
            actions={[
              {
                kind: 'custom',
                label: t('pages.admin.retention.holds.release', 'Release'),
                icon: <LockOpenOutlinedIcon fontSize="small" />,
                disabled: viewOnly,
                onClick: () => onRelease(hold),
              },
            ]}
          />
        ) : null,
    },
  ];
}

export function RetentionLegalHolds() {
  const [activeOnly, setActiveOnly] = useState(true);
  const [creating, setCreating] = useState(false);
  const [releasing, setReleasing] = useState<LegalHold | null>(null);
  const holds = useLegalHolds(activeOnly);
  const viewOnly = useAdminActionControl(ADMIN_ACTION.legalHoldManage).disabled;

  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: '0.75rem' }}>
      <Box sx={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', flexWrap: 'wrap' }}>
        <FormControlLabel
          control={<Switch checked={activeOnly} onChange={(event) => setActiveOnly(event.target.checked)} />}
          label={t('pages.admin.retention.holds.activeOnly', 'Active holds only')}
        />
        <Button variant="contained" disabled={viewOnly} onClick={() => setCreating(true)}>
          {t('pages.admin.retention.holds.create', 'Place a legal hold')}
        </Button>
      </Box>
      {holds.isFetching ? <LinearProgress /> : null}
      {holds.isError ? (
        <Alert severity="warning" data-testid="admin-legal-holds-unavailable">
          {retentionFailureReason(holds.error) ??
            t('pages.admin.retention.holds.error.load', 'Failed to load legal holds.')}
        </Alert>
      ) : null}
      {holds.data ? (
        <DataTable
          label={t('pages.admin.retention.tab.holds', 'Legal holds')}
          columns={holdColumns(viewOnly, setReleasing)}
          rows={holds.data}
          getRowKey={(hold) => String(hold.id)}
          getRowTestId={(hold) => `admin-legal-hold-${hold.id}`}
          emptyMessage={t('pages.admin.retention.holds.empty', 'No legal holds.')}
          data-testid="admin-legal-holds-table"
        />
      ) : null}
      <CreateHoldDialog open={creating} onClose={() => setCreating(false)} />
      <ReleaseHoldDialog hold={releasing} onClose={() => setReleasing(null)} />
    </Box>
  );
}
