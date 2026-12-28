import type { ReactNode } from 'react';
import { useState } from 'react';

import Typography from '@mui/material/Typography';

import type { InboundWebhook } from '@/shared/api/generated/model';
import { useGetApplication } from '@/shared/api/generated/applications/applications';
import { t } from '@/shared/i18n';
import { InputBase } from '@/shared/ui/InputBase';
import { SingleSelect } from '@/shared/ui/SingleSelect';

import { needsSigningToken } from '../model/kinds';
import { ConfirmDialog } from './ConfirmDialog';

/** What every action dialog of a webhook is given. `onDone` closes it; a refused call leaves it open with the error. */
interface ActionDialogBase {
  readonly webhook: InboundWebhook;
  readonly busy: boolean;
  readonly error: unknown;
  readonly onClose: () => void;
}

/** Said before a change that ends "run without asking": a new secret or another version is not what the owner accepted it for. */
function EndsGrantNote({ webhook }: { readonly webhook: InboundWebhook }): ReactNode {
  if (webhook.grant?.state !== 'active') return null;
  return (
    <Typography variant="bodySmall" color="role.warning" role="note" data-testid="inbound-webhook-ends-grant">
      {t(
        'entities.inboundWebhook.action.endsGrant',
        'This webhook runs without asking. This ends that choice at once, and its runs ask again until the owner makes a new one.',
      )}
    </Typography>
  );
}

const MAX_OVERLAP_HOURS = 168;
const DEFAULT_OVERLAP_HOURS = 24;

function SigningTokenField({ value, onChange }: { readonly value: string; readonly onChange: (value: string) => void }): ReactNode {
  return (
    <InputBase
      label={t('entities.inboundWebhook.action.signingToken', 'New GitLab signing token')}
      helperText={t('entities.inboundWebhook.action.signingTokenHelp', 'The platform cannot make a GitLab signing token. Paste the new one from GitLab.')}
      type="password"
      value={value}
      onChange={(event) => onChange(event.target.value)}
      slotProps={{ htmlInput: { 'data-testid': 'inbound-webhook-action-signing-token', autoComplete: 'off' } }}
    />
  );
}

export interface RotateDialogProps extends ActionDialogBase {
  readonly onRotate: (overlapHours: number, signingToken: string) => void;
}

/** Rotate: a new secret now, and the old one keeps working for the overlap so the sender can be changed without a gap. */
export function RotateDialog({ webhook, busy, error, onClose, onRotate }: RotateDialogProps): ReactNode {
  const [hours, setHours] = useState(String(DEFAULT_OVERLAP_HOURS));
  const [token, setToken] = useState('');
  const overlap = Number(hours);
  const signing = needsSigningToken(webhook.provider, webhook.auth_mode);
  const valid = Number.isInteger(overlap) && overlap >= 1 && overlap <= MAX_OVERLAP_HOURS && (!signing || token.trim() !== '');
  return (
    <ConfirmDialog
      testId="inbound-webhook-rotate-dialog"
      title={t('entities.inboundWebhook.rotate.title', 'Rotate secret')}
      body={t(
        'entities.inboundWebhook.rotate.body',
        'A new secret is made and shown once. The old secret keeps working for the hours below, so you can update the sender without a gap. One rotation runs at a time.',
      )}
      confirmText={t('entities.inboundWebhook.rotate.confirm', 'Rotate secret')}
      busy={busy}
      error={error}
      confirmDisabled={!valid}
      onConfirm={() => onRotate(overlap, token)}
      onClose={onClose}
    >
      <InputBase
        label={t('entities.inboundWebhook.rotate.overlap', 'Old secret works for (hours)')}
        helperText={t('entities.inboundWebhook.rotate.overlapHelp', 'From 1 to 168 hours.')}
        type="number"
        value={hours}
        onChange={(event) => setHours(event.target.value)}
        slotProps={{ htmlInput: { 'data-testid': 'inbound-webhook-overlap', min: 1, max: MAX_OVERLAP_HOURS } }}
      />
      {signing && <SigningTokenField value={token} onChange={setToken} />}
      <EndsGrantNote webhook={webhook} />
    </ConfirmDialog>
  );
}

export interface SecretActionDialogProps extends ActionDialogBase {
  readonly onConfirm: (signingToken: string) => void;
}

/** Regenerate: a new secret, and the old one is cut at once. For a secret that may have been exposed. */
export function RegenerateDialog({ webhook, busy, error, onClose, onConfirm }: SecretActionDialogProps): ReactNode {
  const [token, setToken] = useState('');
  const signing = needsSigningToken(webhook.provider, webhook.auth_mode);
  return (
    <ConfirmDialog
      testId="inbound-webhook-regenerate-dialog"
      title={t('entities.inboundWebhook.regenerate.title', 'Regenerate secret')}
      body={t(
        'entities.inboundWebhook.regenerate.body',
        'A new secret is made and shown once. The old secret stops working at once, and so does one still in its overlap. Calls from the sender fail until you give it the new secret.',
      )}
      confirmText={t('entities.inboundWebhook.regenerate.confirm', 'Regenerate secret')}
      alarm
      busy={busy}
      error={error}
      confirmDisabled={signing && token.trim() === ''}
      onConfirm={() => onConfirm(token)}
      onClose={onClose}
    >
      {signing && <SigningTokenField value={token} onChange={setToken} />}
      <EndsGrantNote webhook={webhook} />
    </ConfirmDialog>
  );
}

/** Resume of a suspended webhook: it gets a new secret, and the secret it held stops working. */
export function ResumeSuspendedDialog({ webhook, busy, error, onClose, onConfirm }: SecretActionDialogProps): ReactNode {
  const [token, setToken] = useState('');
  const signing = needsSigningToken(webhook.provider, webhook.auth_mode);
  return (
    <ConfirmDialog
      testId="inbound-webhook-resume-dialog"
      title={t('entities.inboundWebhook.resume.title', 'Resume webhook')}
      body={t(
        'entities.inboundWebhook.resume.body',
        'A webhook is suspended because its secret may have been exposed. Resuming makes a new secret, shown once, and the old secret stops working. Give the new secret to the sender.',
      )}
      confirmText={t('entities.inboundWebhook.resume.confirm', 'Resume with a new secret')}
      busy={busy}
      error={error}
      confirmDisabled={signing && token.trim() === ''}
      onConfirm={() => onConfirm(token)}
      onClose={onClose}
    >
      {signing && <SigningTokenField value={token} onChange={setToken} />}
      <EndsGrantNote webhook={webhook} />
    </ConfirmDialog>
  );
}

export interface RevokeDialogProps extends ActionDialogBase {
  readonly onConfirm: () => void;
}

/** Revoke: the address stops working at once, the secrets are removed and the name is free again. */
export function RevokeDialog({ webhook, busy, error, onClose, onConfirm }: RevokeDialogProps): ReactNode {
  return (
    <ConfirmDialog
      testId="inbound-webhook-revoke-dialog"
      title={t('entities.inboundWebhook.revoke.title', 'Revoke webhook')}
      body={t(
        'entities.inboundWebhook.revoke.body',
        '“{{name}}” stops working at once and its secrets are removed. A sender that still calls it gets the same answer as for any unknown address. This cannot be undone.',
        { name: webhook.name },
      )}
      confirmText={t('entities.inboundWebhook.revoke.confirm', 'Revoke')}
      alarm
      busy={busy}
      error={error}
      onConfirm={onConfirm}
      onClose={onClose}
    />
  );
}

export interface MoveDialogProps extends ActionDialogBase {
  readonly projectId: string;
  readonly onMove: (versionId: string) => void;
}

/** Move to another version of the same agent or pipeline. The address and the secret stay. */
export function MoveDialog({ webhook, projectId, busy, error, onClose, onMove }: MoveDialogProps): ReactNode {
  const { data: response } = useGetApplication(projectId, webhook.application_id);
  const detail = response?.status === 200 ? response.data : undefined;
  const others = (detail?.versions ?? []).filter((version) => version.id !== String(webhook.version_id));
  const [chosen, setChosen] = useState('');
  return (
    <ConfirmDialog
      testId="inbound-webhook-move-dialog"
      title={t('entities.inboundWebhook.move.title', 'Move to version')}
      body={t(
        'entities.inboundWebhook.move.body',
        'The address and the secret stay. Runs use the version you choose. If its tools differ, the rule for a step that needs an approval goes back to “Notify the owner and wait”.',
      )}
      confirmText={t('entities.inboundWebhook.move.confirm', 'Move')}
      busy={busy}
      error={error}
      confirmDisabled={chosen === ''}
      onConfirm={() => onMove(chosen)}
      onClose={onClose}
    >
      <SingleSelect
        id="inbound-webhook-move-version"
        label={t('entities.inboundWebhook.move.version', 'Version')}
        placeholder={others.length === 0 ? t('entities.inboundWebhook.move.none', 'No other version') : t('entities.inboundWebhook.move.choose', 'Choose a version')}
        value={chosen}
        options={others.map((version) => ({ label: version.name, value: version.id }))}
        onChange={setChosen}
        disabled={others.length === 0}
      />
      <EndsGrantNote webhook={webhook} />
    </ConfirmDialog>
  );
}
