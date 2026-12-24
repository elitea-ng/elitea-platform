/**
 * The 200 examples of `getSecuritySignalAggregates`, `getClientHealth` and
 * `getSecuritySignalPosture` in `services/elitea-main/api/openapi/v2.yaml`
 * (ADR-0058 E5.3), as the visual spec serves them: the pinned container
 * mounts only this app, not the contract.
 * `src/pages/admin/SecurityOverview.test.tsx` asserts they still equal the
 * contract examples.
 */
export const SECURITY_SIGNAL_AGGREGATES_EXAMPLE = {
  since: '2026-12-06T10:00:00Z',
  until: '2026-12-07T10:00:00Z',
  bucket: '1h',
  series: [
    { bucket_start: '2026-12-07T08:00:00Z', category: 'prompt', severity: 'high', count: 4 },
    { bucket_start: '2026-12-07T09:00:00Z', category: 'access', severity: 'medium', count: 2 },
  ],
  top_projects: [
    { project_id: '254d24d7-d582-43db-8eba-218657890e39', count: 5 },
    { project_id: 'd5397d9d-f2cd-4809-9f6a-aae5a39dfb61', count: 1 },
  ],
  top_agents: [{ agent_id: '66c32f2a-cf41-4b52-9e60-419965a1015e', count: 4 }],
  top_sources: [
    { source: 'elitea-llm-gateway', count: 4 },
    { source: 'server', count: 2 },
  ],
  open_high_severity: 4,
};

export const SECURITY_SIGNAL_POSTURE_EXAMPLE = {
  entries: [
    {
      id: 'no_prompt_attack_detector_medium',
      source: 'inspection',
      reason: 'no_prompt_attack_detector_medium',
      severity: 'warn',
      message_key: 'admin.security_signals.posture.no_prompt_attack_detector_medium',
      message:
        'no prompt-attack detector of medium confidence or above: the prompt-attack rules and alerts are inactive',
      labels: [],
    },
    {
      id: 'sink_paused:corp_siem',
      source: 'export',
      reason: 'sink_paused',
      severity: 'fail',
      message_key: 'admin.security_signals.posture.sink_paused',
      message:
        'export sink corp_siem is paused: the receiver refuses the credential; its events wait until the credential is rotated',
      labels: ['sink:corp_siem', 'reason:credential_refused', 'since:2026-12-12T02:14:05Z'],
    },
    {
      id: 'no_dedicated_security_recipient',
      source: 'recipients',
      reason: 'no_dedicated_security_recipient',
      severity: 'warn',
      message_key: 'admin.security_signals.posture.no_dedicated_security_recipient',
      message:
        'only the super_admin and admin roles hold security.signals.view: no one has security review as a separate duty; assign the Security auditor role (or a custom role with security.signals.view) to a person',
      labels: [],
    },
  ],
};

/**
 * The 200 example of `getClientHealth` (ADR-0058 E9.12, issue 2704): the
 * Client health card of the same overview. The 24 hours are built from the
 * hours that hold a report; every other hour counts 0, as the route answers.
 */
const CLIENT_HEALTH_REPORTING_HOURS: Readonly<Record<string, { web: number; desktop: number; mobile: number }>> = {
  '2026-12-12T13:00:00Z': { web: 1, desktop: 0, mobile: 0 },
  '2026-12-12T17:00:00Z': { web: 0, desktop: 0, mobile: 1 },
  '2026-12-13T08:00:00Z': { web: 1, desktop: 0, mobile: 0 },
  '2026-12-13T09:00:00Z': { web: 2, desktop: 0, mobile: 0 },
  '2026-12-13T10:00:00Z': { web: 1, desktop: 0, mobile: 0 },
};

export const CLIENT_HEALTH_EXAMPLE = {
  generated_at: '2026-12-13T10:25:00Z',
  oldest_at: '2026-12-12T08:10:00Z',
  newest_at: '2026-12-13T10:15:00Z',
  reports: 6,
  reporting_users: 3,
  level: 'errors',
  kinds: [
    { kind: 'web', policy: 'default_on', reports: 5, reporting_users: 2 },
    { kind: 'desktop', policy: 'forbidden', reports: 0, reporting_users: 0 },
    { kind: 'mobile', policy: 'default_off', reports: 1, reporting_users: 1 },
  ],
  versions: [
    { kind: 'web', platform: 'web', app_version: '1.42.0', reports: 5 },
    { kind: 'mobile', platform: 'ios', app_version: '1.8.1', reports: 1 },
  ],
  hours: Array.from({ length: 24 }, (_, i) => {
    const start = new Date(Date.parse('2026-12-12T11:00:00Z') + i * 3_600_000).toISOString().replace('.000Z', 'Z');
    return { start, ...(CLIENT_HEALTH_REPORTING_HOURS[start] ?? { web: 0, desktop: 0, mobile: 0 }) };
  }),
  top_errors: [
    {
      kind: 'web',
      error_class: 'TypeError',
      route_template: '/agents/:id',
      reports: 3,
      latest_at: '2026-12-13T10:15:00Z',
      latest_support_reference: '4f1c9a2e7b3d4c5e8f9a0b1c2d3e4f5a',
    },
    {
      kind: 'web',
      error_class: 'ChunkLoadError',
      route_template: null,
      reports: 2,
      latest_at: '2026-12-13T09:40:00Z',
      latest_support_reference: null,
    },
    {
      kind: 'mobile',
      error_class: 'NetworkError',
      route_template: '/chat',
      reports: 1,
      latest_at: '2026-12-12T17:20:00Z',
      latest_support_reference: '0a1b2c3d4e5f60718293a4b5c6d7e8f9',
    },
  ],
};
