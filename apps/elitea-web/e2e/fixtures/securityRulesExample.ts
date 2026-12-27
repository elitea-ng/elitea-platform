/**
 * The rules the visual spec serves on `GET /console/security_signal_rules`
 * (ADR-0058 E5.13c, issue 2675), from the `v2.yaml` examples: the one rule of
 * the `SecuritySignalRuleList` example (`derived.admin_membership_spread`,
 * on its defaults) and the `SecuritySignalRule` example
 * (`derived.repeated_prompt_attack`, tuned). The pinned container mounts only
 * this app, not the contract; `src/pages/admin/SecurityRules.test.tsx`
 * asserts these still match the contract examples.
 */
const BOUNDS = {
  min_threshold: 1,
  max_threshold: 10000,
  min_window_seconds: 60,
  max_window_seconds: 604800,
  min_multiple: 1,
  max_multiple: 100,
};

export const SECURITY_RULE_SPREAD_EXAMPLE = {
  rule_id: 'derived.admin_membership_spread',
  title: 'One actor writes central memberships into many projects, or gives one account many',
  types: ['access.admin_membership_granted'],
  notify_only: false,
  group_key: 'actor',
  severity: 'high',
  defaults: { enabled: true, threshold: 6, window_seconds: 86400, min_confidence: 'medium', multiple: null },
  effective: { enabled: true, threshold: 6, window_seconds: 86400, min_confidence: 'medium', multiple: null },
  override: null,
  last_fired_at: null,
  bounds: BOUNDS,
  deletable: false,
} as const;

export const SECURITY_RULE_TUNED_EXAMPLE = {
  rule_id: 'derived.repeated_prompt_attack',
  title: 'One person attempts a jailbreak in many runs',
  types: ['content.jailbreak'],
  notify_only: false,
  group_key: 'user',
  severity: 'high',
  defaults: { enabled: true, threshold: 5, window_seconds: 3600, min_confidence: 'medium', multiple: null },
  effective: { enabled: true, threshold: 8, window_seconds: 3600, min_confidence: 'medium', multiple: null },
  override: {
    enabled: true,
    threshold: 8,
    window_seconds: null,
    min_confidence: null,
    multiple: null,
    notify_route_id: null,
    responses: {},
    updated_at: '2026-12-07T10:15:02.418Z',
  },
  last_fired_at: '2026-12-06T16:40:11.902Z',
  bounds: BOUNDS,
  deletable: false,
} as const;

/** The list the visual spec serves: both examples, sorted by id as the server sorts. */
export const SECURITY_RULES_EXAMPLE = { rules: [SECURITY_RULE_SPREAD_EXAMPLE, SECURITY_RULE_TUNED_EXAMPLE] };
