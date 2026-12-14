/**
 * The form logic of the export sink dialogs (ADR-0058 section 6; E4.17
 * issue 2666, E4.13b issue 2664), without rendering: the form never sends
 * what the route would refuse, and mirrors the route's stable codes.
 */
import { describe, expect, it } from 'vitest';

import {
  backfillBody,
  identityModesMixed,
  sinkCreateBody,
  sinkUpdateBody,
  typedSecrets,
  validateBackfill,
} from './adminSinkBody';
import { ADMIN_SINK_PROFILE, authModesFor, framingsFor, projectSinkProfile } from './adminSinkCatalog';
import {
  emptySinkForm,
  sinkFormOf,
  validateSinkForm,
  type SinkForm,
  type SinkFormContext,
  type SinkRecord,
} from './adminSinkForm';
import { withAuthMode, withFormat, withType } from './adminSinkFormChanges';

const NOW = new Date('2026-12-13T12:00:00Z');
const DAY = 24 * 3600;

const ADMIN: SinkFormContext = {
  profile: ADMIN_SINK_PROFILE,
  deploymentIdentityMode: 'identified',
  editing: undefined,
};

function webhook(patch: Partial<SinkForm> = {}): SinkForm {
  return {
    ...emptySinkForm(ADMIN_SINK_PROFILE, 'identified'),
    name: 'corp_siem',
    target: 'https://siem.acme.example/in',
    secrets: { hmac_keys: 'a-long-hmac-secret-of-at-least-32-bytes' },
    ...patch,
  };
}

const STORED: SinkRecord = {
  id: '0b9c7d2e-4f1a-4c55-9d1e-2f6a8e3b7c10',
  name: 'corp_siem',
  type: 'webhook',
  target: 'https://siem.acme.example/in',
  format: 'elitea',
  framing: 'envelope',
  max_batch_bytes: null,
  auth_mode: 'hmac',
  options: { max_backoff: '10m' },
  enabled: true,
  identity_mode: 'identified',
  content_level: 'metadata',
  filter: { sources: [], min_severity: 'low', categories: [], projects: [], types: [] },
  secrets: [{ name: 'hmac_keys', set: true }],
};

describe('the sink form', () => {
  it('accepts a complete HMAC webhook', () => {
    expect(validateSinkForm(webhook(), ADMIN)).toEqual({});
  });

  it('refuses a splunk_hec sink without ack, and offers only its own framing and auth mode', () => {
    const switched = withFormat(webhook(), 'splunk_hec');
    // The HMAC key typed for the previous mode does not follow the switch.
    expect(switched.secrets).toEqual({});
    const hec = { ...switched, secrets: { hec_token: 'token-12345678' } };
    expect(hec.authMode).toBe('hec_token');
    expect(hec.framing).toBe('envelope');
    expect(framingsFor('webhook', 'splunk_hec')).toEqual(['envelope']);
    expect(authModesFor('webhook', 'splunk_hec')).toEqual(['hec_token']);
    expect(authModesFor('webhook', 'elitea')).not.toContain('hec_token');
    const target = { target: 'https://splunk.acme.example:8088/services/collector/event' };
    expect(validateSinkForm({ ...hec, ...target }, ADMIN)).toEqual({ hecAck: 'hec_ack_required' });
    expect(validateSinkForm({ ...hec, ...target, hecAck: 'required' }, ADMIN)).toEqual({});
  });

  it('refuses a fifth static header', () => {
    const four = [1, 2, 3, 4].map((n) => ({ name: `X-Header-${n}`, value: `v${n}` }));
    const form = webhook({ authMode: 'static_header', secrets: {}, headers: four });
    expect(validateSinkForm(form, ADMIN)).toEqual({});
    const five = { ...form, headers: [...four, { name: 'X-Header-5', value: 'v5' }] };
    expect(validateSinkForm(five, ADMIN)).toEqual({ 'secret.static_headers': 'static_headers_too_many' });
  });

  it('requires a reason for identified under a pseudonymous deployment default', () => {
    const ctx: SinkFormContext = { ...ADMIN, deploymentIdentityMode: 'pseudonymous' };
    expect(validateSinkForm(webhook({ identityMode: 'pseudonymous' }), ctx)).toEqual({});
    expect(validateSinkForm(webhook({ identityMode: 'identified' }), ctx)).toEqual({
      reason: 'reidentify_reason_required',
    });
    expect(validateSinkForm(webhook({ identityMode: 'identified', reason: 'Incident 42' }), ctx)).toEqual({});
    // An identified sink that stays identified is not asked again.
    expect(validateSinkForm(sinkFormOf(STORED, ADMIN_SINK_PROFILE), { ...ctx, editing: STORED })).toEqual({});
    // No reason under an identified default.
    expect(validateSinkForm(webhook({ identityMode: 'identified' }), ADMIN)).toEqual({});
  });

  it('refuses a plain http target unless the egress allowlist names the receiver', () => {
    const http = webhook({ target: 'http://receiver.e2e.test:8080/in' });
    expect(validateSinkForm(http, ADMIN)).toEqual({ target: 'sink_http_needs_allowlist' });
    expect(validateSinkForm({ ...http, egressAllowlist: '172.16.0.0/12' }, ADMIN)).toEqual({});
    expect(validateSinkForm(webhook({ target: 'https://siem.acme.example/in?token=x' }), ADMIN)).toEqual({
      target: 'invalid_sink_definition',
    });
  });

  it('requires a secret on create, and keeps a stored one on edit', () => {
    expect(validateSinkForm(webhook({ secrets: {} }), ADMIN)).toEqual({ 'secret.hmac_keys': 'sink_secret_required' });
    expect(validateSinkForm(webhook({ secrets: { hmac_keys: 'too-short' } }), ADMIN)).toEqual({
      'secret.hmac_keys': 'sink_secret_invalid',
    });
    const edit: SinkFormContext = { ...ADMIN, editing: STORED };
    const form = sinkFormOf(STORED, ADMIN_SINK_PROFILE);
    expect(form.secrets).toEqual({});
    expect(validateSinkForm(form, edit)).toEqual({});
    expect(typedSecrets(form, STORED, NOW)).toEqual({});
    // Replace opens the field, and then it must be filled.
    expect(validateSinkForm({ ...form, replacing: ['hmac_keys'] }, edit)).toEqual({
      'secret.hmac_keys': 'sink_secret_required',
    });
  });

  it('always sends the identity mode on create, and builds the HMAC key document', () => {
    const body = sinkCreateBody(webhook(), ADMIN, NOW);
    expect(body.identity_mode).toBe('identified');
    expect(JSON.parse((body.secrets as { hmac_keys: string }).hmac_keys)).toEqual({
      keys: [{ id: 'k1', secret: 'a-long-hmac-secret-of-at-least-32-bytes', created: NOW.toISOString() }],
    });
  });

  it('sends no secret and no identity mode on an edit that changes neither, and keeps unknown options', () => {
    const edit: SinkFormContext = { ...ADMIN, editing: STORED };
    const body = sinkUpdateBody({ ...sinkFormOf(STORED, ADMIN_SINK_PROFILE), sources: 'security_audit' }, edit, NOW);
    expect(body).not.toHaveProperty('secrets');
    expect(body).not.toHaveProperty('identity_mode');
    expect(body.options).toEqual({ max_backoff: '10m' });
    expect(body.filter).toMatchObject({ sources: ['security_audit'], min_severity: 'low' });
  });

  it('caps the project form at the platform ceilings', () => {
    const profile = projectSinkProfile('pseudonymous', 'reference');
    expect(profile.identityModes).toEqual(['pseudonymous']);
    expect(profile.contentLevels).toEqual(['metadata', 'reference']);
    expect(profile.formats('webhook')).toEqual(['elitea', 'ocsf']);
    const ctx: SinkFormContext = { profile, deploymentIdentityMode: 'pseudonymous', editing: undefined };
    const form = {
      ...emptySinkForm(profile, 'pseudonymous'),
      name: 'team_siem',
      target: 'https://siem.team.example/in',
      secrets: { hmac_keys: 'a-project-secret-of-at-least-32-bytes' },
    };
    expect(validateSinkForm(form, ctx)).toEqual({});
    expect(validateSinkForm({ ...form, identityMode: 'identified' }, ctx)).toMatchObject({
      identityMode: 'sink_above_identity_ceiling',
    });
    expect(validateSinkForm({ ...form, contentLevel: 'excerpt' }, ctx)).toEqual({
      contentLevel: 'sink_above_content_ceiling',
    });
    expect(sinkCreateBody(form, ctx, NOW).filter).not.toHaveProperty('projects');
  });
});

describe('the mixed identity mode warning', () => {
  it('fires when the platform sinks would hold both modes', () => {
    expect(identityModesMixed([], 'identified')).toBe(false);
    expect(identityModesMixed(['identified'], 'identified')).toBe(false);
    expect(identityModesMixed(['identified'], 'pseudonymous')).toBe(true);
    expect(identityModesMixed(['identified', 'pseudonymous'], 'identified')).toBe(true);
  });
});

describe('the backfill form', () => {
  const bound = 30 * DAY;

  it('refuses a start older than the bound, in the future, or without a reason', () => {
    expect(validateBackfill({ from: '2026-12-12T12:00:00Z', reason: 'Incident 42' }, NOW, bound)).toEqual({});
    expect(validateBackfill({ from: '2026-11-01T00:00:00Z', reason: 'Incident 42' }, NOW, bound)).toEqual({
      from: 'backfill_start_too_old',
    });
    expect(validateBackfill({ from: '2026-12-14T00:00:00Z', reason: 'Incident 42' }, NOW, bound)).toEqual({
      from: 'backfill_start_in_future',
    });
    expect(validateBackfill({ from: '2026-12-12T12:00:00Z', reason: '  ' }, NOW, bound)).toEqual({
      reason: 'backfill_reason_required',
    });
  });

  it('sends the start as an instant', () => {
    expect(backfillBody({ from: '2026-12-12T12:00:00Z', reason: ' Incident 42 ' })).toEqual({
      from: '2026-12-12T12:00:00.000Z',
      reason: 'Incident 42',
    });
  });

  it('drops typed credentials, the batch limit and the allowlist when the type changes', () => {
    const typed = webhook({
      maxBatchBytes: '100000',
      egressAllowlist: 'siem.acme.example',
      authMode: 'static_header',
      headers: [{ name: 'Authorization', value: 'Bearer typed' }],
    });
    const otlp = withType(typed, 'otlp', ADMIN_SINK_PROFILE);
    expect(otlp.headers).toEqual([{ name: '', value: '' }]);
    expect(otlp.secrets).toEqual({});
    expect(otlp.maxBatchBytes).toBe('');
    expect(otlp.egressAllowlist).toBe('');
    expect(withAuthMode(typed, 'hmac').headers).toEqual([{ name: '', value: '' }]);
  });

  it('keeps a stored content level above a lowered ceiling, and sends it only when changed', () => {
    const profile = projectSinkProfile('pseudonymous', 'metadata');
    const stored = { ...STORED, content_level: 'excerpt' };
    const form = sinkFormOf(stored, profile);
    expect(form.contentLevel).toBe('excerpt');
    const ctx: SinkFormContext = { profile, deploymentIdentityMode: 'pseudonymous', editing: stored };
    expect(validateSinkForm(form, ctx)).not.toHaveProperty('contentLevel');
    expect(sinkUpdateBody(form, ctx, NOW)).not.toHaveProperty('content_level');
    expect(sinkUpdateBody({ ...form, contentLevel: 'metadata' }, ctx, NOW)).toMatchObject({
      content_level: 'metadata',
    });
  });
});
