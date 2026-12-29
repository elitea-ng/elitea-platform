import { describe, expect, it } from 'vitest';

import type { NormalizedNotification } from '../api/normalize';
import { describeNotification } from './describe';
import { namedSignalTypes, signalTypeName } from './signalNames';

const PROJECT = '00000000-0000-4000-8000-000000000007';
const SIGNAL = '0b6f3c1e-2a4d-4e8f-9c10-7d5a3b2e1f00';

function row(eventType: string, meta: Record<string, unknown> = {}, extra: Record<string, unknown> = {}): NormalizedNotification {
  return { id: 'n1', eventType, createdAt: '2026-12-28T10:00:00Z', isSeen: false, meta, ...extra } as unknown as NormalizedNotification;
}

describe('describeNotification, security signals', () => {
  const stored = row('security_signal', {
    kind: 'signal',
    signalId: SIGNAL,
    signalType: 'platform.chain_broken',
    severity: 'critical',
    category: 'platform',
    linkScope: 'central',
    link: `/security/signals/${SIGNAL}`,
    message: 'Critical security signal platform.chain_broken on the platform.',
  });

  it('names the type in words and never repeats the stored sentence or the raw type', () => {
    const d = describeNotification(stored);
    expect(d.title).toBe('Audit chain check failed');
    expect(d.detail).toBe('On the platform');
    expect(`${d.title} ${d.detail}`).not.toContain('chain_broken');
    expect(d.severity).toBe('critical');
    expect(d.severityLabel).toBe('Critical');
    expect(d.kind).toBe('security');
  });

  it('opens the signal and says so', () => {
    const d = describeNotification(stored);
    expect(d.target).toEqual({ kind: 'page', href: `/console/security/signals/${SIGNAL}` });
    expect(d.actionLabel).toBe('Open the signal');
  });

  it('reads an unknown type as its category, then as a plain security signal', () => {
    expect(signalTypeName('access.something_new')).toBe('Access signal');
    expect(signalTypeName('zzz.something_new')).toBe('Security signal');
    expect(describeNotification(row('security_signal', { kind: 'signal', signalType: 'tool.brand_new', severity: 'high' })).title).toBe('Tool signal');
  });

  it('shows "High" for a high signal and a person only when one is named', () => {
    const d = describeNotification(row('security_signal', { kind: 'signal', signalType: 'access.cross_tenant', severity: 'high', subject: 'Ada', projectId: PROJECT }));
    expect(d.severityLabel).toBe('High');
    expect(d.severity).toBe('warning');
    expect(d.detail).toBe('In a project, involving Ada');
  });

  it('describes the hourly notice', () => {
    const d = describeNotification(row('security_signal', { kind: 'more_signals', linkScope: 'central', link: '/security/signals' }));
    expect(d.title).toBe('More security signals');
    expect(d.actionLabel).toBe('Open the signals');
  });
});

describe('describeNotification, other types', () => {
  it('turns a run outcome into severity, text and a conversation target', () => {
    const d = describeNotification(row('run_finished', { outcome: 'failed', conversationUuid: 'c-1', projectId: PROJECT }, { projectId: PROJECT }));
    expect(d).toMatchObject({ title: 'Run failed', severity: 'critical', kind: 'agents' });
    expect(d.target).toEqual({ kind: 'app', path: `/${PROJECT}/chat/c-1` });
  });

  it('shows the stored sentence as the detail of a server type, and a row with no target has no action', () => {
    const d = describeNotification(row('credential_stale', { message: 'Your API key "x" was not used for 90 days.' }));
    expect(d.title).toBe('A credential has not been used');
    expect(d.detail).toBe('Your API key "x" was not used for 90 days.');
    expect(d.target).toBeNull();
    expect(d.actionLabel).toBeUndefined();
  });

  it('strips the link syntax of a stored sentence', () => {
    expect(describeNotification(row('chat_user_added', { message: 'Ada added you to [Plan]() in the Main project.' })).detail).toBe('Ada added you to Plan in the Main project.');
  });

  it('uses the sentence as the title of a type this build does not know, else the type in words', () => {
    expect(describeNotification(row('some_new_type', { message: 'Hello there' })).title).toBe('Hello there');
    expect(describeNotification(row('some_new_type')).title).toBe('Some new type');
  });

  it('mentions: the sender in the title and the message in the link', () => {
    const d = describeNotification(row('chat_user_mentioned', { senderName: 'Ada', conversationId: 'c-9', messageId: 'm-1', projectId: PROJECT }));
    expect(d.title).toBe('Ada mentioned you');
    expect(d.target).toEqual({ kind: 'app', path: `/${PROJECT}/chat/c-9?message_id=m-1` });
  });
});

describe('signal names', () => {
  it('give every floor type of the registry a name', async () => {
    const { readFileSync } = await import('node:fs');
    const { resolve } = await import('node:path');
    const registry = JSON.parse(readFileSync(resolve(process.cwd(), '../../libs/jsonschema/audit/v1/signal-taxonomy.json'), 'utf8')) as {
      types: readonly { type: string; floor?: boolean }[];
    };
    const floors = registry.types.filter((item) => item.floor === true).map((item) => item.type);
    expect(floors.length).toBeGreaterThan(5);
    for (const name of floors) expect(namedSignalTypes(), name).toContain(name);
  });
});

describe('the where line of a platform signal', () => {
  it('does not name "platform" as a person', () => {
    const d = describeNotification({ id: 'x', eventType: 'security_signal', createdAt: '2026-12-28T10:00:00Z', isSeen: false, meta: { kind: 'signal', signalType: 'platform.chain_broken', severity: 'critical', subject: 'platform' } } as never);
    expect(d.detail).toBe('On the platform');
  });
});

describe('the link of a security signal', () => {
  const base = { id: 'x', eventType: 'security_signal', createdAt: '2026-12-28T10:00:00Z', isSeen: false };
  const id = '00000061-0000-4000-8001-000000000001';

  it('opens the console signal for a platform (central) link', () => {
    const d = describeNotification({ ...base, meta: { kind: 'signal', signalType: 'platform.chain_broken', severity: 'critical', linkScope: 'central', signalId: id, link: `/security/signals/${id}?scope=central` } } as never);
    expect(d.target).toEqual({ kind: 'page', href: `/console/security/signals/${id}` });
    expect(d.actionLabel).toBe('Open the signal');
  });

  it("opens the project's Security page for a project link, and nothing when the server sent no link", () => {
    const project = describeNotification({ ...base, meta: { kind: 'signal', signalType: 'access.authn_burst', severity: 'medium', linkScope: 'project', signalId: id, link: `/security/signals/${id}?scope=project&project=7` } } as never);
    expect(project.target).toEqual({ kind: 'app', path: '/settings/security' });
    const named = describeNotification({ ...base, meta: { kind: 'signal', signalType: 'access.authn_burst', severity: 'medium', linkScope: 'project', signalId: id, link: `/security/signals/${id}?scope=project&project=11111111-2222-4333-8444-555555555555` } } as never);
    expect(named.target).toEqual({ kind: 'app', path: '/settings/security?project_id=11111111-2222-4333-8444-555555555555' });
    const none = describeNotification({ ...base, meta: { kind: 'signal', signalType: 'access.authn_burst', severity: 'medium', linkScope: 'none', signalId: id, link: null } } as never);
    expect(none.target).toBeNull();
  });
});
