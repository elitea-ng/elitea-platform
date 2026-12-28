/**
 * The create form of a mandate (issue 4133): the project, the agent identity,
 * whether the agent acts for itself or for a user, the operations, and the
 * end date the server requires. The policy's longest lifetime is not in the
 * API, so a date past it is the server's refusal, shown in the form.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import MenuItem from '@mui/material/MenuItem';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal/BaseModal';
import { ShortIds } from '@/shared/ui/IdText';

import { choiceLimitNote } from './AgentGovernanceParts';
import { MANDATE_KINDS, identityName, mandateKindLabel } from './agentGovernanceCopy';
import { futureInstant, objectIdText, scopeList, scopesFit } from './agentGovernanceModel';
import { GovernanceChoicePicker } from './GovernanceChoicePicker';
import { useAgentIdentities, type MandateCreate } from './api/adminAgentGovernanceApi';
import type { GovernanceChoice } from './api/governanceChoicesApi';
import type { ProjectId } from '@elitea/client-core/ids';

interface MandateForm {
  readonly project: GovernanceChoice | null;
  readonly identity: string;
  readonly kind: string;
  readonly user: string;
  readonly operations: string;
  readonly resources: string;
  readonly starts: string;
  readonly expires: string;
}

/** The start as the request takes it: absent means now. `null` is a value the form refuses. */
function startField(form: MandateForm, expires: string): { not_before?: string } | null {
  if (form.starts === '') return {};
  const at = Date.parse(form.starts);
  return Number.isNaN(at) || at >= Date.parse(expires) ? null : { not_before: new Date(at).toISOString() };
}

/** The user a delegated mandate names; an autonomous one names none. `null` is a value the form refuses. */
function subjectField(form: MandateForm): { subject_user_id?: string } | null {
  if (form.kind !== 'delegated_background') return {};
  const user = objectIdText(form.user);
  return user === undefined ? null : { subject_user_id: user };
}

function mandateBody(form: MandateForm): MandateCreate | undefined {
  const project = form.project === null ? undefined : objectIdText(form.project.id);
  const operations = scopeList(form.operations);
  const resources = scopeList(form.resources);
  const expires = futureInstant(form.expires);
  if (project === undefined || form.identity === '' || expires === undefined) return undefined;
  if (operations.length === 0 || !scopesFit(operations) || !scopesFit(resources)) return undefined;
  const subject = subjectField(form);
  const start = startField(form, expires);
  if (subject === null || start === null) return undefined;
  return {
    tenant_project_id: project,
    kind: form.kind,
    agent_binding_id: form.identity,
    ...subject,
    operation_scopes: operations,
    ...(resources.length === 0 ? {} : { resource_scopes: resources }),
    ...start,
    expires_at: expires,
  };
}

interface PartProps {
  readonly form: MandateForm;
  readonly onChange: (patch: Partial<MandateForm>) => void;
}

/** The project and its agent identities: a mandate names one that is not revoked. */
function IdentityFields({ form, onChange }: PartProps): ReactNode {
  const projectId = form.project === null ? undefined : objectIdText(form.project.id);
  const identities = useAgentIdentities({ projectId, state: '' }, projectId !== undefined);
  const choices = (identities.data ?? []).filter((row) => row.state !== 'revoked');
  const helper = (): string | undefined => {
    if (projectId === undefined) return t('pages.admin.agentGovernance.picker.chooseProject', 'Choose the project first.');
    if (identities.error !== null) return t('pages.admin.agentMandates.field.identityError', 'The agent identities could not be loaded.');
    if (identities.data !== undefined && choices.length === 0) {
      return t('pages.admin.credentialGrants.field.identityEmpty', 'This project has no agent identity to choose.');
    }
    return choiceLimitNote(identities.data?.length ?? 0);
  };
  return (
    <>
      <GovernanceChoicePicker
        source={{ kind: 'project' }}
        value={form.project}
        testId="agent-mandate-project"
        label={t('pages.admin.agentGovernance.filter.projectName', 'Project')}
        onChange={(project) => onChange({ project, identity: '' })}
      />
      <TextField
        select
        required
        size="small"
        fullWidth
        value={form.identity}
        error={identities.error !== null}
        label={t('pages.admin.credentialGrants.field.identity', 'Agent identity')}
        helperText={helper()}
        onChange={(event) => onChange({ identity: event.target.value })}
        slotProps={{ htmlInput: { 'data-testid': 'agent-mandate-identity' } }}
      >
        {choices.map((row) => (
          <MenuItem key={row.id} value={row.id}>
            <ShortIds text={identityName(row)} />
          </MenuItem>
        ))}
      </TextField>
    </>
  );
}

function AuthorityFields({ form, onChange }: PartProps): ReactNode {
  return (
    <>
      <TextField
        select
        size="small"
        fullWidth
        value={form.kind}
        label={t('pages.admin.agentMandates.field.kind', 'The agent acts')}
        onChange={(event) => onChange({ kind: event.target.value })}
        slotProps={{ htmlInput: { 'data-testid': 'agent-mandate-kind' } }}
      >
        {MANDATE_KINDS.map((kind) => (
          <MenuItem key={kind} value={kind}>
            {mandateKindLabel(kind)}
          </MenuItem>
        ))}
      </TextField>
      {form.kind === 'delegated_background' ? (
        <TextField
          required
          size="small"
          fullWidth
          value={form.user}
          error={form.user.trim() !== '' && objectIdText(form.user) === undefined}
          label={t('pages.admin.agentMandates.field.user', 'User id')}
          onChange={(event) => onChange({ user: event.target.value })}
          slotProps={{ htmlInput: { inputMode: 'numeric', 'data-testid': 'agent-mandate-user' } }}
        />
      ) : null}
    </>
  );
}

function ScopeFields({ form, onChange }: PartProps): ReactNode {
  return (
    <>
      <TextField
        required
        multiline
        minRows={2}
        size="small"
        fullWidth
        value={form.operations}
        error={!scopesFit(scopeList(form.operations))}
        label={t('pages.admin.agentMandates.field.operations', 'Allowed operations')}
        helperText={t('pages.admin.agentMandates.field.operationsHelp', 'One per line. For example: jira.issue.read')}
        onChange={(event) => onChange({ operations: event.target.value })}
        slotProps={{ htmlInput: { 'data-testid': 'agent-mandate-operations' } }}
      />
      <TextField
        multiline
        minRows={2}
        size="small"
        fullWidth
        value={form.resources}
        error={!scopesFit(scopeList(form.resources))}
        label={t('pages.admin.agentGovernance.field.resources', 'Resources')}
        helperText={t('pages.admin.agentMandates.field.resourcesHelp', 'One per line. Empty: the mandate does not narrow resources.')}
        onChange={(event) => onChange({ resources: event.target.value })}
        slotProps={{ htmlInput: { 'data-testid': 'agent-mandate-resources' } }}
      />
    </>
  );
}

function ValidityFields({ form, onChange }: PartProps): ReactNode {
  const startsLate = form.starts !== '' && form.expires !== '' && Date.parse(form.starts) >= Date.parse(form.expires);
  return (
    <>
      <TextField
        type="datetime-local"
        size="small"
        fullWidth
        value={form.starts}
        label={t('pages.admin.agentMandates.field.starts', 'Valid from')}
        error={startsLate}
        helperText={
          startsLate
            ? t('pages.admin.agentMandates.field.startsLate', 'The start must be before the end.')
            : t('pages.admin.agentMandates.field.startsHelp', 'Your local time. Empty: from now.')
        }
        onChange={(event) => onChange({ starts: event.target.value })}
        slotProps={{ inputLabel: { shrink: true }, htmlInput: { 'data-testid': 'agent-mandate-starts' } }}
      />
      <TextField
        required
        type="datetime-local"
        size="small"
        fullWidth
        value={form.expires}
        error={form.expires !== '' && futureInstant(form.expires) === undefined}
        label={t('pages.admin.agentGovernance.column.validUntil', 'Valid until')}
        helperText={t('pages.admin.agentMandates.field.expiresHelp', 'Your local time. The security policy limits how long a mandate can last.')}
        onChange={(event) => onChange({ expires: event.target.value })}
        slotProps={{ inputLabel: { shrink: true }, htmlInput: { 'data-testid': 'agent-mandate-expires' } }}
      />
    </>
  );
}

export interface AgentMandateDialogProps {
  /** The project the list is narrowed to, as the form's start value. */
  readonly projectId: ProjectId | undefined;
  readonly busy: boolean;
  readonly error: Error | null;
  readonly onClose: () => void;
  readonly onCreate: (body: MandateCreate) => void;
}

export function AgentMandateDialog({ projectId, busy, error, onClose, onCreate }: AgentMandateDialogProps): ReactNode {
  const [form, setForm] = useState<MandateForm>({
    // The project the list is narrowed to, shown by its id until a search names it.
    project: projectId === undefined ? null : { id: String(projectId), name: '' },
    identity: '',
    kind: MANDATE_KINDS[0],
    user: '',
    operations: '',
    resources: '',
    starts: '',
    expires: '',
  });
  const set = (patch: Partial<MandateForm>): void => setForm((current) => ({ ...current, ...patch }));
  const body = mandateBody(form);
  return (
    <BaseModal
      open
      variant="complex"
      data-testid="agent-mandate-create"
      title={t('pages.admin.agentMandates.create', 'Create mandate')}
      // Open until the answer is in: a refusal must not go unseen.
      onClose={() => {
        if (!busy) onClose();
      }}
      header={{ closeDisabled: busy }}
      onConfirm={() => {
        if (body !== undefined) onCreate(body);
      }}
      actions={{ confirmText: t('pages.admin.agentGovernance.propose', 'Send for approval'), confirming: busy, confirmDisabled: body === undefined }}
      content={
        <Stack spacing={2} sx={{ pt: 2 }}>
          <IdentityFields form={form} onChange={set} />
          <AuthorityFields form={form} onChange={set} />
          <ScopeFields form={form} onChange={set} />
          <ValidityFields form={form} onChange={set} />
          {error === null ? null : (
            <Alert severity="error" data-testid="agent-mandate-create-error">
              {serverErrorMessage(error, t('pages.admin.agentMandates.createError', 'The mandate was not created.'))}
            </Alert>
          )}
        </Stack>
      }
    />
  );
}
