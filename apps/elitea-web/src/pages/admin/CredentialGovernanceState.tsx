/**
 * The state of the credential governance mode and the pending change
 * (ADR-0039 Amendment 2, issue 4133): the mode, the policy revision, the
 * ceiling, the counts that matter before a switch, and the one change that
 * waits for a second person.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Button from '@mui/material/Button';
import Stack from '@mui/material/Stack';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { StatusChip } from '@/shared/ui/status-chip';
import { ShortIds } from '@/shared/ui/IdText';

import { governanceTime } from './agentGovernanceModel';
import type {
  CredentialGovernanceChange,
  CredentialGovernanceState,
  PendingDecision,
} from './api/credentialGovernanceApi';
import { changeBlockedReason, decisionBlockedReasons, type ModeAccess } from './credentialGovernanceAccess';
import { modeLabel, modeTone } from './credentialGovernanceCopy';
import { SecurityPanel } from './SecurityPanel';

const STEM = 'credential-governance';

function Fact({
  label,
  value,
  testId,
}: {
  readonly label: string;
  readonly value: ReactNode;
  readonly testId: string;
}): ReactNode {
  return (
    <Stack spacing={0.5} data-testid={testId} sx={{ minWidth: '10rem' }}>
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
        {label}
      </Typography>
      <Typography variant="bodyMedium" component="div" sx={{ overflowWrap: 'anywhere' }}>
        {value}
      </Typography>
    </Stack>
  );
}

export function CredentialGovernanceStatePanel({
  state,
  access,
  onChange,
}: {
  readonly state: CredentialGovernanceState;
  readonly access: ModeAccess;
  readonly onChange: () => void;
}): ReactNode {
  const blocked = changeBlockedReason(state, access);
  return (
    <SecurityPanel title={t('pages.admin.credentialGovernance.state.title', 'Runtime mode')} testId={`${STEM}-state`}>
      <Stack direction="row" spacing={3} useFlexGap sx={{ flexWrap: 'wrap', alignItems: 'flex-start' }}>
        <Fact
          testId={`${STEM}-mode`}
          label={t('pages.admin.credentialGovernance.state.mode', 'Mode')}
          value={<StatusChip variant="chip" tone={modeTone(state.mode)} label={modeLabel(state.mode)} />}
        />
        <Fact
          testId={`${STEM}-revision`}
          label={t('pages.admin.credentialGovernance.state.revision', 'Policy revision')}
          value={state.policy_revision_id ?? t('pages.admin.credentialGovernance.state.noRevision', 'None')}
        />
        <Fact
          testId={`${STEM}-runs`}
          label={t('pages.admin.credentialGovernance.state.runs', 'Governed runs in flight')}
          value={state.governed_runs_in_flight ?? t('pages.admin.credentialGovernance.state.unknown', 'Unknown')}
        />
        <Fact
          testId={`${STEM}-would-deny-recent`}
          label={t('pages.admin.credentialGovernance.state.wouldDeny', 'Would-deny groups, last 7 days')}
          value={state.would_deny_recent ?? t('pages.admin.credentialGovernance.state.unknown', 'Unknown')}
        />
      </Stack>
      {state.stored ? null : (
        <Typography variant="bodySmall" data-testid={`${STEM}-not-stored`} sx={{ color: 'role.textMuted' }}>
          {t(
            'pages.admin.credentialGovernance.state.notStored',
            'No mode has been chosen here yet, so the deployment default applies. A missing or unreadable mode is treated as Enforce.',
          )}
        </Typography>
      )}
      {state.ignored_environment.length === 0 ? null : (
        <Alert severity="warning" data-testid={`${STEM}-ignored-env`}>
          {t(
            'pages.admin.credentialGovernance.state.ignoredEnv',
            'These settings of the deployment no longer choose the mode and are ignored: {{names}}.',
            { names: state.ignored_environment.join(', ') },
          )}
        </Alert>
      )}
      <Stack direction="row" spacing={1} sx={{ alignItems: 'center' }}>
        <ModeButton
          label={t('pages.admin.credentialGovernance.change.open', 'Change the mode')}
          blockedReason={blocked}
          variant="contained"
          testId={`${STEM}-change`}
          onClick={onChange}
        />
        {blocked === undefined ? null : (
          <Typography variant="bodySmall" data-testid={`${STEM}-change-blocked`} sx={{ color: 'role.textMuted' }}>
            {blocked}
          </Typography>
        )}
      </Stack>
    </SecurityPanel>
  );
}

export interface PendingChangePanelProps {
  readonly change: CredentialGovernanceChange;
  /** The deployment fixes the mode: nobody can confirm, the change can still end. */
  readonly locked: boolean;
  readonly access: ModeAccess;
  readonly onDecide: (decision: PendingDecision) => void;
}

interface ModeButtonProps {
  readonly label: string;
  /** Why the control is off; it is on while this is `undefined`. */
  readonly blockedReason: string | undefined;
  readonly variant: 'contained' | 'secondary';
  readonly testId: string;
  readonly onClick: () => void;
}

/** A disabled button fires no pointer events, so the tooltip sits on a wrapping span. */
function ModeButton({ label, blockedReason, variant, testId, onClick }: ModeButtonProps): ReactNode {
  return (
    <Tooltip title={blockedReason ?? ''}>
      <span>
        <Button variant={variant} disabled={blockedReason !== undefined} data-testid={testId} onClick={onClick}>
          {label}
        </Button>
      </span>
    </Tooltip>
  );
}

/** The change that waits: who proposed it, and what each person may do with it. */
export function PendingChangePanel({ change, locked, access, onDecide }: PendingChangePanelProps): ReactNode {
  const blocked = decisionBlockedReasons(change.proposed_by, locked, access);
  const reasons = [...new Set([blocked.confirm, blocked.decline, blocked.cancel])].filter(
    (reason) => reason !== undefined,
  );
  const move =
    change.from_mode === undefined || change.from_mode === ''
      ? modeLabel(change.to_mode)
      : t('pages.admin.credentialGovernance.history.fromTo', '{{from}} to {{to}}', {
          from: modeLabel(change.from_mode),
          to: modeLabel(change.to_mode),
        });
  return (
    <SecurityPanel
      title={t('pages.admin.credentialGovernance.pending.title', 'Change waiting for a second person')}
      testId={`${STEM}-pending`}
    >
      <Typography variant="bodyMedium" data-testid={`${STEM}-pending-move`}>
        {move}
      </Typography>
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
        <ShortIds text={t(
          'pages.admin.credentialGovernance.pending.by',
          'Proposed by {{user}} on {{when}}. It expires on {{expires}}.',
          {
            user: change.proposed_by,
            when: governanceTime(change.proposed_at),
            expires: governanceTime(change.expires_at ?? null),
          },
        )} />
      </Typography>
      <Typography variant="bodySmall" sx={{ overflowWrap: 'anywhere' }} data-testid={`${STEM}-pending-note`}>
        {change.note}
      </Typography>
      {reasons.length === 0 ? null : (
        <Stack spacing={0.5} data-testid={`${STEM}-pending-reasons`}>
          {reasons.map((reason) => (
            <Typography key={reason} variant="bodySmall" sx={{ color: 'role.textMuted' }}>
              {reason}
            </Typography>
          ))}
        </Stack>
      )}
      <Stack direction="row" spacing={1}>
        <ModeButton
          label={t('pages.admin.credentialGovernance.pending.confirm', 'Confirm')}
          blockedReason={blocked.confirm}
          variant="contained"
          testId={`${STEM}-pending-confirm`}
          onClick={() => onDecide('confirm')}
        />
        <ModeButton
          label={t('pages.admin.credentialGovernance.pending.decline', 'Decline')}
          blockedReason={blocked.decline}
          variant="secondary"
          testId={`${STEM}-pending-decline`}
          onClick={() => onDecide('decline')}
        />
        <ModeButton
          label={t('pages.admin.credentialGovernance.pending.cancel', 'Cancel the change')}
          blockedReason={blocked.cancel}
          variant="secondary"
          testId={`${STEM}-pending-cancel`}
          onClick={() => onDecide('cancel')}
        />
      </Stack>
    </SecurityPanel>
  );
}
