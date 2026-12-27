/**
 * The create form of a credential use grant (issue 4133): one agent identity,
 * one toolkit and one credential reference, with what the grant allows. The
 * target is the reference's own, which the server requires, so it is not a
 * field. A credential is named by provider and target only.
 *
 * The approval obligation is not offered: the credential broker cannot fulfil
 * it, and denies every use of a grant that carries it.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import FormControlLabel from '@mui/material/FormControlLabel';
import FormGroup from '@mui/material/FormGroup';
import FormHelperText from '@mui/material/FormHelperText';
import MenuItem from '@mui/material/MenuItem';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';
import { BaseModal } from '@/shared/ui/BaseModal/BaseModal';
import { ShortIds } from '@/shared/ui/IdText';

import { GRANT_CAPABILITIES, capabilityLabel, obligationLabel } from './agentGovernanceCopy';
import { futureInstant, objectIdText, scopeList, scopesFit } from './agentGovernanceModel';
import { GovernanceChoicePicker } from './GovernanceChoicePicker';
import type { CredentialUseGrantCreate } from './api/adminAgentGovernanceApi';
import type { GovernanceChoice } from './api/governanceChoicesApi';
import type { ProjectId } from '@elitea/client-core/ids';

/** `provider.resource.verb`, the shape the server takes (for example `jira.issue.read`). */
const OPERATION_ID = /^[a-z0-9][a-z0-9_-]{0,63}(?:\.[a-z0-9][a-z0-9_-]{0,63}){2}$/;
/** The capabilities that go past using a credential: the form warns about them. */
const STRONG_CAPABILITIES: ReadonlySet<string> = new Set(['reveal', 'manage', 'approve']);
const AUDIT_OBLIGATION = 'audit.sync';

interface Choice {
  readonly id: string;
  readonly label: string;
}

export interface ReferenceChoice extends Choice {
  /** The target the reference is bound to: the grant must name the same one. */
  readonly target: string;
}

interface GrantForm {
  readonly identity: string;
  readonly toolkit: GovernanceChoice | null;
  readonly reference: string;
  readonly capabilities: readonly string[];
  readonly operations: string;
  readonly resources: string;
  readonly audit: boolean;
  readonly expires: string;
}

const EMPTY_FORM: GrantForm = {
  identity: '',
  toolkit: null,
  reference: '',
  capabilities: ['use'],
  operations: '',
  resources: '',
  audit: false,
  expires: '',
};

function operationsFit(text: string): boolean {
  const operations = scopeList(text);
  return scopesFit(operations) && operations.every((operation) => OPERATION_ID.test(operation));
}

function scopeFields(form: GrantForm): Pick<CredentialUseGrantCreate, 'operation_scopes' | 'resource_scopes'> | undefined {
  const operations = scopeList(form.operations);
  const resources = scopeList(form.resources);
  if (operations.length === 0 || !operationsFit(form.operations) || !scopesFit(resources)) return undefined;
  return { operation_scopes: operations, ...(resources.length === 0 ? {} : { resource_scopes: resources }) };
}

function grantBody(form: GrantForm, references: readonly ReferenceChoice[]): CredentialUseGrantCreate | undefined {
  const toolkit = form.toolkit === null ? undefined : objectIdText(form.toolkit.id);
  const reference = references.find((entry) => entry.id === form.reference);
  const scopes = scopeFields(form);
  const expires = futureInstant(form.expires);
  if (form.identity === '' || toolkit === undefined || reference === undefined || scopes === undefined) return undefined;
  if (form.capabilities.length === 0 || (form.expires !== '' && expires === undefined)) return undefined;
  return {
    agent_binding_id: form.identity,
    toolkit_id: toolkit,
    credential_reference_id: reference.id,
    target_binding_id: reference.target,
    capabilities: [...form.capabilities],
    ...scopes,
    ...(form.audit ? { obligations: [AUDIT_OBLIGATION] } : {}),
    ...(expires === undefined ? {} : { expires_at: expires }),
  };
}

function ChoiceField({ value, label, testId, choices, empty, note, onChange }: {
  readonly value: string;
  readonly label: string;
  readonly testId: string;
  readonly choices: readonly Choice[];
  readonly empty: string;
  readonly note: string | undefined;
  readonly onChange: (value: string) => void;
}): ReactNode {
  return (
    <TextField
      select
      required
      size="small"
      fullWidth
      value={value}
      label={label}
      helperText={choices.length === 0 ? empty : note}
      onChange={(event) => onChange(event.target.value)}
      slotProps={{ htmlInput: { 'data-testid': testId } }}
    >
      {choices.map((choice) => (
        <MenuItem key={choice.id} value={choice.id}>
          {choice.label}
        </MenuItem>
      ))}
    </TextField>
  );
}

function CapabilityField({ value, onChange }: { readonly value: readonly string[]; readonly onChange: (value: readonly string[]) => void }): ReactNode {
  return (
    <FormGroup row aria-label={t('pages.admin.credentialGrants.field.capabilities', 'What the grant allows')}>
      {GRANT_CAPABILITIES.map((capability) => (
        <FormControlLabel
          key={capability}
          label={capabilityLabel(capability)}
          control={
            <BaseCheckbox
              size="small"
              checked={value.includes(capability)}
              onChange={(event) =>
                onChange(GRANT_CAPABILITIES.filter((entry) => (entry === capability ? event.target.checked : value.includes(entry))))
              }
              slotProps={{ input: { 'data-testid': `credential-grant-capability-${capability}` } as object }}
            />
          }
        />
      ))}
      <FormHelperText sx={{ width: '100%' }}>
        {t('pages.admin.credentialGrants.field.capabilitiesHelp', 'One never implies another. A run needs Use.')}
      </FormHelperText>
    </FormGroup>
  );
}

function ScopeFields({ form, onChange }: { readonly form: GrantForm; readonly onChange: (patch: Partial<GrantForm>) => void }): ReactNode {
  return (
    <>
      <TextField
        required
        multiline
        minRows={2}
        size="small"
        fullWidth
        value={form.operations}
        error={!operationsFit(form.operations)}
        label={t('pages.admin.credentialGrants.field.operations', 'Allowed operations')}
        helperText={t('pages.admin.credentialGrants.field.operationsHelp', 'One per line, as provider.resource.verb. For example: jira.issue.read')}
        onChange={(event) => onChange({ operations: event.target.value })}
        slotProps={{ htmlInput: { 'data-testid': 'credential-grant-operations' } }}
      />
      <TextField
        multiline
        minRows={2}
        size="small"
        fullWidth
        value={form.resources}
        error={!scopesFit(scopeList(form.resources))}
        label={t('pages.admin.agentGovernance.field.resources', 'Resources')}
        helperText={t('pages.admin.credentialGrants.field.resourcesHelp', 'One per line. Empty: every resource of the target.')}
        onChange={(event) => onChange({ resources: event.target.value })}
        slotProps={{ htmlInput: { 'data-testid': 'credential-grant-resources' } }}
      />
    </>
  );
}

export interface CredentialGrantDialogProps {
  /** The project the grant is made in: shown, so it is never a surprise. */
  readonly projectId: ProjectId;
  /** That a choice list is cut, when it is. */
  readonly identityNote: string | undefined;
  readonly referenceNote: string | undefined;
  readonly identities: readonly Choice[];
  readonly references: readonly ReferenceChoice[];
  /** One of the two choice lists did not load. */
  readonly loadFailed: boolean;
  readonly busy: boolean;
  readonly error: Error | null;
  readonly onClose: () => void;
  readonly onCreate: (body: CredentialUseGrantCreate) => void;
}

export function CredentialGrantDialog({
  projectId,
  identityNote,
  referenceNote,
  identities,
  references,
  loadFailed,
  busy,
  error,
  onClose,
  onCreate,
}: CredentialGrantDialogProps): ReactNode {
  const [form, setForm] = useState(EMPTY_FORM);
  const set = (patch: Partial<GrantForm>): void => setForm((current) => ({ ...current, ...patch }));
  const body = grantBody(form, references);
  return (
    <BaseModal
      open
      variant="complex"
      data-testid="credential-grant-create"
      title={t('pages.admin.credentialGrants.create', 'Create grant')}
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
          <Typography variant="bodyMedium" data-testid="credential-grant-project">
            <ShortIds text={t('pages.admin.agentGovernance.project', 'Project {{project}}', { project: projectId })} />
          </Typography>
          {loadFailed ? (
            <Alert severity="error" data-testid="credential-grant-choices-error">
              {t('pages.admin.credentialGrants.choicesError', 'The agent identities or the credentials of this project could not be loaded. You need the right to manage or approve agent identities to choose from them.')}
            </Alert>
          ) : null}
          <ChoiceField
            value={form.identity}
            testId="credential-grant-identity"
            label={t('pages.admin.credentialGrants.field.identity', 'Agent identity')}
            choices={identities}
            empty={t('pages.admin.credentialGrants.field.identityEmpty', 'This project has no agent identity to choose.')}
            note={identityNote}
            onChange={(identity) => set({ identity })}
          />
          <GovernanceChoicePicker
            source={{ kind: 'toolkit', projectId: String(projectId) }}
            value={form.toolkit}
            testId="credential-grant-toolkit"
            label={t('pages.admin.credentialGrants.field.toolkitName', 'Toolkit')}
            onChange={(toolkit) => set({ toolkit })}
          />
          <ChoiceField
            value={form.reference}
            testId="credential-grant-reference"
            label={t('pages.admin.credentialGrants.field.reference', 'Credential')}
            choices={references}
            empty={t('pages.admin.credentialGrants.field.referenceEmpty', 'This project has no governed credential to choose.')}
            note={referenceNote}
            onChange={(reference) => set({ reference })}
          />
          <CapabilityField value={form.capabilities} onChange={(capabilities) => set({ capabilities })} />
          {form.capabilities.some((capability) => STRONG_CAPABILITIES.has(capability)) ? (
            <Alert severity="warning" data-testid="credential-grant-strong">
              {t('pages.admin.credentialGrants.strongCapability', 'Reveal, Manage and Approve give the agent identity more than the use of the credential. Choose them only if the agent needs them.')}
            </Alert>
          ) : null}
          <ScopeFields form={form} onChange={set} />
          <FormControlLabel
            label={obligationLabel(AUDIT_OBLIGATION)}
            control={
              <BaseCheckbox
                size="small"
                checked={form.audit}
                onChange={(event) => set({ audit: event.target.checked })}
                slotProps={{ input: { 'data-testid': 'credential-grant-audit' } as object }}
              />
            }
          />
          <TextField
            type="datetime-local"
            size="small"
            fullWidth
            value={form.expires}
            error={form.expires !== '' && futureInstant(form.expires) === undefined}
            label={t('pages.admin.agentGovernance.column.validUntil', 'Valid until')}
            helperText={t('pages.admin.credentialGrants.field.expiresHelp', 'Your local time. Empty: the grant has no end date.')}
            onChange={(event) => set({ expires: event.target.value })}
            slotProps={{ inputLabel: { shrink: true }, htmlInput: { 'data-testid': 'credential-grant-expires' } }}
          />
          {error === null ? null : (
            <Alert severity="error" data-testid="credential-grant-create-error">
              {serverErrorMessage(error, t('pages.admin.credentialGrants.createError', 'The grant was not created.'))}
            </Alert>
          )}
        </Stack>
      }
    />
  );
}
