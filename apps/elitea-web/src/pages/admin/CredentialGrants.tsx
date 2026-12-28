/**
 * Console › Agent registry › Grants (ADR-0039, issue 4133): the credential use
 * grants of one project. A grant lets one agent identity use one credential,
 * through one toolkit, against one target, for the operations it names.
 *
 * The routes are per project and check `models.credentials.governed.manage`
 * or `.approve` IN that project, which no role holds by default, so the page
 * asks for the project first and the server decides each call. A grant holds
 * references only: no value of a credential is ever read here.
 */
import { useState, type ReactNode } from 'react';

import Button from '@mui/material/Button';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import type { GridTableColumn } from '@/shared/ui/grid-table';
import { PageFrame, PageHeader } from '@/shared/ui/page-frame';

import {
  choiceLimitNote,
  GovernanceConfirm,
  GovernanceFilters,
  GovernanceLines,
  GovernanceList,
  GovernancePeople,
  GovernanceRowActions,
  GovernanceStateChip,
} from './AgentGovernanceParts';
import { ItemTabsHere } from './AdminItemTabs';
import { AdminViewOnlyNotice, AdminWritable, AdminWriteControl } from './AdminWritable';
import { capabilityLabel, identityName, obligationLabel, referenceName } from './agentGovernanceCopy';
import { GOVERNANCE_STATES, governanceTime } from './agentGovernanceModel';
import {
  useAgentIdentities,
  useCredentialGrantAction,
  useCredentialGrants,
  useCredentialReferenceChoices,
  useProposeCredentialGrant,
  type CredentialUseGrant,
  type CredentialUseGrantCreate,
  type GovernanceAction,
  type GovernanceFilter,
} from './api/adminAgentGovernanceApi';
import { ADMIN_ITEM } from './adminItemIds';
import { useAdminWritable } from './adminWriteAccess';
import { CredentialGrantDialog } from './CredentialGrantDialog';
import type { ProjectId } from '@elitea/client-core/ids';

const STEM = 'credential-grants';

type GrantAction = Exclude<GovernanceAction, 'repin'>;

interface Pending {
  readonly action: GrantAction;
  readonly row: CredentialUseGrant;
}

/** What the grant allows, one line each: the row and the confirmation show the same. */
function grantScope(row: CredentialUseGrant): readonly string[] {
  return [
    row.operation_scopes.join(', '),
    row.capabilities.map(capabilityLabel).join(', '),
    row.resource_scopes.length === 0
      ? t('pages.admin.credentialGrants.allResources', 'Every resource of the target')
      : row.resource_scopes.join(', '),
    row.obligations.map(obligationLabel).join(', '),
  ];
}

function grantEnd(row: CredentialUseGrant): string {
  return row.expires_at === null
    ? t('pages.admin.credentialGrants.noExpiry', 'No end date')
    : governanceTime(row.expires_at);
}

function grantDetails(row: CredentialUseGrant): readonly string[] {
  return [
    t('pages.admin.credentialGrants.detail.where', 'Project {{project}}, toolkit {{toolkit}}', {
      project: row.tenant_project_id,
      toolkit: row.toolkit_id,
    }),
    ...grantScope(row),
    t('pages.admin.agentGovernance.detail.until', 'Valid until: {{time}}', { time: grantEnd(row) }),
    t('pages.admin.agentGovernance.detail.identity', 'Agent identity: {{id}}', { id: row.agent_binding_id }),
    t('pages.admin.credentialGrants.detail.reference', 'Credential reference: {{id}}', {
      id: row.credential_reference_id,
    }),
  ];
}

function columns(onAction: (pending: Pending) => void): readonly GridTableColumn<CredentialUseGrant>[] {
  return [
    {
      field: 'identity',
      label: t('pages.admin.credentialGrants.column.identity', 'Agent identity and toolkit'),
      width: 'minmax(14rem, 1.5fr)',
      render: (row) => (
        <GovernanceLines
          lines={[
            t('pages.admin.credentialGrants.toolkit', 'Toolkit {{toolkit}}', { toolkit: row.toolkit_id }),
            row.agent_binding_id,
          ]}
        />
      ),
    },
    {
      field: 'operations',
      label: t('pages.admin.credentialGrants.column.operations', 'Allowed operations'),
      width: 'minmax(14rem, 1.5fr)',
      render: (row) => <GovernanceLines lines={grantScope(row)} />,
    },
    {
      field: 'state',
      label: t('pages.admin.agentGovernance.column.state', 'State'),
      width: '11rem',
      render: (row) => <GovernanceStateChip state={row.state} />,
    },
    {
      field: 'expires',
      label: t('pages.admin.agentGovernance.column.validUntil', 'Valid until'),
      width: '11rem',
      render: grantEnd,
    },
    {
      field: 'people',
      label: t('pages.admin.agentGovernance.column.people', 'Proposed and approved'),
      width: 'minmax(10rem, 1fr)',
      render: (row) => <GovernancePeople proposer={row.proposed_by} approver={row.approved_by} />,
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
          proposer={row.proposed_by}
          onAction={(action) => {
            if (action !== 'repin') onAction({ action, row });
          }}
        />
      ),
    },
  ];
}

function confirmCopy(action: GrantAction): { readonly title: string; readonly body: string } {
  switch (action) {
    case 'approve':
      return {
        title: t('pages.admin.credentialGrants.confirm.approve.title', 'Approve this grant?'),
        body: t(
          'pages.admin.credentialGrants.confirm.approve.body',
          'The agent identity can use the credential for the operations the grant names, until the grant ends or you stop it.',
        ),
      };
    case 'suspend':
      return {
        title: t('pages.admin.credentialGrants.confirm.suspend.title', 'Suspend this grant?'),
        body: t(
          'pages.admin.credentialGrants.confirm.suspend.body',
          'The agent identity cannot use the credential through this grant from its next use. A new approval starts the grant again.',
        ),
      };
    case 'revoke':
      return {
        title: t('pages.admin.credentialGrants.confirm.revoke.title', 'Revoke this grant?'),
        body: t(
          'pages.admin.credentialGrants.confirm.revoke.body',
          'This is final. The agent identity cannot use the credential through this grant from its next use. To allow it again, create and approve a new grant.',
        ),
      };
  }
}

export function AdminCredentialGrants(): ReactNode {
  return (
    <AdminWritable itemId={ADMIN_ITEM.agentRegistry}>
      <CredentialGrantsPage />
    </AdminWritable>
  );
}

/** The form with the project's identities and references; both load only while it is open. */
function GrantForm({
  projectId,
  busy,
  error,
  onClose,
  onCreate,
}: {
  readonly projectId: ProjectId;
  readonly busy: boolean;
  readonly error: Error | null;
  readonly onClose: () => void;
  readonly onCreate: (body: CredentialUseGrantCreate) => void;
}): ReactNode {
  const identities = useAgentIdentities({ projectId, state: '' });
  const references = useCredentialReferenceChoices(projectId);
  return (
    <CredentialGrantDialog
      projectId={projectId}
      identityNote={choiceLimitNote(identities.data?.length ?? 0)}
      referenceNote={choiceLimitNote(references.data?.length ?? 0)}
      identities={(identities.data ?? [])
        .filter((row) => row.state !== 'revoked')
        .map((row) => ({ id: row.id, label: identityName(row) }))}
      references={(references.data ?? [])
        .filter((row) => row.state !== 'retired')
        .map((row) => ({ id: row.id, label: referenceName(row), target: row.target_binding_id }))}
      loadFailed={identities.error !== null || references.error !== null}
      busy={busy}
      error={error}
      onClose={onClose}
      onCreate={onCreate}
    />
  );
}

function CredentialGrantsPage(): ReactNode {
  const access = useAdminWritable(ADMIN_ITEM.agentRegistry);
  const [filter, setFilter] = useState<GovernanceFilter>({ projectId: undefined, state: '' });
  const [creating, setCreating] = useState(false);
  const [pending, setPending] = useState<Pending>();
  const list = useCredentialGrants(filter);
  const create = access.guard(useProposeCredentialGrant());
  const act = access.guard(useCredentialGrantAction());
  const { projectId } = filter;

  const open = (next: Pending): void => {
    act.reset();
    setPending(next);
  };
  const createLabel = t('pages.admin.credentialGrants.create', 'Create grant');
  return (
    <PageFrame>
      <PageHeader
        title={t('pages.admin.nav.credentialGrants', 'Grants')}
        subtitle={t(
          'pages.admin.credentialGrants.subtitle',
          'A grant lets one agent identity use one credential, through one toolkit, for the operations it names. A second person approves it.',
        )}
        actions={
          <AdminWriteControl label={createLabel}>
            {(disabled) => (
              <Button
                variant="contained"
                disabled={disabled || projectId === undefined || list.error !== null}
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
      <GovernanceFilters stem={STEM} filter={filter} states={GOVERNANCE_STATES} projectRequired onChange={setFilter} />
      {projectId === undefined ? (
        <Typography variant="bodyMedium" sx={{ color: 'role.textMuted' }} data-testid={`${STEM}-choose-project`}>
          {t(
            'pages.admin.credentialGrants.chooseProject',
            'Grants belong to a project. Enter a project id to see its grants.',
          )}
        </Typography>
      ) : null}
      <GovernanceList
        stem={STEM}
        label={t('pages.admin.nav.credentialGrants', 'Grants')}
        query={list}
        columns={columns(open)}
        emptyMessage={t('pages.admin.credentialGrants.empty', 'No grants match in this project.')}
        forbiddenMessage={t(
          'pages.admin.credentialGrants.forbidden',
          'You cannot read the grants of this project. You need the right to manage or approve governed credentials in the project. No role has it by default.',
        )}
      />
      {creating && projectId !== undefined ? (
        <GrantForm
          projectId={projectId}
          busy={create.isPending}
          error={create.error}
          onClose={() => setCreating(false)}
          onCreate={(body) => create.mutate({ projectId, body }, { onSuccess: () => setCreating(false) })}
        />
      ) : null}
      {pending === undefined ? null : (
        <GovernanceConfirm
          stem={STEM}
          action={pending.action}
          {...confirmCopy(pending.action)}
          target={grantDetails(pending.row)}
          busy={act.isPending}
          error={act.error}
          onClose={() => setPending(undefined)}
          onConfirm={() => act.mutate(pending, { onSuccess: () => setPending(undefined) })}
        />
      )}
    </PageFrame>
  );
}
