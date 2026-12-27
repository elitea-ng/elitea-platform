/**
 * Console › Agent registry › Agent identities (ADR-0039, issue 4133): the
 * bindings that give one agent version an identity for governed runs, with
 * their approval, suspension, revocation and re-pin.
 *
 * A binding pins the digest of the version's definition. When the definition
 * changes, runs of that version get no identity until the binding is
 * re-pinned and approved again, so a changed definition is marked in the row.
 *
 * The routes exist only while credential governance is on (404 otherwise),
 * and need `models.agent_identity.bindings.manage` or `.approve`; the server
 * decides each call.
 */
import { useState, type ReactNode } from 'react';

import Button from '@mui/material/Button';
import Link from '@mui/material/Link';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import type { GridTableColumn } from '@/shared/ui/grid-table';
import { PageFrame, PageHeader } from '@/shared/ui/page-frame';
import { ShortIds } from '@/shared/ui/IdText';

import { AgentIdentityCreateDialog } from './AgentIdentityCreateDialog';
import { ItemTabsHere } from './AdminItemTabs';
import {
  GovernanceConfirm,
  GovernanceFilters,
  GovernanceLines,
  GovernanceList,
  GovernancePeople,
  GovernanceRowActions,
  GovernanceStateChip,
} from './AgentGovernanceParts';
import { AdminViewOnlyNotice, AdminWritable, AdminWriteControl } from './AdminWritable';
import { identityModeLabel, identityName } from './agentGovernanceCopy';
import { GOVERNANCE_STATES, governanceTime } from './agentGovernanceModel';
import {
  useAgentIdentities,
  useAgentIdentityAction,
  useCreateAgentIdentity,
  type AgentIdentityBinding,
  type GovernanceAction,
  type GovernanceFilter,
} from './api/adminAgentGovernanceApi';
import { ADMIN_ITEM } from './adminItemIds';
import { useAdminWritable } from './adminWriteAccess';

const STEM = 'agent-identities';

interface Pending {
  readonly action: GovernanceAction;
  readonly row: AgentIdentityBinding;
}

/** Whether the version's stored definition is no longer the pinned one. */
function definitionChanged(row: AgentIdentityBinding): boolean {
  return row.computed_definition_digest !== null && row.computed_definition_digest !== row.definition_digest;
}

/** Re-pin is accepted from proposed and active only: a suspended binding is approved first. */
function canRepin(row: AgentIdentityBinding): boolean {
  return definitionChanged(row) && (row.state === 'proposed' || row.state === 'active');
}

function AgentCell({ row }: { readonly row: AgentIdentityBinding }): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', minWidth: 0 }}>
      <Link
        href={`/app/${row.tenant_project_id}/agents/all/${row.application_id}`}
        data-testid={`${STEM}-agent-${row.id}`}
      >
        <ShortIds
          text={t('pages.admin.agentIdentities.agent', 'Agent {{agent}}, version {{version}}', {
            agent: row.application_id,
            version: row.application_version_id,
          })}
        />
      </Link>
      <Typography variant="bodySmall" component="span" sx={{ color: 'role.textMuted' }}>
        <ShortIds
          text={t('pages.admin.agentGovernance.project', 'Project {{project}}', { project: row.tenant_project_id })}
        />
      </Typography>
    </Box>
  );
}

function DefinitionCell({ row }: { readonly row: AgentIdentityBinding }): ReactNode {
  const status = (): string => {
    if (row.computed_definition_digest === null) {
      return t(
        'pages.admin.agentIdentities.definition.unreadable',
        'The version cannot be read. Its runs get no identity.',
      );
    }
    return definitionChanged(row)
      ? t(
          'pages.admin.agentIdentities.definition.changed',
          'The definition changed. Runs get no identity until you re-pin it.',
        )
      : t('pages.admin.agentIdentities.definition.current', 'Matches the current definition');
  };
  return (
    <Box
      title={row.definition_digest}
      data-testid={`${STEM}-definition-${row.id}`}
      data-changed={String(definitionChanged(row))}
    >
      <GovernanceLines lines={[`${row.definition_digest.slice(0, 12)}…`, status()]} />
    </Box>
  );
}

/** What the confirmation shows: the approver decides on the pinned definition and the external identity. */
function identityDetails(row: AgentIdentityBinding): readonly string[] {
  return [
    identityName(row),
    identityModeLabel(row.mode),
    row.external_agent_identity_id === null
      ? ''
      : t('pages.admin.agentIdentities.detail.external', 'External identity: {{id}}', {
          id: row.external_agent_identity_id,
        }),
    row.workload_identity,
    t('pages.admin.agentIdentities.detail.digest', 'Definition digest: {{digest}}', { digest: row.definition_digest }),
  ];
}

function columns(onAction: (pending: Pending) => void): readonly GridTableColumn<AgentIdentityBinding>[] {
  return [
    {
      field: 'agent',
      label: t('pages.admin.agentIdentities.column.agent', 'Agent'),
      width: 'minmax(12rem, 1.5fr)',
      render: (row) => <AgentCell row={row} />,
    },
    {
      field: 'identity',
      label: t('pages.admin.agentIdentities.column.identity', 'Identity'),
      width: 'minmax(12rem, 1.5fr)',
      render: (row) => (
        <GovernanceLines
          lines={[identityModeLabel(row.mode), row.external_agent_identity_id ?? '', row.workload_identity]}
        />
      ),
    },
    {
      field: 'definition',
      label: t('pages.admin.agentIdentities.column.definition', 'Definition'),
      width: 'minmax(12rem, 1.5fr)',
      render: (row) => <DefinitionCell row={row} />,
    },
    {
      field: 'state',
      label: t('pages.admin.agentGovernance.column.state', 'State'),
      width: '11rem',
      render: (row) => <GovernanceStateChip state={row.state} />,
    },
    {
      field: 'people',
      label: t('pages.admin.agentGovernance.column.people', 'Proposed and approved'),
      width: 'minmax(10rem, 1fr)',
      render: (row) => <GovernancePeople proposer={row.proposed_by} approver={row.approved_by} />,
    },
    {
      field: 'updated',
      label: t('pages.admin.agentGovernance.column.updated', 'Last change'),
      width: '11rem',
      render: (row) => governanceTime(row.updated_at),
    },
    {
      field: 'actions',
      label: t('pages.admin.agentGovernance.column.actions', 'Actions'),
      width: 'minmax(16rem, 1fr)',
      align: 'right',
      render: (row) => (
        <GovernanceRowActions
          stem={STEM}
          id={row.id}
          state={row.state}
          proposer={row.proposed_by}
          repin={canRepin(row)}
          onAction={(action) => onAction({ action, row })}
        />
      ),
    },
  ];
}

function confirmCopy(action: GovernanceAction): { readonly title: string; readonly body: string } {
  switch (action) {
    case 'approve':
      return {
        title: t('pages.admin.agentIdentities.confirm.approve.title', 'Approve this agent identity?'),
        body: t(
          'pages.admin.agentIdentities.confirm.approve.body',
          'New governed runs of this agent version can act with this identity. Mandates that were suspended with it stay suspended until each one is approved again.',
        ),
      };
    case 'suspend':
      return {
        title: t('pages.admin.agentIdentities.confirm.suspend.title', 'Suspend this agent identity?'),
        body: t(
          'pages.admin.agentIdentities.confirm.suspend.body',
          'New runs get no agent identity, and runs that use it stop at their next check. Its active mandates are suspended too, and each one needs a new approval. Its grants do not work while it is suspended.',
        ),
      };
    case 'revoke':
      return {
        title: t('pages.admin.agentIdentities.confirm.revoke.title', 'Revoke this agent identity?'),
        body: t(
          'pages.admin.agentIdentities.confirm.revoke.body',
          'This is final. Runs that use the identity stop at their next check, its mandates are revoked, and its grants no longer work. To use the agent version again, create and approve a new identity.',
        ),
      };
    case 'repin':
      return {
        title: t('pages.admin.agentIdentities.confirm.repin.title', 'Re-pin to the current definition?'),
        body: t(
          'pages.admin.agentIdentities.confirm.repin.body',
          'The identity is pinned to the definition as it is stored now and waits for approval again. You become its proposer, so a different administrator must approve it. Until then its runs have no agent identity.',
        ),
      };
  }
}

export function AdminAgentIdentities(): ReactNode {
  return (
    <AdminWritable itemId={ADMIN_ITEM.agentRegistry}>
      <AgentIdentitiesPage />
    </AdminWritable>
  );
}

function AgentIdentitiesPage(): ReactNode {
  const access = useAdminWritable(ADMIN_ITEM.agentRegistry);
  const [filter, setFilter] = useState<GovernanceFilter>({ projectId: undefined, state: '' });
  const [creating, setCreating] = useState(false);
  const [pending, setPending] = useState<Pending>();
  const list = useAgentIdentities(filter);
  const create = access.guard(useCreateAgentIdentity());
  const act = access.guard(useAgentIdentityAction());

  const open = (next: Pending): void => {
    act.reset();
    setPending(next);
  };
  const createLabel = t('pages.admin.agentIdentities.create', 'Create agent identity');
  return (
    <PageFrame>
      <PageHeader
        title={t('pages.admin.nav.agentIdentities', 'Agent identities')}
        subtitle={t(
          'pages.admin.agentIdentities.subtitle',
          'An agent identity lets one agent version act with its own authority in governed runs. A second administrator approves it.',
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
        label={t('pages.admin.nav.agentIdentities', 'Agent identities')}
        query={list}
        columns={columns(open)}
        emptyMessage={t('pages.admin.agentIdentities.empty', 'No agent identities match.')}
        forbiddenMessage={t(
          'pages.admin.agentIdentities.forbidden',
          'Your roles do not let you read agent identities. You need the right to manage or approve them.',
        )}
      />
      {creating ? (
        <AgentIdentityCreateDialog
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
          target={identityDetails(pending.row)}
          busy={act.isPending}
          error={act.error}
          onClose={() => setPending(undefined)}
          onConfirm={() => act.mutate(pending, { onSuccess: () => setPending(undefined) })}
        />
      )}
    </PageFrame>
  );
}
