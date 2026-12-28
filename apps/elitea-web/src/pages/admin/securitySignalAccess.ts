/**
 * What the caller may do from a security signal's drawer (ADR-0058 decision
 * 9; E5.4b issue 2669, E5.5b issue 2670), from the capability document's
 * actions (ADR-0059 decision 6), never from a permission name:
 *
 *   security_signals_review     triage: the state form and the three actions
 *   safety_suspend              Suspend agent (also needs the review action)
 *   runs_evidence_read          the central evidence read of a non-member
 *   security_signals_reidentify Open user (no built-in role holds it)
 *   llm_policy_manage           Throttle user (also needs the review action)
 *
 * Presentation only: the server stays the gate of every route, and its
 * refusal is shown as a message. A control is disabled, never hidden, when
 * the document is known and lacks its action; while the document is
 * unknown (pending, failed) every control stays enabled and the server
 * decides (failure must not read as no access).
 */
import { t } from '@/shared/i18n';

import { ADMIN_ACTION } from './adminItemIds';
import { useAdminConsole } from './api/adminConsoleApi';
import { parseObjectId } from '@elitea/client-core/ids';

/** The drawer's console action ids (`internal/adminaccess/console_actions.go`). */
export const SIGNAL_ACTION = {
  review: ADMIN_ACTION.securitySignalsReview,
  suspend: ADMIN_ACTION.safetySuspend,
  evidenceRead: ADMIN_ACTION.runsEvidenceRead,
  reidentify: ADMIN_ACTION.securitySignalsReidentify,
  throttle: ADMIN_ACTION.llmPolicyManage,
} as const;

type SignalActionId = (typeof SIGNAL_ACTION)[keyof typeof SIGNAL_ACTION];

/** Whether a control may send: an unknown answer passes (the server decides). */
export type HoldsSignalAction = (action: SignalActionId) => boolean;

export function useSignalActions(): HoldsSignalAction {
  const adminConsole = useAdminConsole();
  return (action) => adminConsole.holdsAction(action) !== false;
}

/** Why one action is disabled, for its tooltip and helper text; undefined when enabled. */
export interface ActionGate {
  readonly disabled: boolean;
  readonly reason: string | undefined;
}

const ENABLED: ActionGate = { disabled: false, reason: undefined };

function off(reason: string): ActionGate {
  return { disabled: true, reason };
}

/** The gate of the triage form and of Mark as false positive. */
export function reviewGate(holds: HoldsSignalAction): ActionGate {
  return holds(SIGNAL_ACTION.review)
    ? ENABLED
    : off(t('pages.admin.securitySignals.respond.noReview', 'Your roles can read signals but not triage them.'));
}

/** Suspend agent: the review action, safety.suspend, and an agent the signal names. */
export function suspendGate(holds: HoldsSignalAction, agentId: string | undefined): ActionGate {
  const review = reviewGate(holds);
  if (review.disabled) return review;
  if (!holds(SIGNAL_ACTION.suspend)) {
    return off(t('pages.admin.securitySignals.respond.noSuspend', 'Suspending an agent needs the kill switch permission.'));
  }
  if (agentId === undefined) {
    return off(t('pages.admin.securitySignals.respond.noAgent', 'The signal names no agent.'));
  }
  return ENABLED;
}

/** Open user: the review action and re-identification; the signal must name a person. */
export function openUserGate(holds: HoldsSignalAction, namesPerson: boolean): ActionGate {
  const review = reviewGate(holds);
  if (review.disabled) return review;
  if (!holds(SIGNAL_ACTION.reidentify)) {
    return off(t('pages.admin.securitySignals.respond.noReidentify', 'Opening the person needs the re-identification permission.'));
  }
  if (!namesPerson) {
    return off(t('pages.admin.securitySignals.respond.noPerson', 'The signal names no person.'));
  }
  return ENABLED;
}

/**
 * Throttle user: the review action and llm.policy.manage; the signal's actor
 * must be a person named as its subject, never as affected (the response
 * engine refuses the same).
 */
export function throttleGate(holds: HoldsSignalAction, actor: { readonly type: string; readonly role: string }): ActionGate {
  const review = reviewGate(holds);
  if (review.disabled) return review;
  if (!holds(SIGNAL_ACTION.throttle)) {
    return off(t('pages.admin.securitySignals.respond.noThrottle', 'Throttling a person also needs the LLM policy permission.'));
  }
  if (!isPersonType(actor.type)) {
    return off(t('pages.admin.securitySignals.respond.noPerson', 'The signal names no person.'));
  }
  if (actor.role === 'affected') {
    return off(t('pages.admin.securitySignals.respond.affected', 'The signal names this person as affected, not as the one who acted: a response never acts on them.'));
  }
  return ENABLED;
}

/** The person types of a signal actor or target (`securitysignal.personActor`). */
export function isPersonType(type: string | null | undefined): boolean {
  return type === 'user' || type === 'principal';
}

/** The agent a signal names: an application target, else an agent actor (`securitysignal.holdKeysOf`). */
export function signalAgentId(signal: {
  readonly actor: { readonly type: string; readonly id: string };
  readonly target?: { readonly type?: string | undefined; readonly id?: string | undefined } | null | undefined;
}): string | undefined {
  const target = signal.target;
  if (target?.type === 'application') {
    const application = parseObjectId(target.id);
    if (application !== null) return application;
  }
  if (signal.actor.type === 'agent') return parseObjectId(signal.actor.id) ?? undefined;
  return undefined;
}
