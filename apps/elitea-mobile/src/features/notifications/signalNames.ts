/**
 * Security signal types in words, the same as the web's (`features/notifications/lib/signalNames.ts`
 * of elitea-web). A type that is not listed reads as its category, an unknown category as "Security
 * signal": people never see the raw name in the inbox.
 */
const NAMES: Readonly<Record<string, string>> = {
  'platform.chain_broken': 'Audit chain check failed',
  'platform.control_disabled': 'A detection control was weakened',
  'platform.export_degraded': 'Audit export is degraded',
  'platform.inspection_disabled': 'Content inspection is off',
  'platform.kill_switch_selftest_failed': 'Kill switch self-test failed',
  'platform.llm_route_changed': 'A global model provider changed',
  'platform.signal_dropped': 'Security signals were dropped',
  'platform.sink_changed': 'An export destination changed',
  'platform.sink_test': 'Export destination test',
  'access.admin_local_signin': 'Administrator signed in with a password',
  'access.admin_membership_granted': 'Membership added by someone outside the project',
  'access.admin_role_changed': 'An administrator role changed',
  'access.agent_admin_critical_applied': 'A critical administration change was applied',
  'access.authn_failed': 'A sign-in was refused',
  'access.authz_denied': 'A request was not allowed',
  'access.break_glass_activated': 'Break-glass access started',
  'access.break_glass_refused': 'Break-glass access was refused',
  'access.break_glass_review_overdue': 'A break-glass review is overdue',
  'access.credential_denied': 'A credential request was denied',
  'access.cross_tenant': 'Access to another project was refused',
  'access.delegation_refused': 'A delegation was refused',
  'access.escalation_refused': 'A role change was refused',
  'derived.admin_membership_spread': 'One person added members to many projects',
  'derived.agent_admin_refusal_burst': 'Many administration calls were refused',
  'derived.authn_burst': 'Repeated failed sign-ins',
  'derived.authn_spray': 'Failed sign-ins across many accounts',
  'derived.authz_probe': 'Someone is probing for access',
  'derived.egress_probe': 'A run tried many outbound hosts',
  'derived.guardrail_fail_open': 'A guardrail keeps failing open',
  'derived.injection_author': 'One author keeps injecting content',
  'derived.injection_source': 'Injected content reached several runs',
  'derived.local_injection': 'Injections in desktop turns',
  'derived.repeated_prompt_attack': 'Repeated prompt attacks by one user',
  'derived.secret_exposure': 'A secret appeared in agent output',
  'content.exfil_url': 'A link that carries data out was found',
  'content.guardrail_unavailable': 'A guardrail could not run',
  'content.jailbreak': 'Jailbreak attempt',
  'content.pii': 'Personal data was found',
  'content.policy_violation': 'Harmful content was reported',
  'content.prompt_injection': 'Prompt injection was found',
  'content.secret': 'A secret was found in content',
  'resource.breaker_tripped': 'An agent breaker tripped',
  'resource.budget_exceeded': 'A budget refused a call',
  'resource.cap_reached': 'A run reached its cap',
  'resource.rate_limited': 'A rate limit was reached',
  'resource.user_restricted': 'A person was restricted',
  'egress.host_refused': 'An outbound connection was refused',
  'sandbox.violation': 'A sandbox rule was broken',
  'tool.definition_changed': 'A tool changed after it was approved',
};

const CATEGORIES: Readonly<Record<string, string>> = {
  access: 'Access signal',
  content: 'Content signal',
  derived: 'Pattern signal',
  device: 'Device signal',
  egress: 'Outbound signal',
  platform: 'Platform signal',
  resource: 'Limit signal',
  sandbox: 'Sandbox signal',
  tool: 'Tool signal',
};

/** The words for a signal type. */
export function signalTypeName(signalType: unknown): string {
  if (typeof signalType !== 'string') return 'Security signal';
  if (Object.hasOwn(NAMES, signalType)) return NAMES[signalType] ?? 'Security signal';
  const category = signalType.split('.')[0] ?? '';
  return (Object.hasOwn(CATEGORIES, category) ? CATEGORIES[category] : undefined) ?? 'Security signal';
}
