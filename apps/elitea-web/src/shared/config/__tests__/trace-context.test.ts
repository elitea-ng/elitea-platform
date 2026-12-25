/**
 * The deployment's client trace-context switch (ADR-0058 E8.13a, issue 2449):
 * `client_trace_context` in `/app/config.js` reaches `createHttpClient` as
 * `tracingEnabled`, and a request then carries `traceparent`. Off unless the
 * key says `true`.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { createHttpClient } from '@/shared/api/http';
import { server } from '@/test/setup';
import { probeOk, type CapturedRequest } from '@/test/msw/handlers/transport';

import { resetConfigForTests } from '../get-config';
import { clientTraceContextEnabled } from '../traceContext';

const g = globalThis as unknown as Record<string, unknown>;
const BASE = { vite_server_url: '/api/v2', vite_base_uri: '/app/', vite_public_project_id: '00000001-0000-4000-8001-000000000000' };
const W3C = /^00-[0-9a-f]{32}-[0-9a-f]{16}-01$/;

function configure(extra: Record<string, unknown>): void {
  g['elitea_ui_config'] = { ...BASE, ...extra };
  resetConfigForTests();
}

async function sentTraceparent(): Promise<string | null | undefined> {
  const sink: CapturedRequest[] = [];
  server.use(probeOk(sink));
  await createHttpClient({ baseUrl: '/api/v2', tracingEnabled: clientTraceContextEnabled() }).get('/__transport__/probe');
  return sink[0]?.traceparent;
}

beforeEach(() => {
  resetConfigForTests();
});

afterEach(() => {
  delete g['elitea_ui_config'];
  resetConfigForTests();
});

describe('client_trace_context', () => {
  it('turns traceparent on when the deployment sets it to "true"', async () => {
    configure({ client_trace_context: 'true' });
    expect(clientTraceContextEnabled()).toBe(true);
    expect(await sentTraceparent()).toMatch(W3C);
  });

  it('accepts a literal true', () => {
    configure({ client_trace_context: true });
    expect(clientTraceContextEnabled()).toBe(true);
  });

  it('is off, and sends no traceparent, when the key is absent', async () => {
    configure({});
    expect(clientTraceContextEnabled()).toBe(false);
    expect(await sentTraceparent()).toBeNull();
  });

  it.each(['false', '', 'yes', '1', 0])('is off for %j', (value) => {
    configure({ client_trace_context: value });
    expect(clientTraceContextEnabled()).toBe(false);
  });
});
