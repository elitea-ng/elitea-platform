/** The words of an agent's plan: its state, its danger and what ended it (ADR-0064, issue 3821). */
import type { AgentPlan, AgentPlanStep } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import type { StatusTone } from '@/shared/ui/status-chip';

const STATES: Readonly<Record<AgentPlan['state'], { readonly tone: StatusTone; readonly label: () => string }>> = {
  pending_slots: { tone: 'warning', label: () => t('pages.admin.agentPlan.state.pendingSlots', 'Waits for a value') },
  ready: { tone: 'info', label: () => t('pages.admin.agentPlan.state.ready', 'Open') },
  applying: { tone: 'info', label: () => t('pages.admin.agentPlan.state.applying', 'Applying') },
  applied: { tone: 'success', label: () => t('pages.admin.agentPlan.state.applied', 'Applied') },
  partially_applied: { tone: 'danger', label: () => t('pages.admin.agentPlan.state.partial', 'Partly applied') },
  failed: { tone: 'danger', label: () => t('pages.admin.agentPlan.state.failed', 'Failed') },
  expired: { tone: 'neutral', label: () => t('pages.admin.agentPlan.state.expired', 'Expired') },
  discarded: { tone: 'neutral', label: () => t('pages.admin.agentPlan.state.discarded', 'Discarded') },
};

export function planStateTone(state: AgentPlan['state']): StatusTone {
  return STATES[state].tone;
}

export function planStateLabel(state: AgentPlan['state']): string {
  return STATES[state].label();
}

const STEP_STATUS: Readonly<Record<AgentPlanStep['status'], { readonly tone: StatusTone; readonly label: () => string }>> = {
  not_run: { tone: 'neutral', label: () => t('pages.admin.agentPlan.step.notRun', 'Not run') },
  committed: { tone: 'success', label: () => t('pages.admin.agentPlan.step.committed', 'Done') },
  failed: { tone: 'danger', label: () => t('pages.admin.agentPlan.step.failed', 'Failed') },
  outcome_unknown: { tone: 'warning', label: () => t('pages.admin.agentPlan.step.unknown', 'Outcome unknown') },
};

export function stepStatusTone(status: AgentPlanStep['status']): StatusTone {
  return STEP_STATUS[status].tone;
}

export function stepStatusLabel(status: AgentPlanStep['status']): string {
  return STEP_STATUS[status].label();
}

/** The marks of a step: its danger, and why only a person does it. */
export function stepMarks(step: AgentPlanStep): readonly { readonly tone: StatusTone; readonly label: string }[] {
  const marks: { tone: StatusTone; label: string }[] = [];
  if (step.danger === 'critical') marks.push({ tone: 'danger', label: t('pages.admin.agentPlan.mark.critical', 'Critical') });
  if (step.danger === 'dangerous') marks.push({ tone: 'warning', label: t('pages.admin.agentPlan.mark.dangerous', 'Dangerous') });
  if (step.grants_access) marks.push({ tone: 'warning', label: t('pages.admin.agentPlan.mark.access', 'Opens access') });
  if (step.console_only) marks.push({ tone: 'neutral', label: t('pages.admin.agentPlan.mark.console', 'Console only') });
  return marks;
}

/** What the plan asks of its person now, in a sentence. */
/** The stored client of a plan the console assistant made, as the server writes it. */
const ASSISTANT_CLIENT = 'console_assistant';

/** The name of who made the plan: the assistant by its own name, any client as registered. */
export function planClientName(plan: Pick<AgentPlan, 'client' | 'via'>): string {
  return plan.client === ASSISTANT_CLIENT || (plan.via === 'assistant' && plan.client === '')
    ? t('pages.admin.agentPlan.clientConsoleAssistant', 'Console assistant')
    : plan.client;
}

export function planNotice(plan: AgentPlan): string {
  switch (plan.state) {
    case 'pending_slots':
      return t('pages.admin.agentPlan.notice.slots', 'This plan waits for a value that only you can enter.');
    case 'applying':
      return t('pages.admin.agentPlan.notice.applying', 'The plan is being applied.');
    case 'applied':
      return t('pages.admin.agentPlan.notice.applied', 'Every step of this plan is done.');
    case 'partially_applied':
      return t(
        'pages.admin.agentPlan.notice.partial',
        'The plan stopped after some of its steps. The steps that are done stay done: there is no undo. Ask your agent for a new plan from the current state.',
      );
    case 'failed':
      return t('pages.admin.agentPlan.notice.failed', 'The plan failed and changed nothing. Ask your agent for a new plan.');
    case 'expired':
      return t(
        'pages.admin.agentPlan.notice.expired',
        'The plan expired: its time ran out, or your roles, the sign-in of the agent or the settings it changes are not as they were. Ask your agent for a new plan.',
      );
    case 'discarded':
      return t('pages.admin.agentPlan.notice.discarded', 'The plan was discarded. It changed nothing.');
    case 'ready':
      return readyNotice(plan);
  }
}

function readyNotice(plan: AgentPlan): string {
  if (plan.decision === 'apply') {
    return t(
      'pages.admin.agentPlan.notice.apply',
      'Only you can apply this plan, here in the console. Read what it changes first.',
    );
  }
  if (plan.decision === 'confirm') {
    return t(
      'pages.admin.agentPlan.notice.confirm',
      'Your agent cannot apply this plan until you confirm it. Read what it changes first. Your confirmation changes nothing by itself.',
    );
  }
  return plan.confirmation === null
    ? t('pages.admin.agentPlan.notice.free', 'Your agent can apply this plan without a confirmation.')
    : t('pages.admin.agentPlan.notice.confirmed', 'You confirmed this plan. Go back to your agent and ask it to apply the plan.');
}
