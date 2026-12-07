import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { EffectiveTelemetryLevel, TelemetryReport } from '@elitea/client-core/telemetry';

import { createReporter, FINGERPRINT_WINDOW_MS, REPORTS_PER_MINUTE, REPORTS_PER_SESSION, type SendOutcome } from './reporter';
import { toRouteTemplate } from './routeTemplate';

function rig(level: EffectiveTelemetryLevel = 'errors', outcome: SendOutcome = 'sent') {
  const sent: TelemetryReport[] = [];
  let now = Date.UTC(2026, 11, 7, 12);
  const reporter = createReporter({
    level: () => level,
    send: (report) => {
      sent.push(report);
      return Promise.resolve(outcome);
    },
    appVersion: '1.2.3',
    platform: 'web',
    now: () => now,
  });
  return { reporter, sent, advance: (ms: number) => (now += ms) };
}

function errorWith(message: string, frame = 'at render (https://app.example.com/assets/a.js:1:2)'): Error {
  const error = new TypeError(message);
  error.stack = `TypeError: ${message}\n    ${frame}`;
  return error;
}

describe('client error reporter (ADR-0058 E9.3)', () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it('sends nothing while the level is off', async () => {
    const { reporter, sent } = rig('off');
    reporter.report(errorWith('boom'), { source: 'boundary' });
    await vi.runAllTimersAsync();
    expect(sent).toHaveLength(0);
  });

  it('scrubs the report before it leaves: no query, token or home path', async () => {
    const { reporter, sent } = rig();
    const secret = 'eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJlc2lnbmF0dXJl';
    reporter.report(errorWith(`failed https://api.example.com/x?token=${secret} in /Users/alice/x.ts`), {
      source: 'route',
      route: '/chat/:conversationId?q=marker-query',
    });
    await vi.runAllTimersAsync();
    expect(sent).toHaveLength(1);
    const body = JSON.stringify(sent[0]);
    expect(body).not.toContain(secret);
    expect(body).not.toContain('token=');
    expect(body).not.toContain('alice');
    expect(body).not.toContain('marker-query');
    expect(sent[0]?.error_class).toBe('TypeError');
    expect(sent[0]?.app_version).toBe('1.2.3');
  });

  it('sends one report per fingerprint per minute', async () => {
    const { reporter, sent, advance } = rig();
    for (let i = 0; i < 10; i++) reporter.report(errorWith('same'), { source: 'boundary' });
    await vi.runAllTimersAsync();
    expect(sent).toHaveLength(1);
    // Still inside the window: nothing.
    advance(FINGERPRINT_WINDOW_MS - 1);
    reporter.report(errorWith('same'), { source: 'boundary' });
    await vi.runAllTimersAsync();
    expect(sent).toHaveLength(1);
    advance(1);
    reporter.report(errorWith('same'), { source: 'boundary' });
    await vi.runAllTimersAsync();
    expect(sent).toHaveLength(2);
  });

  it('caps at 5 a minute and 20 a session', async () => {
    const { reporter, sent, advance } = rig();
    for (let i = 0; i < 10; i++) reporter.report(errorWith(`m${i}`), { source: 'window' });
    await vi.runAllTimersAsync();
    expect(sent).toHaveLength(REPORTS_PER_MINUTE);
    for (let minute = 0; minute < 10; minute++) {
      advance(61_000);
      for (let i = 0; i < 10; i++) reporter.report(errorWith(`n${minute}-${i}`), { source: 'window' });
    }
    await vi.runAllTimersAsync();
    expect(sent).toHaveLength(REPORTS_PER_SESSION);
  });

  it('stops for the session after a 403', async () => {
    const { reporter, sent } = rig('errors', 'forbidden');
    reporter.report(errorWith('a'), { source: 'boundary' });
    await vi.runAllTimersAsync();
    reporter.report(errorWith('b'), { source: 'boundary' });
    await vi.runAllTimersAsync();
    expect(sent).toHaveLength(1);
  });

  it('swallows its own failures', async () => {
    const reporter = createReporter({
      level: () => {
        throw new Error('level broke');
      },
      send: () => Promise.reject(new Error('network')),
      appVersion: 'dev',
      platform: 'web',
    });
    expect(() => reporter.report(new Error('x'), { source: 'boundary' })).not.toThrow();
    await vi.runAllTimersAsync();
  });

  it('turns a route id into the template the server knows', () => {
    expect(toRouteTemplate('/_authed/chat/$conversationId')).toBe('/chat/:conversationId');
    expect(toRouteTemplate('/(app)/files/$')).toBe('/files/:_splat');
    expect(toRouteTemplate('__root__')).toBe('/');
  });
});
