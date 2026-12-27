/**
 * Console › Agent registry › Mandates (ADR-0039, issue 4133): who authorised an
 * unattended run, for which agent identity and operations, and until when. A
 * schedule or a trigger that is bound to a mandate runs with this authority.
 *
 * The routes exist only while credential governance is on (404 otherwise),
 * and need `models.agent_identity.mandates.manage` or `.approve`; the server
 * decides each call. `expired` is an effective state: it is shown, and is not
 * a value the state filter offers.
 */
import { useState, type ReactNode } from 'react';

import Button from '@mui/material/Button';

import { t } from '@/shared/i18n';
import type { GridTableColumn } from '@/shared/ui/grid-table';
import { PageFrame, PageHeader } from '@/shared/ui/page-frame';

import {
  GovernanceConfirm,
  GovernanceFilters,
  GovernanceLines,
  GovernanceList,
  GovernancePeople,
  GovernanceRowActions,
  GovernanceStateChip,
} from './AgentGovernanceParts';
import { ItemTabsHere } from './AdminItemTabs';
import { AgentMandateDialog } from './AgentMandateDialog';
import { AdminViewOnlyNotice, AdminWritable, AdminWriteControl } from './AdminWritable';
import { mandateKindLabel } from './agentGovernanceCopy';
import { GOVERNANCE_STATES, governanceTime } from './agentGovernanceModel';
import {
  useCreateMandate,
  useMandateAction,
  useMandates,
  type GovernanceAction,
  type GovernanceFilter,
  type Mandate,
} from './api/adminAgentGovernanceApi';
import { ADMIN_ITEM } from './adminItemIds';
import { useAdminWritable } from './adminWriteAccess';

const STEM = 'agent-mandates';

type MandateAction = Exclude<GovernanceAction, 'repin'>;

interface Pending {
  readonly action: MandateAction;
  readonly row: Mandate;
}

/** Whose authority the mandate carries: the agent's own, or a named user's. */
function mandateAuthority(row: Mandate): readonly string[] {
  return [
    mandateKindLabel(row.kind),
    row.subject_user_id === null
      ? ''
      : t('pages.admin.agentMandates.subject', 'For user {{user}}', { user: row.subject_user_id }),
    t('pages.admin.agentGovernance.project', 'Project {{project}}', { project: row.tenant_project_id }),
  ];
}

function mandateStart(row: Mandate): string {
  return t('pages.admin.agentMandates.from', 'From {{time}}', { time: governanceTime(row.not_before) });
}

function mandateDetails(row: Mandate): readonly string[] {
  return [
    ...mandateAuthority(row),
    row.operation_scopes.join(', '),
    row.resource_scopes.join(', '),
    mandateStart(row),
    t('pages.admin.agentGovernance.detail.until', 'Valid until: {{time}}', { time: governanceTime(row.expires_at) }),
    t('pages.admin.agentGovernance.detail.identity', 'Agent identity: {{id}}', { id: row.agent_binding_id }),
  ];
}

function columns(onAction: (pending: Pending) => void): readonly GridTableColumn<Mandate>[] {
  return [
    {
      field: 'identity',
      label: t('pages.admin.agentMandates.column.identity', 'Kind and agent identity'),
      width: 'minmax(14rem, 1.5fr)',
      render: (row) => <GovernanceLines lines={[...mandateAuthority(row), row.agent_binding_id]} />,
    },
    {
      field: 'operations',
      label: t('pages.admin.agentMandates.column.operations', 'Allowed operations'),
      width: 'minmax(14rem, 1.5fr)',
      render: (row) => <GovernanceLines lines={[row.operation_scopes.join(', '), row.resource_scopes.join(', ')]} />,
    },
    {
      field: 'state',
      label: t('pages.admin.agentGovernance.column.state', 'State'),
      width: '11rem',
      render: (row) => <GovernanceStateChip state={row.state} />,
    },
    {
      field: 'validity',
      label: t('pages.admin.agentGovernance.column.validUntil', 'Valid until'),
      width: '12rem',
      render: (row) => <GovernanceLines lines={[governanceTime(row.expires_at), mandateStart(row)]} />,
    },
    {
      field: 'people',
      label: t('pages.admin.agentGovernance.column.people', 'Proposed and approved'),
      width: 'minmax(10rem, 1fr)',
      render: (row) => <GovernancePeople proposer={row.issued_by} approver={row.approved_by} />,
    },
    {
      field: 'actions',
      label: t('pages.admin.agentGovernance.column.actions', 'Actions'),
      width: 'minmax(14rem, 1fr)',
      align: 'right',
      render: (row) => (
        <GovernanceRowActions
          stem={STEM}
          id={row.id}
          state={row.state}
          proposer={row.issued_by}
          onAction={(action) => {
            if (action !== 'repin') onAction({ action, row });
          }}
        />
      ),
    },
  ];
}

function confirmCopy(action: MandateAction): { readonly title: string; readonly body: string } {
  switch (action) {
    case 'approve':
      return {
        title: t('pages.admin.agentMandates.confirm.approve.title', 'Approve this mandate?'),
        body: t(
          'pages.admin.agentMandates.confirm.approve.body',
          'Unattended runs that use the mandate can do the operations it names until it ends. Its agent identity must be active.',
        ),
      };
    case 'suspend':
      return {
        title: t('pages.admin.agentMandates.confirm.suspend.title', 'Suspend this mandate?'),
        body: t(
          'pages.admin.agentMandates.confirm.suspend.body',
          'New unattended runs that use the mandate are refused, and runs that use it stop at their next check. A new approval starts it again.',
        ),
      };
    case 'revoke':
      return {
        title: t('pages.admin.agentMandates.confirm.revoke.title', 'Revoke this mandate?'),
        body: t(
          'pages.admin.agentMandates.confirm.revoke.body',
          'This is final. New unattended runs that use the mandate are refused, and runs that use it stop at their next check. To allow them again, create and approve a new mandate.',
        ),
      };
  }
}

export function AdminAgentMandates(): ReactNode {
  return (
    <AdminWritable itemId={ADMIN_ITEM.agentRegistry}>
      <AgentMandatesPage />
    </AdminWritable>
  );
}

function AgentMandatesPage(): ReactNode {
  const access = useAdminWritable(ADMIN_ITEM.agentRegistry);
  const [filter, setFilter] = useState<GovernanceFilter>({ projectId: undefined, state: '' });
  const [creating, setCreating] = useState(false);
  const [pending, setPending] = useState<Pending>();
  const list = useMandates(filter);
  const create = access.guard(useCreateMandate());
  const act = access.guard(useMandateAction());

  const open = (next: Pending): void => {
    act.reset();
    setPending(next);
  };
  const createLabel = t('pages.admin.agentMandates.create', 'Create mandate');
  return (
    <PageFrame>
      <PageHeader
        title={t('pages.admin.nav.agentMandates', 'Mandates')}
        subtitle={t(
          'pages.admin.agentMandates.subtitle',
          'A mandate authorises unattended runs of one agent identity for the operations it names, until it ends. A second administrator approves it.',
        )}
        actions={
          <AdminWriteControl label={createLabel}>
            {(disabled) => (
              <Button
                variant="contained"
                disabled={disabled || list.error !== null}
                data-testid={`${STEM}-create`}
                onClick={() => {
                  create.reset();
                  setCreating(true);
                }}
              >
                {createLabel}
              </Button>
            )}
          </AdminWriteControl>
        }
      />
      <ItemTabsHere />
      <AdminViewOnlyNotice />
      <GovernanceFilters stem={STEM} filter={filter} states={GOVERNANCE_STATES} onChange={setFilter} />
      <GovernanceList
        stem={STEM}
        label={t('pages.admin.nav.agentMandates', 'Mandates')}
        query={list}
        columns={columns(open)}
        emptyMessage={t('pages.admin.agentMandates.empty', 'No mandates match.')}
        forbiddenMessage={t(
          'pages.admin.agentMandates.forbidden',
          'Your roles do not let you read mandates. You need the right to manage or approve them.',
        )}
      />
      {creating ? (
        <AgentMandateDialog
          projectId={filter.projectId}
          busy={create.isPending}
          error={create.error}
          onClose={() => setCreating(false)}
          onCreate={(body) => create.mutate(body, { onSuccess: () => setCreating(false) })}
        />
      ) : null}
      {pending === undefined ? null : (
        <GovernanceConfirm
          stem={STEM}
          action={pending.action}
          {...confirmCopy(pending.action)}
          target={mandateDetails(pending.row)}
          busy={act.isPending}
          error={act.error}
          onClose={() => setPending(undefined)}
          onConfirm={() => act.mutate(pending, { onSuccess: () => setPending(undefined) })}
        />
      )}
    </PageFrame>
  );
}
