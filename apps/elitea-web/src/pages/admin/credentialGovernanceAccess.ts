/**
 * Who may do what with the credential governance mode (ADR-0039 Amendment 2,
 * A2.7), and the reason a control is off.
 *
 * Two permissions guard the mode: one proposes and cancels, the other confirms
 * and declines. No console item carries either, so the level of the Agent
 * registry item says nothing here: the actions of the capability document do.
 * While the document is unknown the controls stay on; the server decides.
 */
import { t } from '@/shared/i18n';

import { ownProposalReason } from './agentGovernanceModel';
import { ADMIN_ACTION, ADMIN_ITEM } from './adminItemIds';
import { adminWritableWhen, type AdminWriteAccess } from './adminWriteAccess';
import { useAdminConsole } from './api/adminConsoleApi';
import type { CredentialGovernanceState, PendingDecision } from './api/credentialGovernanceApi';

export interface ModeAccess {
  /** Propose and cancel; false only when the document says so. */
  readonly manage: boolean;
  /** Confirm and decline; false only when the document says so. */
  readonly approve: boolean;
}

export function useModeAccess(): ModeAccess {
  const adminConsole = useAdminConsole();
  return {
    manage: adminConsole.holdsAction(ADMIN_ACTION.credentialGovernanceModeManage) !== false,
    approve: adminConsole.holdsAction(ADMIN_ACTION.credentialGovernanceModeApprove) !== false,
  };
}

/** Whether the person can act on the mode at all. */
export function holdsAny(access: ModeAccess): boolean {
  return access.manage || access.approve;
}

/** The guard of a mutation: at `false` it sends nothing. */
export function modeWriteAccess(writable: boolean): AdminWriteAccess {
  return adminWritableWhen(ADMIN_ITEM.agentRegistry, writable);
}

function lockedReason(): string {
  return t('pages.admin.credentialGovernance.locked', 'The deployment fixes the mode, so it cannot be changed here.');
}

function manageReason(): string {
  return t(
    'pages.admin.credentialGovernance.needsManage',
    'Your roles do not let you propose or cancel a change of the mode.',
  );
}

function approveReason(): string {
  return t(
    'pages.admin.credentialGovernance.needsApprove',
    'Your roles do not let you confirm or decline a change of the mode.',
  );
}

/** Why the mode cannot be changed now; `undefined` when it can. */
export function changeBlockedReason(state: CredentialGovernanceState, access: ModeAccess): string | undefined {
  if (state.locked) return lockedReason();
  if (!access.manage) return manageReason();
  if (state.pending === undefined) return undefined;
  return t('pages.admin.credentialGovernance.pendingExists', 'A change is waiting. Decide on it first.');
}

/**
 * Why each decision on the waiting change is off. The lock stops only the
 * confirmation: a change it caught can still be declined or cancelled.
 */
export function decisionBlockedReasons(
  proposedBy: string,
  locked: boolean,
  access: ModeAccess,
): Readonly<Record<PendingDecision, string | undefined>> {
  const own = ownProposalReason(proposedBy);
  const decline = access.approve ? own : approveReason();
  let cancel: string | undefined;
  if (own === undefined)
    cancel = t('pages.admin.credentialGovernance.pending.proposerOnly', 'Only the proposer can cancel.');
  else if (!access.manage) cancel = manageReason();
  return { confirm: locked ? lockedReason() : decline, decline, cancel };
}
