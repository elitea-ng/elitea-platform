import { t } from '@/shared/i18n';

/**
 * A security signal type in words. The server sends the type ("platform.
 * chain_broken") and a sentence that repeats it; people read this name
 * instead. A type that is not listed reads as its category ("Access
 * signal"), and a category that is not listed reads as "Security signal":
 * the raw name never shows. `signalNames.test.ts` keeps every floor type
 * of the registry in this list.
 */
const NAMES: Readonly<Record<string, () => string>> = {
  'platform.chain_broken': () => t('notifications.signal.platform.chain_broken', 'Audit chain check failed'),
  'platform.control_disabled': () => t('notifications.signal.platform.control_disabled', 'A detection control was weakened'),
  'platform.export_degraded': () => t('notifications.signal.platform.export_degraded', 'Audit export is degraded'),
  'platform.inspection_disabled': () => t('notifications.signal.platform.inspection_disabled', 'Content inspection is off'),
  'platform.kill_switch_selftest_failed': () => t('notifications.signal.platform.kill_switch_selftest_failed', 'Kill switch self-test failed'),
  'platform.llm_route_changed': () => t('notifications.signal.platform.llm_route_changed', 'A global model provider changed'),
  'platform.signal_dropped': () => t('notifications.signal.platform.signal_dropped', 'Security signals were dropped'),
  'platform.sink_changed': () => t('notifications.signal.platform.sink_changed', 'An export destination changed'),
  'platform.sink_test': () => t('notifications.signal.platform.sink_test', 'Export destination test'),
  'access.admin_local_signin': () => t('notifications.signal.access.admin_local_signin', 'Administrator signed in with a password'),
  'access.admin_membership_granted': () => t('notifications.signal.access.admin_membership_granted', 'Membership added by someone outside the project'),
  'access.admin_role_changed': () => t('notifications.signal.access.admin_role_changed', 'An administrator role changed'),
  'access.agent_admin_critical_applied': () => t('notifications.signal.access.agent_admin_critical_applied', 'A critical administration change was applied'),
  'access.authn_failed': () => t('notifications.signal.access.authn_failed', 'A sign-in was refused'),
  'access.authz_denied': () => t('notifications.signal.access.authz_denied', 'A request was not allowed'),
  'access.break_glass_activated': () => t('notifications.signal.access.break_glass_activated', 'Break-glass access started'),
  'access.break_glass_refused': () => t('notifications.signal.access.break_glass_refused', 'Break-glass access was refused'),
  'access.break_glass_review_overdue': () => t('notifications.signal.access.break_glass_review_overdue', 'A break-glass review is overdue'),
  'access.credential_denied': () => t('notifications.signal.access.credential_denied', 'A credential request was denied'),
  'access.cross_tenant': () => t('notifications.signal.access.cross_tenant', 'Access to another project was refused'),
  'access.delegation_refused': () => t('notifications.signal.access.delegation_refused', 'A delegation was refused'),
  'access.escalation_refused': () => t('notifications.signal.access.escalation_refused', 'A role change was refused'),
  'derived.admin_membership_spread': () => t('notifications.signal.derived.admin_membership_spread', 'One person added members to many projects'),
  'derived.agent_admin_refusal_burst': () => t('notifications.signal.derived.agent_admin_refusal_burst', 'Many administration calls were refused'),
  'derived.authn_burst': () => t('notifications.signal.derived.authn_burst', 'Repeated failed sign-ins'),
  'derived.authn_spray': () => t('notifications.signal.derived.authn_spray', 'Failed sign-ins across many accounts'),
  'derived.authz_probe': () => t('notifications.signal.derived.authz_probe', 'Someone is probing for access'),
  'derived.egress_probe': () => t('notifications.signal.derived.egress_probe', 'A run tried many outbound hosts'),
  'derived.guardrail_fail_open': () => t('notifications.signal.derived.guardrail_fail_open', 'A guardrail keeps failing open'),
  'derived.injection_author': () => t('notifications.signal.derived.injection_author', 'One author keeps injecting content'),
  'derived.injection_source': () => t('notifications.signal.derived.injection_source', 'Injected content reached several runs'),
  'derived.local_injection': () => t('notifications.signal.derived.local_injection', 'Injections in desktop turns'),
  'derived.repeated_prompt_attack': () => t('notifications.signal.derived.repeated_prompt_attack', 'Repeated prompt attacks by one user'),
  'derived.secret_exposure': () => t('notifications.signal.derived.secret_exposure', 'A secret appeared in agent output'),
  'content.exfil_url': () => t('notifications.signal.content.exfil_url', 'A link that carries data out was found'),
  'content.guardrail_unavailable': () => t('notifications.signal.content.guardrail_unavailable', 'A guardrail could not run'),
  'content.jailbreak': () => t('notifications.signal.content.jailbreak', 'Jailbreak attempt'),
  'content.pii': () => t('notifications.signal.content.pii', 'Personal data was found'),
  'content.policy_violation': () => t('notifications.signal.content.policy_violation', 'Harmful content was reported'),
  'content.prompt_injection': () => t('notifications.signal.content.prompt_injection', 'Prompt injection was found'),
  'content.secret': () => t('notifications.signal.content.secret', 'A secret was found in content'),
  'resource.breaker_tripped': () => t('notifications.signal.resource.breaker_tripped', 'An agent breaker tripped'),
  'resource.budget_exceeded': () => t('notifications.signal.resource.budget_exceeded', 'A budget refused a call'),
  'resource.cap_reached': () => t('notifications.signal.resource.cap_reached', 'A run reached its cap'),
  'resource.rate_limited': () => t('notifications.signal.resource.rate_limited', 'A rate limit was reached'),
  'resource.user_restricted': () => t('notifications.signal.resource.user_restricted', 'A person was restricted'),
  'egress.host_refused': () => t('notifications.signal.egress.host_refused', 'An outbound connection was refused'),
  'sandbox.violation': () => t('notifications.signal.sandbox.violation', 'A sandbox rule was broken'),
  'tool.definition_changed': () => t('notifications.signal.tool.definition_changed', 'A tool changed after it was approved'),
};

const CATEGORIES: Readonly<Record<string, () => string>> = {
  access: () => t('notifications.signal.category.access', 'Access signal'),
  content: () => t('notifications.signal.category.content', 'Content signal'),
  derived: () => t('notifications.signal.category.derived', 'Pattern signal'),
  device: () => t('notifications.signal.category.device', 'Device signal'),
  egress: () => t('notifications.signal.category.egress', 'Outbound signal'),
  platform: () => t('notifications.signal.category.platform', 'Platform signal'),
  resource: () => t('notifications.signal.category.resource', 'Limit signal'),
  sandbox: () => t('notifications.signal.category.sandbox', 'Sandbox signal'),
  tool: () => t('notifications.signal.category.tool', 'Tool signal'),
};

/** The words for a signal type; the category (the type's first part, or the meta's `category`) when the type is new. */
export function signalTypeName(signalType: string | undefined, category?: string): string {
  if (signalType !== undefined) {
    const named = NAMES[signalType];
    if (named !== undefined) return named();
  }
  const key = category ?? signalType?.split('.')[0] ?? '';
  const named = Object.hasOwn(CATEGORIES, key) ? CATEGORIES[key] : undefined;
  return named === undefined ? t('notifications.signal.other', 'Security signal') : named();
}

export function namedSignalTypes(): readonly string[] {
  return Object.keys(NAMES);
}
