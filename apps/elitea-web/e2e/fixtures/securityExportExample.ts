/**
 * The sinks the visual spec serves on `GET /console/audit_export/sinks`
 * (ADR-0058 E5.10, issue 2412), built from the `v2.yaml` examples: the
 * `AuditExportSink` example (an administrator sink paused for a refused
 * credential) and the one sink of the `AuditExportSinkList` example (an
 * operator sink here, delivering). The pinned container mounts only this
 * app, not the contract; `src/pages/admin/SecurityExport.test.tsx` asserts
 * these still match the contract examples. The paused sink is behind
 * (backlog and lag, issue 3634); the operator sink is at the head.
 */
const SINK_BASE = {
  type: 'webhook',
  enabled: true,
  target: 'https://siem.acme.example/in',
  format: 'elitea',
  framing: 'envelope',
  max_batch_bytes: null,
  auth_mode: 'hmac',
  options: {},
  identity_mode: 'identified',
  pseudonym_key_id: '',
  filter: { sources: [], min_severity: 'low', categories: [], projects: [], types: [] },
  content_level: 'metadata',
  signals_enabled: null,
  secrets_set: ['hmac_keys'],
  delivery: 'active',
  version: 1,
  created_by: '00000000-0000-4000-8000-001000000001',
  updated_by: '00000000-0000-4000-8000-001000000001',
  created_at: '2026-12-11T09:00:00Z',
  updated_at: '2026-12-11T09:00:00Z',
} as const;

/** The `AuditExportSink` example: paused for a refused credential, with two dead letters. */
export const SECURITY_EXPORT_PAUSED_SINK = {
  ...SINK_BASE,
  id: '0b9c7d2e-4f1a-4c55-9d1e-2f6a8e3b7c10',
  name: 'corp_siem',
  origin: 'administrator',
  secrets: [
    { name: 'hmac_keys', set: true, updated_at: '2026-12-11T09:00:00Z' },
    { name: 'pseudonym_key', set: false, updated_at: null },
    { name: 'static_headers', set: false, updated_at: null },
  ],
  health: 'paused',
  paused_reason: 'credential_refused',
  paused_since: '2026-12-12T02:14:05Z',
  last_error_class: 'credential_refused',
  last_error_at: '2026-12-12T08:59:30Z',
  last_success_at: '2026-12-12T02:13:58Z',
  dead_letters: 2,
  dead_letters_redriving: 0,
  backlog: 42,
  lag_seconds: 24605,
  backlog_streams: [
    { stream: 'admin_audit', backlog: 30, lag_seconds: 24605 },
    { stream: 'security_signal', backlog: 12, lag_seconds: 24590 },
  ],
} as const;

/** The `AuditExportSinkList` example's sink, as the operator's environment webhook. */
export const SECURITY_EXPORT_OPERATOR_SINK = {
  ...SINK_BASE,
  id: '3c1e5f70-2a4b-4d6e-8f01-9a2b3c4d5e6f',
  name: 'webhook',
  origin: 'operator',
  secrets: [{ name: 'hmac_keys', set: true, updated_at: '2026-12-11T09:00:00Z' }],
  health: 'ok',
  paused_reason: null,
  paused_since: null,
  last_error_class: null,
  last_error_at: null,
  last_success_at: '2026-12-12T09:00:00Z',
  dead_letters: 0,
  dead_letters_redriving: 0,
  backlog: 0,
  lag_seconds: 0,
  backlog_streams: [{ stream: 'admin_audit', backlog: 0, lag_seconds: 0 }],
} as const;

export const SECURITY_EXPORT_SINKS_EXAMPLE = {
  sinks: [SECURITY_EXPORT_OPERATOR_SINK, SECURITY_EXPORT_PAUSED_SINK],
  total: 2,
};
