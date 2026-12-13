/**
 * The 200 examples of `getSecuritySignalAggregates` and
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
    { project_id: 7, count: 5 },
    { project_id: 0, count: 1 },
  ],
  top_agents: [{ agent_id: 31, count: 4 }],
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
