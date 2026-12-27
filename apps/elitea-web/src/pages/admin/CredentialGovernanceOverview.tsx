/**
 * Console › Agent registry › Overview (ADR-0039 Amendment 2, issue 4133): the
 * runtime mode of credential governance (Off, Audit only, Enforce), its
 * policy revision, the history of changes, the would-deny events and the
 * preflight a person reads before they switch.
 *
 * The route exists only while credential governance is on (404 otherwise).
 * A change is proposed with a note and a reason; a rise to Enforce and every
 * lowering is confirmed by a different person. The server decides every call.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import LinearProgress from '@mui/material/LinearProgress';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';
import { PageFrame, PageHeader } from '@/shared/ui/page-frame';
import { BaseModal } from '@/shared/ui/BaseModal/BaseModal';

import { AdminDangerousActionDialog } from './AdminDangerousActionDialog';
import { ItemTabsHere } from './AdminItemTabs';
import { AdminViewOnlyNotice, AdminWritable } from './AdminWritable';
import { ADMIN_ITEM } from './adminItemIds';
import { governanceFailure } from './api/adminAgentGovernanceApi';
import {
  useCredentialGovernancePreflight,
  useCredentialGovernanceState,
  useDecideCredentialGovernanceChange,
  useProposeCredentialGovernanceChange,
  type CredentialGovernanceChange,
  type PendingDecision,
} from './api/credentialGovernanceApi';
import { CredentialGovernanceChangeDialog, type ChangeDraft } from './CredentialGovernanceChangeDialog';
import { CredentialGovernanceHistory, CredentialGovernanceWouldDeny } from './CredentialGovernanceHistory';
import { CredentialGovernancePreflight, acknowledgedCount } from './CredentialGovernancePreflight';
import { CredentialGovernanceStatePanel, PendingChangePanel } from './CredentialGovernanceState';
import { holdsAny, modeWriteAccess, useModeAccess, type ModeAccess } from './credentialGovernanceAccess';
import { modeLabel } from './credentialGovernanceCopy';

const STEM = 'credential-governance';

export function AdminCredentialGovernanceOverview(): ReactNode {
  return (
    <AdminWritable itemId={ADMIN_ITEM.agentRegistry}>
      <OverviewPage />
    </AdminWritable>
  );
}

/** The step before the reason of a confirmation: the second person reads the preflight again. */
function ConfirmStep({
  change,
  onClose,
  onContinue,
}: {
  readonly change: CredentialGovernanceChange;
  readonly onClose: () => void;
  readonly onContinue: (acknowledged: number | undefined) => void;
}): ReactNode {
  const target = change.to_mode as 'off' | 'audit' | 'enforce';
  const [typed, setTyped] = useState('');
  const preflight = useCredentialGovernancePreflight(target);
  const data = preflight.data;
  const owed = data?.acknowledgement_required === true ? data.would_deny_count : undefined;
  const acknowledged = acknowledgedCount(data, typed);
  const ready = data !== undefined && !data.blocked && (owed === undefined || acknowledged !== undefined);
  return (
    <BaseModal
      open
      data-testid={`${STEM}-confirm-step`}
      title={t('pages.admin.credentialGovernance.confirmStep.title', 'Confirm the change to {{mode}}', {
        mode: modeLabel(change.to_mode),
      })}
      onClose={onClose}
      onConfirm={() => {
        if (ready) onContinue(acknowledged);
      }}
      actions={{
        confirmText: t('pages.admin.credentialGovernance.change.continue', 'Continue'),
        confirmDisabled: !ready,
      }}
      content={<CredentialGovernancePreflight target={target} acknowledged={typed} onAcknowledged={setTyped} />}
    />
  );
}

type Step =
  | { readonly kind: 'propose' }
  | { readonly kind: 'propose-reason'; readonly draft: ChangeDraft }
  | { readonly kind: 'confirm-preflight' }
  | { readonly kind: 'decide'; readonly decision: PendingDecision; readonly acknowledged: number | undefined };

function decideAction(decision: PendingDecision) {
  switch (decision) {
    case 'confirm':
      return 'POST /api/v2/console/credential_governance/changes/{id}:confirm' as const;
    case 'decline':
      return 'POST /api/v2/console/credential_governance/changes/{id}:decline' as const;
    case 'cancel':
      return 'POST /api/v2/console/credential_governance/changes/{id}:cancel' as const;
  }
}

function decisionCopy(decision: PendingDecision): {
  readonly title: string;
  readonly change: string;
  readonly confirm: string;
} {
  switch (decision) {
    case 'confirm':
      return {
        title: t('pages.admin.credentialGovernance.decide.confirm.title', 'Confirm this change?'),
        change: t(
          'pages.admin.credentialGovernance.decide.confirm.change',
          'The mode changes at once for the whole deployment.',
        ),
        confirm: t('pages.admin.credentialGovernance.pending.confirm', 'Confirm'),
      };
    case 'decline':
      return {
        title: t('pages.admin.credentialGovernance.decide.decline.title', 'Decline this change?'),
        change: t(
          'pages.admin.credentialGovernance.decide.decline.change',
          'The mode stays as it is. The proposer can propose again.',
        ),
        confirm: t('pages.admin.credentialGovernance.pending.decline', 'Decline'),
      };
    case 'cancel':
      return {
        title: t('pages.admin.credentialGovernance.decide.cancel.title', 'Cancel your change?'),
        change: t(
          'pages.admin.credentialGovernance.decide.cancel.change',
          'The mode stays as it is, and nobody can confirm this change any more.',
        ),
        confirm: t('pages.admin.credentialGovernance.pending.cancel', 'Cancel the change'),
      };
  }
}

interface ReasonStepProps {
  readonly step: Step | undefined;
  readonly pending: CredentialGovernanceChange | undefined;
  readonly propose: ReturnType<typeof useProposeCredentialGovernanceChange>;
  readonly decide: ReturnType<typeof useDecideCredentialGovernanceChange>;
  readonly onClose: () => void;
}

/** The reason of a marked action: the last step of a proposal and of a decision. */
function ReasonStep({ step, pending, propose, decide, onClose: close }: ReasonStepProps): ReactNode {
  if (step?.kind === 'propose-reason') {
    const { draft } = step;
    return (
      <AdminDangerousActionDialog
        open
        action="POST /api/v2/console/credential_governance/changes"
        title={t('pages.admin.credentialGovernance.propose.title', 'Propose the change to {{mode}}?', {
          mode: modeLabel(draft.target),
        })}
        change={t(
          'pages.admin.credentialGovernance.propose.change',
          'The change waits for a second person unless it moves Off to Audit only, which applies at once.',
        )}
        reach={{ count: undefined, unit: 'projects' }}
        target={modeLabel(draft.target)}
        confirmLabel={t('pages.admin.credentialGovernance.propose.confirm', 'Propose')}
        pending={propose.isPending}
        error={
          propose.error === null
            ? null
            : serverErrorMessage(propose.error, t('pages.admin.credentialGovernance.error', 'The change was refused.'))
        }
        onClose={close}
        onConfirm={(reason) =>
          propose.mutate(
            {
              request: {
                target_mode: draft.target,
                note: draft.note,
                ...(draft.acknowledged === undefined ? {} : { acknowledged_would_deny_count: draft.acknowledged }),
              },
              reason,
            },
            { onSuccess: close },
          )
        }
      />
    );
  }
  if (step?.kind === 'decide' && pending !== undefined) {
    const copy = decisionCopy(step.decision);
    return (
      <AdminDangerousActionDialog
        open
        action={decideAction(step.decision)}
        title={copy.title}
        change={copy.change}
        reach={{ count: undefined, unit: 'projects' }}
        target={modeLabel(pending.to_mode)}
        confirmLabel={copy.confirm}
        pending={decide.isPending}
        error={
          decide.error === null
            ? null
            : serverErrorMessage(decide.error, t('pages.admin.credentialGovernance.error', 'The change was refused.'))
        }
        onClose={close}
        onConfirm={(reason) =>
          decide.mutate(
            {
              decision: step.decision,
              id: pending.id,
              reason,
              ...(step.acknowledged === undefined ? {} : { acknowledged: step.acknowledged }),
            },
            { onSuccess: close },
          )
        }
      />
    );
  }
  return null;
}

function StateFailure({ failure }: { readonly failure: ReturnType<typeof governanceFailure> | undefined }): ReactNode {
  if (failure === undefined) return null;
  let message = t('pages.admin.credentialGovernance.loadError', 'This could not be loaded.');
  if (failure === 'off')
    message = t(
      'pages.admin.credentialGovernance.off',
      'Credential governance is not switched on for this deployment.',
    );
  if (failure === 'forbidden')
    message = t('pages.admin.credentialGovernance.forbidden', 'Your roles do not let you read this.');
  return (
    <Alert severity={failure === 'error' ? 'error' : 'info'} data-testid={`${STEM}-failure`}>
      {message}
    </Alert>
  );
}

/** "View only" is true here only of a person who can act on the mode in no way. */
function ReaderNotice({ access }: { readonly access: ModeAccess }): ReactNode {
  return holdsAny(access) ? null : <AdminViewOnlyNotice />;
}

function OverviewPage(): ReactNode {
  const state = useCredentialGovernanceState();
  const access = useModeAccess();
  const propose = modeWriteAccess(access.manage).guard(useProposeCredentialGovernanceChange());
  const decide = modeWriteAccess(holdsAny(access)).guard(useDecideCredentialGovernanceChange());
  const [step, setStep] = useState<Step>();
  const [historyOffset, setHistoryOffset] = useState(0);
  const [denyOffset, setDenyOffset] = useState(0);
  const close = (): void => setStep(undefined);
  const data = state.data;
  const pending = data?.pending;
  const failure = state.error === null ? undefined : governanceFailure(state.error);

  return (
    <PageFrame>
      <PageHeader
        title={t('pages.admin.nav.agentGovernanceOverview', 'Overview')}
        subtitle={t(
          'pages.admin.credentialGovernance.subtitle',
          'The runtime mode of credential governance: Off, Audit only or Enforce. Audit only records what Enforce would refuse, and refuses nothing.',
        )}
      />
      <ItemTabsHere />
      <ReaderNotice access={access} />
      {state.isLoading ? (
        <LinearProgress aria-label={t('pages.admin.credentialGovernance.loading', 'Loading the mode')} />
      ) : null}
      <StateFailure failure={failure} />
      {data === undefined ? null : (
        <>
          <CredentialGovernanceStatePanel state={data} access={access} onChange={() => setStep({ kind: 'propose' })} />
          {pending === undefined ? null : (
            <PendingChangePanel
              change={pending}
              locked={data.locked}
              access={access}
              onDecide={(decision) => {
                decide.reset();
                setStep(
                  decision === 'confirm'
                    ? { kind: 'confirm-preflight' }
                    : { kind: 'decide', decision, acknowledged: undefined },
                );
              }}
            />
          )}
          <CredentialGovernanceWouldDeny offset={denyOffset} reason="" onOffset={setDenyOffset} />
          <CredentialGovernanceHistory offset={historyOffset} onOffset={setHistoryOffset} />
          {step?.kind === 'propose' ? (
            <CredentialGovernanceChangeDialog
              current={data.mode}
              onClose={close}
              onContinue={(draft) => {
                propose.reset();
                setStep({ kind: 'propose-reason', draft });
              }}
            />
          ) : null}
          {step?.kind === 'confirm-preflight' && pending !== undefined ? (
            <ConfirmStep
              change={pending}
              onClose={close}
              onContinue={(acknowledged) => setStep({ kind: 'decide', decision: 'confirm', acknowledged })}
            />
          ) : null}
          <ReasonStep step={step} pending={pending} propose={propose} decide={decide} onClose={close} />
        </>
      )}
    </PageFrame>
  );
}
