/**
 * The create form of an agent identity (issue 4133): the project, agent and
 * version by number, the mode, the external identity and the digest of the
 * version's definition.
 *
 * The digest is typed: no route gives the digest of a version that has no
 * binding yet, and the contract has no agent or version names for the console
 * to choose from. The server takes a digest that is not the version's own and
 * then gives its runs no identity, so the form says where the value comes
 * from, and the list marks a mismatch.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import MenuItem from '@mui/material/MenuItem';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal/BaseModal';

import { choiceLimitNote } from './AgentGovernanceParts';
import { IDENTITY_MODES, externalIdentityName, identityModeLabel } from './agentGovernanceCopy';
import { definitionDigest, positiveId } from './agentGovernanceModel';
import {
  useExternalIdentityChoices,
  type AgentIdentityBindingCreate,
  type ExternalAgentIdentity,
} from './api/adminAgentGovernanceApi';

interface IdentityForm {
  readonly project: string;
  readonly agent: string;
  readonly version: string;
  readonly mode: string;
  readonly external: string;
  readonly workload: string;
  readonly digest: string;
}

/** An external identity that an approval accepts, of the chosen mode. */
function isUsable(row: ExternalAgentIdentity, mode: string): boolean {
  return row.mode === mode && (row.state === 'active' || row.state === 'pending_activation');
}

function identityBody(form: IdentityForm): AgentIdentityBindingCreate | undefined {
  const project = positiveId(form.project);
  const agent = positiveId(form.agent);
  const version = positiveId(form.version);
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
  readonly numeric?: boolean;
  readonly onChange: (value: string) => void;
}

function Field({ value, label, testId, helper, numeric = false, onChange }: FieldProps): ReactNode {
  return (
    <TextField
      size="small"
      fullWidth
      required
      value={value}
      label={label}
      helperText={helper}
      error={numeric && value.trim() !== '' && positiveId(value) === undefined}
      onChange={(event) => onChange(event.target.value)}
      slotProps={{ htmlInput: { inputMode: numeric ? 'numeric' : 'text', 'data-testid': testId } }}
    />
  );
}

export interface AgentIdentityCreateDialogProps {
  /** The project the list is narrowed to, as the form's start value. */
  readonly projectId: number | undefined;
  readonly busy: boolean;
  readonly error: Error | null;
  readonly onClose: () => void;
  readonly onCreate: (body: AgentIdentityBindingCreate) => void;
}

function ExternalIdentityField({ form, onChange }: { readonly form: IdentityForm; readonly onChange: (external: string) => void }): ReactNode {
  const choices = useExternalIdentityChoices(positiveId(form.project), positiveId(form.agent));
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

export function AgentIdentityCreateDialog({ projectId, busy, error, onClose, onCreate }: AgentIdentityCreateDialogProps): ReactNode {
  const [form, setForm] = useState<IdentityForm>({
    project: projectId === undefined ? '' : String(projectId),
    agent: '',
    version: '',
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
        <Stack spacing={2}>
          <Field numeric value={form.project} testId="agent-identity-project" label={t('pages.admin.agentGovernance.filter.project', 'Project id')} onChange={(project) => set({ project, external: '' })} />
          <Field numeric value={form.agent} testId="agent-identity-agent" label={t('pages.admin.agentIdentities.field.agent', 'Agent id')} onChange={(agent) => set({ agent, external: '' })} />
          <Field numeric value={form.version} testId="agent-identity-version" label={t('pages.admin.agentIdentities.field.version', 'Agent version id')} onChange={(version) => set({ version })} />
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
          <Field
            value={form.digest}
            testId="agent-identity-digest"
            label={t('pages.admin.agentIdentities.field.digest', 'Definition digest')}
            helper={t(
              'pages.admin.agentIdentities.field.digestHelp',
              'The SHA-256 of the version’s definition, 64 hex characters. A run of the version records it as source_definition_sha256. If it does not match, the list marks the identity and you can re-pin it.',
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
