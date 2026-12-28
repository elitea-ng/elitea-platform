/**
 * The create form of an agent identity (issue 4133): the project, agent and
 * version chosen by name, the mode, the external identity and the digest of the
 * version's definition.
 *
 * "Fill from the agent version" reads the digest of the stored definition
 * (`GET /console/agent_identities/definition_digest`), so a person does not have
 * to compute it. The three are chosen by name with a search; the agents and
 * versions listed are those of the project and agent above them. The server takes a digest
 * that is not the version's own and then gives its runs no identity, so the
 * list marks a mismatch.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Button from '@mui/material/Button';
import MenuItem from '@mui/material/MenuItem';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal/BaseModal';

import { GovernanceChoicePicker } from './GovernanceChoicePicker';
import type { GovernanceChoice } from './api/governanceChoicesApi';
import { fetchDefinitionDigest } from './api/credentialGovernanceApi';
import { choiceLimitNote } from './AgentGovernanceParts';
import { IDENTITY_MODES, externalIdentityName, identityModeLabel } from './agentGovernanceCopy';
import { definitionDigest, objectIdText } from './agentGovernanceModel';
import {
  useExternalIdentityChoices,
  type AgentIdentityBindingCreate,
  type ExternalAgentIdentity,
} from './api/adminAgentGovernanceApi';
import type { ProjectId } from '@elitea/client-core/ids';

interface IdentityForm {
  readonly project: GovernanceChoice | null;
  readonly agent: GovernanceChoice | null;
  readonly version: GovernanceChoice | null;
  readonly mode: string;
  readonly external: string;
  readonly workload: string;
  readonly digest: string;
}

/** An external identity that an approval accepts, of the chosen mode. */
function isUsable(row: ExternalAgentIdentity, mode: string): boolean {
  return row.mode === mode && (row.state === 'active' || row.state === 'pending_activation');
}

/** The id of a chosen row, when it is an object id. */
function chosenId(choice: GovernanceChoice | null): string | undefined {
  return choice === null ? undefined : objectIdText(choice.id);
}

function identityBody(form: IdentityForm): AgentIdentityBindingCreate | undefined {
  const project = chosenId(form.project);
  const agent = chosenId(form.agent);
  const version = chosenId(form.version);
  const digest = definitionDigest(form.digest);
  if (project === undefined || agent === undefined || version === undefined || digest === undefined) return undefined;
  // An approval needs one in every mode, and it cannot be added to a stored record.
  if (form.external === '') return undefined;
  const runtime = form.mode === 'runtime_domain_binding';
  if (runtime && !form.workload.trim().startsWith('spiffe://')) return undefined;
  return {
    tenant_project_id: project,
    application_id: agent,
    application_version_id: version,
    definition_digest: digest,
    mode: form.mode,
    external_agent_identity_id: form.external,
    ...(runtime ? { workload_identity: form.workload.trim() } : {}),
  };
}

interface FieldProps {
  readonly value: string;
  readonly label: string;
  readonly testId: string;
  readonly helper?: string;
  readonly onChange: (value: string) => void;
}

function Field({ value, label, testId, helper, onChange }: FieldProps): ReactNode {
  return (
    <TextField
      size="small"
      fullWidth
      required
      value={value}
      label={label}
      helperText={helper}
      onChange={(event) => onChange(event.target.value)}
      slotProps={{ htmlInput: { inputMode: 'text', 'data-testid': testId } }}
    />
  );
}

export interface AgentIdentityCreateDialogProps {
  /** The project the list is narrowed to, as the form's start value. */
  readonly projectId: ProjectId | undefined;
  readonly busy: boolean;
  readonly error: Error | null;
  readonly onClose: () => void;
  readonly onCreate: (body: AgentIdentityBindingCreate) => void;
}

function ExternalIdentityField({ form, onChange }: { readonly form: IdentityForm; readonly onChange: (external: string) => void }): ReactNode {
  const choices = useExternalIdentityChoices(chosenId(form.project), chosenId(form.agent));
  const usable = (choices.data ?? []).filter((row) => isUsable(row, form.mode));
  const helper = (): string => {
    if (choices.error !== null) return t('pages.admin.agentIdentities.field.externalError', 'The external identities could not be loaded.');
    if (choices.data !== undefined && usable.length === 0) {
      return t('pages.admin.agentIdentities.field.externalEmpty', 'This agent has no external identity of this kind that is active or awaits activation. Create it first.');
    }
    return (
      choiceLimitNote(choices.data?.length ?? 0) ??
      t('pages.admin.agentIdentities.field.externalHelp', 'Approval needs one, and you cannot add it later.')
    );
  };
  return (
    <TextField
      select
      required
      size="small"
      fullWidth
      value={form.external}
      label={t('pages.admin.agentIdentities.field.external', 'External identity')}
      helperText={helper()}
      error={choices.error !== null}
      onChange={(event) => onChange(event.target.value)}
      slotProps={{ htmlInput: { 'data-testid': 'agent-identity-external' } }}
    >
      {usable.map((row) => (
        <MenuItem key={row.id} value={row.id}>
          {externalIdentityName(row)}
        </MenuItem>
      ))}
    </TextField>
  );
}

/** The button that reads the digest of the typed version, and says when it cannot. */
function FillDigest({ form, onFilled }: { readonly form: IdentityForm; readonly onFilled: (digest: string) => void }): ReactNode {
  const [state, setState] = useState<'idle' | 'busy' | 'failed'>('idle');
  const project = chosenId(form.project);
  const agent = chosenId(form.agent);
  const version = chosenId(form.version);
  const ready = project !== undefined && agent !== undefined && version !== undefined;
  return (
    <Stack direction="row" spacing={1} sx={{ alignItems: 'center' }}>
      <Button
        size="small"
        variant="secondary"
        disabled={!ready || state === 'busy'}
        data-testid="agent-identity-fill-digest"
        onClick={() => {
          if (!ready) return;
          setState('busy');
          fetchDefinitionDigest(project, agent, version).then(
            (digest) => {
              setState('idle');
              onFilled(digest);
            },
            () => setState('failed'),
          );
        }}
      >
        {t('pages.admin.agentIdentities.field.fill', 'Fill from the agent version')}
      </Button>
      {state === 'failed' ? (
        <Alert severity="warning" data-testid="agent-identity-fill-failed">
          {t('pages.admin.agentIdentities.field.fillFailed', 'The version could not be read. Check the project, agent and version.')}
        </Alert>
      ) : null}
    </Stack>
  );
}

export function AgentIdentityCreateDialog({ projectId, busy, error, onClose, onCreate }: AgentIdentityCreateDialogProps): ReactNode {
  const [form, setForm] = useState<IdentityForm>({
    // The project the list is narrowed to, shown by its id until a search names it.
    project: projectId === undefined ? null : { id: String(projectId), name: '' },
    agent: null,
    version: null,
    mode: IDENTITY_MODES[0],
    external: '',
    workload: '',
    digest: '',
  });
  // The external identity belongs to one agent and one mode: a change of either clears it.
  const set = (patch: Partial<IdentityForm>): void => setForm((current) => ({ ...current, ...patch }));
  const body = identityBody(form);
  return (
    <BaseModal
      open
      variant="complex"
      data-testid="agent-identity-create"
      title={t('pages.admin.agentIdentities.create', 'Create agent identity')}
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
          <GovernanceChoicePicker
            source={{ kind: 'project' }}
            value={form.project}
            testId="agent-identity-project"
            label={t('pages.admin.agentGovernance.filter.projectName', 'Project')}
            onChange={(project) => set({ project, agent: null, version: null, external: '' })}
          />
          <GovernanceChoicePicker
            source={{ kind: 'agent', projectId: chosenId(form.project) }}
            value={form.agent}
            testId="agent-identity-agent"
            label={t('pages.admin.agentIdentities.field.agentName', 'Agent')}
            waitingFor={t('pages.admin.agentGovernance.picker.chooseProject', 'Choose the project first.')}
            onChange={(agent) => set({ agent, version: null, external: '' })}
          />
          <GovernanceChoicePicker
            source={{ kind: 'version', projectId: chosenId(form.project), applicationId: chosenId(form.agent) }}
            value={form.version}
            testId="agent-identity-version"
            label={t('pages.admin.agentIdentities.field.versionName', 'Agent version')}
            waitingFor={t('pages.admin.agentGovernance.picker.chooseAgent', 'Choose the agent first.')}
            onChange={(version) => set({ version })}
          />
          <TextField
            select
            size="small"
            fullWidth
            value={form.mode}
            label={t('pages.admin.agentIdentities.field.mode', 'Kind of identity')}
            onChange={(event) => set({ mode: event.target.value, external: '' })}
            slotProps={{ htmlInput: { 'data-testid': 'agent-identity-mode' } }}
          >
            {IDENTITY_MODES.map((mode) => (
              <MenuItem key={mode} value={mode}>
                {identityModeLabel(mode)}
              </MenuItem>
            ))}
          </TextField>
          <ExternalIdentityField form={form} onChange={(external) => set({ external })} />
          {form.mode === 'runtime_domain_binding' ? (
            <Field
              value={form.workload}
              testId="agent-identity-workload"
              label={t('pages.admin.agentIdentities.field.workload', 'Workload identity')}
              helper={t('pages.admin.agentIdentities.field.workloadHelp', 'The SPIFFE id of the runtime, starting with spiffe://')}
              onChange={(workload) => set({ workload })}
            />
          ) : null}
          <FillDigest form={form} onFilled={(digest) => set({ digest })} />
          <Field
            value={form.digest}
            testId="agent-identity-digest"
            label={t('pages.admin.agentIdentities.field.digest', 'Definition digest')}
            helper={t(
              'pages.admin.agentIdentities.field.digestHelp',
              'The SHA-256 of the version’s definition, 64 hex characters. Use Fill from the agent version, or paste it. If it does not match, the list marks the identity and you can re-pin it.',
            )}
            onChange={(digest) => set({ digest })}
          />
          {error === null ? null : (
            <Alert severity="error" data-testid="agent-identity-create-error">
              {serverErrorMessage(error, t('pages.admin.agentIdentities.createError', 'The agent identity was not created.'))}
            </Alert>
          )}
        </Stack>
      }
    />
  );
}
