import type { ReactNode } from 'react';
import { useState } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import Typography from '@mui/material/Typography';

import type { CreateInboundWebhookRequest } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';
import { BaseModal } from '@/shared/ui/BaseModal';
import { InputBase } from '@/shared/ui/InputBase';
import { SingleSelect } from '@/shared/ui/SingleSelect';

import {
  EMPTY_DRAFT,
  approvalOptions,
  authModeOptions,
  draftProblem,
  draftToRequest,
  needsSigningToken,
  providerOptions,
  withProvider,
  type WebhookApprovalRule,
  type WebhookAuthMode,
  type WebhookDraft,
  type WebhookProvider,
  type WebhookTargetKind,
} from '../model/kinds';
import { WebhookError } from './WebhookError';

export interface CreateWebhookDialogProps {
  readonly kind: WebhookTargetKind;
  readonly busy: boolean;
  readonly error: unknown;
  readonly onCreate: (body: CreateInboundWebhookRequest) => void;
  readonly onClose: () => void;
}

const formSx = { display: 'flex', flexDirection: 'column', gap: 2, padding: 2 } as const;

function modeHint(draft: WebhookDraft): string {
  if (draft.provider === 'github') {
    return t('entities.inboundWebhook.create.hintGithub', 'GitHub signs the body with the secret and sends the digest in X-Hub-Signature-256. Put the secret in the repository’s webhook settings.');
  }
  if (draft.provider === 'gitlab' && draft.authMode === 'token') {
    return t('entities.inboundWebhook.create.hintGitlabToken', 'GitLab sends the secret as it is in X-Gitlab-Token. Paste the secret into the Secret token field of the GitLab webhook.');
  }
  if (draft.authMode === 'standard_webhooks_hmac') {
    return t('entities.inboundWebhook.create.hintStandard', 'The sender signs the id, the time and the body, and sends the signature in webhook-signature. Calls older than five minutes are refused.');
  }
  if (draft.authMode === 'hmac_sha256') {
    return t('entities.inboundWebhook.create.hintHmac', 'The sender signs the body with the secret and sends the hex digest in the header you name.');
  }
  return t('entities.inboundWebhook.create.hintToken', 'The sender sends the secret as a bearer token, in the Authorization header or as the token query value.');
}

function ModeFields({ draft, onChange }: { readonly draft: WebhookDraft; readonly onChange: (next: WebhookDraft) => void }): ReactNode {
  return (
    <>
      <SingleSelect
        id="inbound-webhook-provider"
        label={t('entities.inboundWebhook.create.provider', 'Sender')}
        value={draft.provider}
        options={providerOptions()}
        onChange={(value) => onChange(withProvider(draft, value as WebhookProvider))}
      />
      <SingleSelect
        id="inbound-webhook-auth-mode"
        label={t('entities.inboundWebhook.create.authMode', 'Authentication')}
        value={draft.authMode}
        options={authModeOptions(draft.provider)}
        onChange={(value) => onChange({ ...draft, authMode: value as WebhookAuthMode })}
      />
      <Typography variant="bodySmall" color="role.textMuted" data-testid="inbound-webhook-mode-hint">
        {modeHint(draft)}
      </Typography>
      {draft.provider === 'custom' && draft.authMode === 'hmac_sha256' && (
        <InputBase
          label={t('entities.inboundWebhook.create.header', 'Signature header')}
          value={draft.signatureHeader}
          onChange={(event) => onChange({ ...draft, signatureHeader: event.target.value })}
          slotProps={{ htmlInput: { 'data-testid': 'inbound-webhook-header' } }}
        />
      )}
      {needsSigningToken(draft.provider, draft.authMode) && (
        <InputBase
          label={t('entities.inboundWebhook.create.signingToken', 'GitLab signing token')}
          helperText={t('entities.inboundWebhook.create.signingTokenHelp', 'The platform cannot make a GitLab signing token. Paste the one from GitLab.')}
          type="password"
          value={draft.signingToken}
          onChange={(event) => onChange({ ...draft, signingToken: event.target.value })}
          slotProps={{ htmlInput: { 'data-testid': 'inbound-webhook-signing-token', autoComplete: 'off' } }}
        />
      )}
    </>
  );
}

function ControlFields({ draft, onChange }: { readonly draft: WebhookDraft; readonly onChange: (next: WebhookDraft) => void }): ReactNode {
  return (
    <>
      <InputBase
        label={t('entities.inboundWebhook.create.events', 'Events')}
        helperText={t('entities.inboundWebhook.create.eventsHelp', 'Event names, separated by commas. Leave empty to take every event.')}
        value={draft.events}
        onChange={(event) => onChange({ ...draft, events: event.target.value })}
        slotProps={{ htmlInput: { 'data-testid': 'inbound-webhook-events' } }}
      />
      <SingleSelect
        id="inbound-webhook-approval"
        label={t('entities.inboundWebhook.create.approval', 'When a step needs an approval')}
        value={draft.onApproval}
        options={approvalOptions()}
        onChange={(value) => onChange({ ...draft, onApproval: value as WebhookApprovalRule })}
      />
      <Typography variant="bodySmall" color="role.textMuted">
        {t('entities.inboundWebhook.create.approvalHelp', 'Nobody is there to approve a step of a run a webhook starts. A webhook run never approves a step by itself.')}
      </Typography>
      <FormControlLabel
        control={
          <BaseCheckbox
            checked={draft.allowVariableOverrides}
            onChange={(event) => onChange({ ...draft, allowVariableOverrides: event.target.checked })}
          />
        }
        label={t('entities.inboundWebhook.create.overrides', 'Let the caller change the variables of the run')}
      />
      {draft.allowVariableOverrides && (
        <Typography variant="bodySmall" color="role.warning" data-testid="inbound-webhook-overrides-warning">
          {t('entities.inboundWebhook.create.overridesWarning', 'Anyone with the secret can then change the variables, and so the instructions of the run.')}
        </Typography>
      )}
    </>
  );
}

/**
 * Makes a webhook: its name, who sends and how the call proves itself, then
 * the controls. The server answers with the address and the secret once;
 * the caller shows them.
 */
export function CreateWebhookDialog({ kind, busy, error, onCreate, onClose }: CreateWebhookDialogProps): ReactNode {
  const [draft, setDraft] = useState<WebhookDraft>(EMPTY_DRAFT);
  const problem = draftProblem(draft);
  return (
    <BaseModal
      open
      variant="simple"
      title={t('entities.inboundWebhook.create.title', 'Create webhook')}
      onClose={onClose}
      onConfirm={() => onCreate(draftToRequest(draft, kind))}
      actions={{ confirmText: t('entities.inboundWebhook.create.confirm', 'Create webhook'), confirmDisabled: problem !== undefined, confirming: busy }}
      data-testid="inbound-webhook-create-dialog"
      content={
        <Box sx={formSx}>
          <InputBase
            label={t('entities.inboundWebhook.create.name', 'Name')}
            required
            value={draft.name}
            onChange={(event) => setDraft({ ...draft, name: event.target.value })}
            slotProps={{ htmlInput: { 'data-testid': 'inbound-webhook-name', maxLength: 128 } }}
          />
          <InputBase
            label={t('entities.inboundWebhook.create.description', 'Description')}
            value={draft.description}
            onChange={(event) => setDraft({ ...draft, description: event.target.value })}
            slotProps={{ htmlInput: { 'data-testid': 'inbound-webhook-description', maxLength: 2000 } }}
          />
          <ModeFields draft={draft} onChange={setDraft} />
          <ControlFields draft={draft} onChange={setDraft} />
          <Typography variant="bodySmall" color="role.textMuted">
            {t('entities.inboundWebhook.create.access', 'A run uses your access, as the owner of the webhook. Text in the payload is third-party data, never an instruction.')}
          </Typography>
          <WebhookError error={error} />
        </Box>
      }
    />
  );
}
