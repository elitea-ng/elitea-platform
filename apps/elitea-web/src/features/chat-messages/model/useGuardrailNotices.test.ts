/**
 * ADR-0058 E6.3: the notices route is asked for every failure code that maps
 * to a blocked notice kind, or a failure whose frame carried a notice, and
 * not for an unmapped failure; a transcript of old rows never asks per row.
 */
import { renderHook, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';
import { blockedNoticeExampleValues } from '@/test/blockedNoticeExamples';

import { NOTICE_FAILURE_CODES } from '../lib/answerBlockedNotices';
import { mayHaveGuardrailNotice, resetGuardrailNoticeCache, useGuardrailNotices, type GuardrailNoticeSource } from './useGuardrailNotices';

const MAPPED = [
  'MODEL_REQUEST_REJECTED', 'MODEL_GUARDRAIL_BLOCKED', 'MODEL_UNAVAILABLE', 'MODEL_RATE_LIMITED', 'PROJECT_BUDGET_EXHAUSTED', 'MEMBER_BUDGET_EXHAUSTED',
  'MODEL_BUDGET_EXHAUSTED', 'CAP_REACHED', 'MODEL_ACCESS_DENIED', 'AUTHORIZATION_FAILED',
];
const UNMAPPED = ['MODEL_TIMEOUT', 'OUTPUT_CONTINUATION_EXHAUSTED', 'UNSUPPORTED_CAPABILITY'];

const failedStored = (failureCode: string | undefined, runId = 'run-1'): GuardrailNoticeSource => ({
  projectId: '00000003-0000-4000-8001-000000000000', runId, settled: true, failed: true, failureCode, live: false,
});

let asked: string[] = [];

describe('useGuardrailNotices', () => {
  beforeEach(() => {
    asked = [];
    configureGeneratedClient({ baseUrl: '/api/v2' });
    resetGuardrailNoticeCache();
    server.use(http.get('/api/v2/elitea_core/guardrail_notices/prompt_lib/00000003-0000-4000-8001-000000000000/:runId', ({ params }) => {
      asked.push(String(params.runId));
      return HttpResponse.json({ run_id: params.runId, notices: [], blocked_notices: [blockedNoticeExampleValues().BlockedNoticeCapReached] });
    }));
  });
  afterEach(() => { resetGeneratedClient(); });

  it('the mapped codes are the code table of E6.1b', () => {
    expect([...NOTICE_FAILURE_CODES].sort()).toEqual([...MAPPED].sort());
  });

  it('asks for each mapped failure code and not for an unmapped one', () => {
    for (const code of MAPPED) expect(mayHaveGuardrailNotice(failedStored(code)), code).toBe(true);
    for (const code of [...UNMAPPED, undefined]) expect(mayHaveGuardrailNotice(failedStored(code)), String(code)).toBe(false);
  });

  it('asks for an unmapped failure whose frame carried a notice', () => {
    expect(mayHaveGuardrailNotice({ ...failedStored('UNSUPPORTED_CAPABILITY'), framed: true })).toBe(true);
    expect(mayHaveGuardrailNotice({ ...failedStored(undefined), framed: true, settled: false })).toBe(false);
  });

  it('reads the typed notices of a mapped failure from the route', async () => {
    const { result } = renderHook(() => useGuardrailNotices(failedStored('CAP_REACHED')));
    await waitFor(() => { expect(result.current.blockedNotices.map((notice) => notice.kind)).toEqual(['cap_reached']); }, { timeout: 5000 });
    expect(asked).toEqual(['run-1']);
  });

  it('never asks per old row: unmapped failures and old answers ask nothing, one answer asks once', async () => {
    const rows: GuardrailNoticeSource[] = [
      ...UNMAPPED.map((code, i) => failedStored(code, `old-${String(i)}`)),
      ...Array.from({ length: 20 }, (_, i) => ({ projectId: '00000003-0000-4000-8001-000000000000', runId: `ok-${String(i)}`, settled: true, failed: false, failureCode: undefined, live: false })),
      failedStored('MODEL_RATE_LIMITED', 'refused'),
      failedStored('MODEL_RATE_LIMITED', 'refused'),
    ];
    const hooks = rows.map((row) => renderHook(() => useGuardrailNotices(row)));
    await waitFor(() => { expect(asked).toContain('refused'); }, { timeout: 5000 });
    // An unmapped failure or an old answer never starts a read: its effect is disabled at mount.
    expect(asked.filter((id) => id !== 'refused')).toEqual([]);
    hooks.forEach((hook) => { hook.unmount(); });
    renderHook(() => useGuardrailNotices(failedStored('MODEL_RATE_LIMITED', 'refused')));
    // A remount reads the remembered answer; only the two first mounts of that one answer asked.
    expect(new Set(asked)).toEqual(new Set(['refused']));
    expect(asked.length).toBeLessThanOrEqual(2);
  });
});
