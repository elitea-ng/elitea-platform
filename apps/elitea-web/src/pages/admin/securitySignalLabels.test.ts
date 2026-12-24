/**
 * The actor-role and origin labels (ADR-0058 decision 3, E5.4a, issue 2406)
 * as a table: an affected actor is never the source, a finding in the
 * actor's own content says so, a client origin says who reported it.
 */
import { describe, expect, it } from 'vitest';

import { auditLinkFilters } from './auditLinkFilters';
import {
  actorPlacement,
  auditTrailHref,
  confidenceLabel,
  severityLabel,
  signalAboutLabels,
  signalTypeText,
  triageLabel,
  type SignalAboutInput,
} from './securitySignalLabels';

const CASES: readonly (readonly [string, SignalAboutInput, readonly string[]])[] = [
  ['an affected actor', { type: 'content.prompt_injection', origin: 'server', actorRole: 'affected' }, ['affected']],
  ['a subject actor', { type: 'access.authz_denied', origin: 'server', actorRole: 'subject' }, ['source']],
  ['a role this build does not know', { type: 'access.authz_denied', origin: 'server', actorRole: 'witness' }, ['role']],
  ["the caller's own jailbreak attempt", { type: 'content.jailbreak', origin: 'server', actorRole: 'subject' }, ['source', 'own-content']],
  ['a jailbreak met by an affected actor', { type: 'content.jailbreak', origin: 'server', actorRole: 'affected' }, ['affected']],
  ['a jailbreak a client reported', { type: 'content.jailbreak', origin: 'client', actorRole: 'subject' }, ['source', 'client']],
  ['a self-supplied provenance', { type: 'content.secret', origin: 'server', actorRole: 'subject', selfSupplied: true }, ['source', 'own-content']],
  ['a client-attested signal', { type: 'content.prompt_injection', origin: 'client_attested', actorRole: 'affected' }, ['affected', 'desktop']],
  ['a client signal', { type: 'device.csp_violation', origin: 'client', actorRole: 'subject' }, ['source', 'client']],
];

describe('signalAboutLabels', () => {
  it.each(CASES)('%s', (_name, input, keys) => {
    expect(signalAboutLabels(input).map((label) => label.key)).toEqual(keys);
  });

  it('never places an actor that is not the subject in the source column', () => {
    expect(actorPlacement('subject')).toBe('source');
    expect(actorPlacement('affected')).toBe('affected');
    expect(actorPlacement('')).toBe('other');
    expect(actorPlacement('witness')).toBe('other');
  });
});

describe('a value this build does not know', () => {
  it('is shown as it is, never as a known one', () => {
    expect(severityLabel('urgent')).toBe('Unknown (urgent)');
    expect(severityLabel('info')).toBe('Info');
    expect(triageLabel('escalated')).toBe('Unknown (escalated)');
    expect(triageLabel('new')).toBe('New');
    expect(confidenceLabel('certain')).toBe('Unknown (certain)');
    expect(confidenceLabel(null)).toBe('Not rated');
  });
});

describe('the Audit Trail link', () => {
  it('is under the console base path', () => {
    expect(auditTrailHref({ project_id: '00000007-0000-4000-8001-000000000000', time: '2026-12-07T09:45:00Z', correlation: { trace_id: null } })).toMatch(/^\/admin\/app\/audit\?/);
  });

  const at = '2026-12-07T09:45:00Z';

  it('carries the trace id and the window when there is a trace', () => {
    const href = auditTrailHref({ project_id: '00000007-0000-4000-8001-000000000000', time: at, correlation: { trace_id: 'abc123' } });
    const filters = auditLinkFilters(href.slice(href.indexOf('?')));
    expect(filters.traceId).toBe('abc123');
    expect(filters.projectId).toBe('');
    expect(filters.dateFrom?.toISOString()).toBe('2026-12-07T08:45:00.000Z');
    expect(filters.dateTo?.toISOString()).toBe('2026-12-07T10:45:00.000Z');
  });

  it('carries the project and the window without a trace, and no project for the platform', () => {
    const project = auditLinkFilters(auditTrailHref({ project_id: '00000007-0000-4000-8001-000000000000', time: at, correlation: { trace_id: null } }).split('?')[1]!);
    expect(project).toMatchObject({ traceId: null, projectId: '00000007-0000-4000-8001-000000000000' });
    const platform = auditLinkFilters(auditTrailHref({ project_id: '00000000-0000-4000-8001-000000000000', time: at, correlation: { trace_id: null } }).split('?')[1]!);
    expect(platform).toMatchObject({ traceId: null, projectId: '' });
    expect(platform.dateFrom).not.toBeNull();
  });

  it('ignores malformed link values', () => {
    expect(auditLinkFilters('?trace_id=<x>&project_id=7a&date_from=nope&date_to=2026-12-07T00:00:00Z')).toEqual({
      traceId: null,
      projectId: '',
      dateFrom: null,
      dateTo: null,
      via: '',
    });
    // A window that ends before it starts is no window.
    expect(auditLinkFilters('?date_from=2026-12-08T00:00:00Z&date_to=2026-12-07T00:00:00Z').dateFrom).toBeNull();
  });
});

describe('the signal types of agentic administration', () => {
  const TYPES = [
    'access.agent_admin_client_authorized',
    'access.agent_admin_refused',
    'access.agent_admin_critical_applied',
    'access.agent_admin_confirmation_declined',
    'derived.agent_admin_refusal_burst',
  ] as const;

  it.each(TYPES)('%s has a label that keeps its name', (type) => {
    const text = signalTypeText(type);
    expect(text).toMatch(/^.+ \(.+\)$/);
    expect(text.endsWith(`(${type})`)).toBe(true);
    expect(text.startsWith(type)).toBe(false);
  });

  it('shows another type by its name alone', () => {
    expect(signalTypeText('access.authz_denied')).toBe('access.authz_denied');
  });
});
