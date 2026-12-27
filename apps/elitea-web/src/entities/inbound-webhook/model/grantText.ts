import type { InboundWebhookGrant, InboundWebhookGrantCandidate, InboundWebhookGrantCandidates } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

/**
 * The words of "run without asking" (ADR-0069 decision 14). The server decides
 * every one of these facts and sends a reason; this file only says the reason
 * in the person's language. A reason this file does not know is shown as the
 * generic refusal, never as the raw code.
 */

/** The sentence the owner confirms, and the sentence the docs print. */
export function residualRiskSentence(): string {
  return t('entities.inboundWebhook.grant.risk', 'Private data can be posted to a place the outsider can read.');
}

type Blocked = NonNullable<InboundWebhookGrantCandidates['blocked_by']>;

const BLOCKED_TEXT: Record<Blocked, () => string> = {
  webhook_not_owner: () =>
    t('entities.inboundWebhook.grant.blocked.notOwner', 'Only the owner of a webhook can let it run without asking.'),
  webhook_not_active: () =>
    t('entities.inboundWebhook.grant.blocked.notActive', 'Only an active webhook can run without asking. Resume it first.'),
  not_an_agent: () =>
    t('entities.inboundWebhook.grant.blocked.notAgent', 'Only the webhook of an agent can run without asking. A pipeline webhook always asks.'),
  unsigned_mode: () =>
    t(
        'entities.inboundWebhook.grant.blocked.unsigned',
        'The webhook must check a signature on each call. A secret that is only sent as a bearer token is not enough. Make a webhook with a signed mode.',
      ),
  base_version: () =>
    t('entities.inboundWebhook.grant.blocked.base', 'A webhook can run without asking only on a released version, not on the draft. Move it to a release.'),
  webhook_grant_forbidden: () =>
    t('entities.inboundWebhook.grant.blocked.platform', 'The platform administrator does not allow a webhook to run without asking.'),
  webhook_grant_project_off: () =>
    t('entities.inboundWebhook.grant.blocked.project', 'This project does not allow a webhook to run without asking. A project administrator can turn it on in Settings.'),
  webhook_grant_exists: () =>
    t('entities.inboundWebhook.grant.blocked.exists', 'This webhook already runs without asking. Withdraw that first to make a new choice.'),
  nested_agent: () =>
    t('entities.inboundWebhook.grant.blocked.nested', 'An agent that calls another agent, or has two toolkits with the same name, cannot run without asking.'),
  mandate_required: () =>
    t('entities.inboundWebhook.grant.blocked.mandate', 'Under credential governance the webhook needs an active mandate first.'),
};

/** Why a webhook cannot take a grant at all, as the candidates answer says it. */
export function blockedText(reason: Blocked): string {
  return BLOCKED_TEXT[reason]();
}

type Reason = NonNullable<InboundWebhookGrantCandidate['reason']>;

const REASON_TEXT: Record<Reason, () => string> = {
  category_not_allowed: () =>
    t('entities.inboundWebhook.grant.reason.category', 'Only a tool that writes or sends can run without asking. A delete, a payment and a code run always ask.'),
  category_withheld: () =>
    t('entities.inboundWebhook.grant.reason.withheld', 'An administrator does not let this kind of tool run without asking.'),
  tier_not_allowed: () =>
    t('entities.inboundWebhook.grant.reason.tier', 'An agent at the critical tier always asks.'),
  tier_requires_hitl: () =>
    t('entities.inboundWebhook.grant.reason.hitl', 'The approval policy requires a person to approve this kind of tool at the tier of this agent.'),
  conditional_candidate: () =>
    t('entities.inboundWebhook.grant.reason.untrusted', 'This tool asks only after the agent has read content from outside, so a grant cannot cover it.'),
  guardrail_sensitive: () =>
    t(
      'entities.inboundWebhook.grant.reason.guardrail',
      'An administrator marked this tool as sensitive. A choice lifts only the approval of the approval policy, never a guardrail, so this tool always asks.',
    ),
  target_list_required: () =>
    t('entities.inboundWebhook.grant.reason.targets', 'Its toolkit has no list of allowed targets. Set the list on the toolkit first.'),
  any_target_not_allowed_governed: () =>
    t('entities.inboundWebhook.grant.reason.governed', 'Under credential governance a tool must have a list of allowed targets.'),
};

/** Why one tool cannot be named. */
export function reasonText(reason: Reason): string {
  return REASON_TEXT[reason]();
}

/** Why a run would stop at a tool. */
export function stopsText(stops: readonly string[]): string {
  const words = stops.map((stop) => {
    switch (stop) {
      case 'policy':
        return t('entities.inboundWebhook.grant.stops.policy', 'the approval policy names it');
      case 'untrusted_input':
        return t('entities.inboundWebhook.grant.stops.untrusted', 'it asks after content from outside');
      default:
        return t('entities.inboundWebhook.grant.stops.guardrail', 'an administrator marked it as sensitive');
    }
  });
  return t('entities.inboundWebhook.grant.stops.line', 'A run stops here because {{why}}.', { why: words.join('; ') });
}

/** What the list says when no tool would stop a run. */
export function emptyListText(tier: InboundWebhookGrantCandidates['tier']): string {
  if (tier === 'critical') {
    return t('entities.inboundWebhook.grant.empty.critical', 'This agent is at the critical tier. Every sensitive step asks a person, and nothing can run without asking.');
  }
  if (tier === 'high') {
    return t('entities.inboundWebhook.grant.empty.high', 'None of the tools of this version would stop a run, so there is nothing to name.');
  }
  return t(
    'entities.inboundWebhook.grant.empty.lower',
    'This agent is at the {{tier}} tier. At this tier the approval policy does not stop a run at a tool that writes or sends, so there is nothing to name.',
    { tier: tierText(tier) },
  );
}

function tierText(tier: InboundWebhookGrantCandidates['tier']): string {
  switch (tier) {
    case 'low':
      return t('entities.inboundWebhook.grant.tier.low', 'low');
    case 'medium':
      return t('entities.inboundWebhook.grant.tier.medium', 'medium');
    case 'high':
      return t('entities.inboundWebhook.grant.tier.high', 'high');
    case 'critical':
      return t('entities.inboundWebhook.grant.tier.critical', 'critical');
  }
}

export function categoryText(category: InboundWebhookGrantCandidate['category']): string {
  switch (category) {
    case 'external_send':
      return t('entities.inboundWebhook.grant.category.send', 'Sends');
    case 'write':
      return t('entities.inboundWebhook.grant.category.write', 'Writes');
    case 'delete':
      return t('entities.inboundWebhook.grant.category.delete', 'Deletes');
    case 'payment':
      return t('entities.inboundWebhook.grant.category.payment', 'Pays');
    case 'code_execution':
      return t('entities.inboundWebhook.grant.category.code', 'Runs code');
    case 'read':
      return t('entities.inboundWebhook.grant.category.read', 'Reads');
  }
}

const OWNER_LOST = () => t('entities.inboundWebhook.grant.lapse.owner', 'the owner changed or lost access');
const TOOLS_CHANGED = () => t('entities.inboundWebhook.grant.lapse.tools', 'the tools or the rules for them changed');
const SECRET_CHANGED = () => t('entities.inboundWebhook.grant.lapse.secret', 'the secret or the way the webhook is signed changed');
const SWITCH_OFF = () => t('entities.inboundWebhook.grant.lapse.switch', 'a switch was turned off');
const STOPPED = () => t('entities.inboundWebhook.grant.lapse.stopped', 'the webhook, the agent or its mandate stopped');

const LAPSE_TEXT: Readonly<Record<string, () => string>> = {
  owner_change: OWNER_LOST,
  owner_lost_access: OWNER_LOST,
  version_moved: () => t('entities.inboundWebhook.grant.lapse.version', 'the webhook moved to another version'),
  tools_changed: TOOLS_CHANGED,
  policy_changed: TOOLS_CHANGED,
  secret_changed: SECRET_CHANGED,
  auth_mode_changed: SECRET_CHANGED,
  expired: () => t('entities.inboundWebhook.grant.lapse.expired', 'it expired'),
  platform_switch_off: SWITCH_OFF,
  project_switch_off: SWITCH_OFF,
  webhook_suspended: STOPPED,
  webhook_revoked: STOPPED,
  agent_suspended: STOPPED,
  mandate_ended: STOPPED,
};

/** Why a grant that is no longer active ended; a reason this build does not know reads as a general one. */
function lapseText(reason: string | undefined): string {
  const text = reason === undefined ? undefined : LAPSE_TEXT[reason];
  return text === undefined ? t('entities.inboundWebhook.grant.lapse.other', 'something it depended on changed') : text();
}

const GENERIC = () => t('entities.inboundWebhook.error.generic', 'That change could not be saved. Try again.');

/** The words for a refusal of the create route that is about the request, not about the webhook or a tool. */
const REFUSAL_TEXT: Readonly<Record<string, () => string>> = {
  tool_not_resolved: () => t('entities.inboundWebhook.grantError.notResolved', 'This tool is not one the version can call now. The tools changed; open the dialog again.'),
  targets_differ: () => t('entities.inboundWebhook.grantError.targetsDiffer', 'The allowed targets of the toolkit changed. Open the dialog again and confirm the new list.'),
  any_target_not_confirmed: () => t('entities.inboundWebhook.grantError.anyTarget', 'Confirm that a tool with no list of allowed targets can reach every target its credential reaches.'),
  private_data_not_confirmed: () => t('entities.inboundWebhook.grantError.privateData', 'Confirm the warning about private data first.'),
};

/** A choice that no longer holds, with what changed when the server said it. */
function noLongerHolds(lapse: string | undefined): string {
  return lapse === undefined
    ? t('entities.inboundWebhook.grantError.noLonger', 'What the choice was made for has changed, so it ended. Make a new one.')
    : t('entities.inboundWebhook.grantError.noLongerWhy', 'The choice ended because {{why}}. Make a new one.', { why: lapseText(lapse) });
}

/** The words for a refused grant: the `reason` the create route sent, and the tool it is about. */
export function grantRefusalText(reason: string | undefined, tool: string | undefined, lapse?: string): string {
  if (reason === undefined) return GENERIC();
  if (reason === 'no_longer_holds') return noLongerHolds(lapse);
  const own = REFUSAL_TEXT[reason] ?? (reason in BLOCKED_TEXT ? () => blockedText(reason as Blocked) : undefined) ?? (reason in REASON_TEXT ? () => reasonText(reason as Reason) : undefined);
  if (own === undefined) return GENERIC();
  const text = own();
  return tool === undefined ? text : t('entities.inboundWebhook.grantError.tool', '{{tool}}: {{text}}', { tool, text });
}

const CODE_TEXT: Readonly<Record<string, () => string>> = {
  webhook_grant_forbidden: () => blockedText('webhook_grant_forbidden'),
  webhook_grant_project_off: () => blockedText('webhook_grant_project_off'),
  webhook_grant_exists: () => blockedText('webhook_grant_exists'),
  webhook_grant_not_found: () => t('entities.inboundWebhook.grantError.notFound', 'This webhook has no choice to withdraw. The list was refreshed.'),
  webhook_grant_invalid: () => t('entities.inboundWebhook.grantError.invalid', 'The tools, the end date or the limits are not valid. Check them and try again.'),
};

/** The words for the other codes of the grant routes, or undefined for a code that is not one of them. */
export function grantCodeText(code: string): string | undefined {
  return CODE_TEXT[code]?.();
}

/** The grant row of a list: what it says in one line. */
export function grantLine(state: InboundWebhookGrant['state'], whenText: string, lapse: string | undefined): string {
  if (state === 'active') {
    return t('entities.inboundWebhook.grant.line.active', 'Runs without asking until {{when}}', { when: whenText });
  }
  if (state === 'lapsed') {
    return t('entities.inboundWebhook.grant.line.lapsed', 'Asks again: {{why}}', { why: lapseText(lapse) });
  }
  return t('entities.inboundWebhook.grant.line.withdrawn', 'Asks: the choice was withdrawn');
}
