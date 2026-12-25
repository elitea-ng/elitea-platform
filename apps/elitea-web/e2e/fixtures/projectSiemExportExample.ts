/**
 * What the project SIEM export visual case serves (ADR-0058 E4.13b, issue
 * 2664), built from the `v2.yaml` examples: the `ProjectAuditExportSettings`
 * example (project sinks allowed, pseudonymous and metadata ceilings) and
 * the `ProjectAuditExportSink` example (`team_siem`, delivering). The pinned
 * container mounts only this app, not the contract;
 * `src/pages/settings/ProjectSiemExport.test.tsx` asserts these still match
 * the contract examples.
 */
export const PROJECT_SIEM_SETTINGS_EXAMPLE = {
  project_sinks_enabled: true,
  identity_ceiling: 'pseudonymous',
  content_ceiling: 'metadata',
} as const;

export const PROJECT_SIEM_SINK_EXAMPLE = {
  id: '0b9c7d2e-4f1a-4c55-9d1e-2f6a8e3b7c11',
  name: 'team_siem',
  type: 'webhook',
  enabled: true,
  target: 'https://siem.team.example/in',
  format: 'elitea',
  framing: 'envelope',
  max_batch_bytes: null,
  auth_mode: 'hmac',
  options: {},
  identity_mode: 'pseudonymous',
  filter: { sources: [], min_severity: 'low', categories: [], types: [] },
  content_level: 'metadata',
  secrets: [
    { name: 'hmac_keys', set: true, updated_at: '2026-12-13T09:00:00Z' },
    { name: 'pseudonym_key', set: true, updated_at: '2026-12-13T09:00:00Z' },
  ],
  secrets_set: ['hmac_keys', 'pseudonym_key'],
  delivery: 'active',
  health: 'ok',
  paused_reason: null,
  paused_since: null,
  last_error_class: null,
  last_error_at: null,
  last_success_at: '2026-12-13T09:10:00Z',
  dead_letters: 0,
  version: 1,
  created_by: '00000000-0000-4000-8000-001000000041',
  updated_by: '00000000-0000-4000-8000-001000000041',
  created_at: '2026-12-13T09:00:00Z',
  updated_at: '2026-12-13T09:00:00Z',
} as const;
