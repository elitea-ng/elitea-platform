import { renderHook, waitFor } from '@testing-library/react-native';

import { NO_RUN_NOTICES, type GuardrailNotice, type RunNotices } from '@/api/queries/guardrailNotices';
import { NOTICE_FAILURE_CODES } from '@/features/chat/blockedNotice';
import type { ChatMessage } from '@/features/chat/messageModel';
import { INITIAL_TURN, reduceTurn } from '@/features/chat/turnReducer';
import { readGuardrailNotices, turnAsksForNotices } from '@/features/chat/useGuardrailNotices';
import { __resetStoredBlockedNoticesForTests, storedNoticeRun, useStoredBlockedNotices } from '@/features/chat/useStoredBlockedNotices';

const notice: GuardrailNotice = {
  kind: 'redacted', stage: 'input', action: 'mask', guardrail: 'pii', detector: 'personal_data',
  labels: ['email'], requests: 1, first_seen_at: '2026-11-13T10:00:00Z',
};
const found: RunNotices = { notices: [notice], blocked: [] };

describe('readGuardrailNotices (issue 2012)', () => {
  it('asks once more when the first read is empty (the verdict was not written yet)', async () => {
    const fetcher = jest.fn().mockResolvedValueOnce(NO_RUN_NOTICES).mockResolvedValueOnce(found);
    expect(await readGuardrailNotices(7, 'run-1', new AbortController().signal, fetcher)).toEqual(found);
    expect(fetcher).toHaveBeenCalledTimes(2);
  });

  it('asks once, not forever, and does not ask again after a found notice', async () => {
    const empty = jest.fn().mockResolvedValue(NO_RUN_NOTICES);
    expect(await readGuardrailNotices(7, 'run-1', new AbortController().signal, empty)).toEqual(NO_RUN_NOTICES);
    expect(empty).toHaveBeenCalledTimes(2);
    const hit = jest.fn().mockResolvedValue(found);
    await readGuardrailNotices(7, 'run-1', new AbortController().signal, hit);
    expect(hit).toHaveBeenCalledTimes(1);
  });

  it('a blocked notice alone is a found answer: no second read', async () => {
    const blockedOnly: RunNotices = { notices: [], blocked: [{ kind: 'cap_reached', reported: false }] };
    const fetcher = jest.fn().mockResolvedValue(blockedOnly);
    expect(await readGuardrailNotices(7, 'run-1', new AbortController().signal, fetcher)).toEqual(blockedOnly);
    expect(fetcher).toHaveBeenCalledTimes(1);
  });

  it('stops when the turn view goes away', async () => {
    const controller = new AbortController();
    const fetcher = jest.fn().mockImplementation(async () => { controller.abort(); return NO_RUN_NOTICES; });
    await readGuardrailNotices(7, 'run-1', controller.signal, fetcher);
    expect(fetcher).toHaveBeenCalledTimes(1);
  });
});

describe('which ended turns ask the notices route (ADR-0058 E6.6)', () => {
  const failedWith = (code: string) => reduceTurn({ ...INITIAL_TURN, phase: 'streaming' }, { kind: 'failed', failure: { code, safe_message: 'x' } });

  it.each([...NOTICE_FAILURE_CODES])('asks for the mapped failure code %s', (code) => {
    expect(turnAsksForNotices(failedWith(code))).toBe(true);
  });

  it('does not ask for an unmapped failure code, a failure without a code, a stop, a pause or a running turn', () => {
    expect(turnAsksForNotices(failedWith('MODEL_TIMEOUT'))).toBe(false);
    expect(turnAsksForNotices(reduceTurn({ ...INITIAL_TURN, phase: 'streaming' }, { kind: 'failed', failure: {} }))).toBe(false);
    expect(turnAsksForNotices(reduceTurn({ ...INITIAL_TURN, phase: 'streaming' }, { kind: 'node', node: { type: 'agent_exception', content: 'boom' } }))).toBe(false);
    expect(turnAsksForNotices({ ...INITIAL_TURN, phase: 'paused' })).toBe(false);
    expect(turnAsksForNotices({ ...INITIAL_TURN, phase: 'streaming' })).toBe(false);
  });

  it('asks for any failure whose frame carried a notice, and for a finished answer (redactions, warnings)', () => {
    const framed = reduceTurn(
      { ...INITIAL_TURN, phase: 'streaming' },
      { kind: 'node', node: { type: 'error', content: 'x', response_metadata: { blocked_notice: { kind: 'suspended', reported: true } } } },
    );
    expect(turnAsksForNotices(framed)).toBe(true);
    expect(turnAsksForNotices({ ...INITIAL_TURN, phase: 'done' })).toBe(true);
  });
});

describe('a stored failed answer reads its notices again, bounded (ADR-0058 E6.6)', () => {
  const stored = (over: Partial<ChatMessage> = {}): Pick<ChatMessage, 'role' | 'failure' | 'runId' | 'isStreaming'> => ({
    role: 'assistant', isStreaming: false, runId: 'run-9', failure: { code: 'MODEL_ACCESS_DENIED' }, ...over,
  });

  beforeEach(() => __resetStoredBlockedNoticesForTests());

  it('asks only for an answer with a mapped failure and a run', () => {
    expect(storedNoticeRun(stored())).toBe('run-9');
    expect(storedNoticeRun(stored({ failure: undefined }))).toBeNull();
    expect(storedNoticeRun(stored({ runId: undefined }))).toBeNull();
    expect(storedNoticeRun(stored({ role: 'user' }))).toBeNull();
    expect(storedNoticeRun(stored({ isStreaming: true }))).toBeNull();
  });

  it('reads a run once: a second answer view of the same run is served from memory', async () => {
    const reference = 'a3b4c5d6e7f8091a2b3c4d5e6f708192';
    const reader = jest.fn().mockResolvedValue({ notices: [], blocked: [{ kind: 'access_denied', reference, reported: true }] } satisfies RunNotices);
    const first = await renderHook(() => useStoredBlockedNotices(7, stored(), reader));
    await waitFor(() => expect(first.result.current).toEqual([{ kind: 'access_denied', reference, reported: true }]));
    const second = await renderHook(() => useStoredBlockedNotices(7, stored(), reader));
    expect(second.result.current).toEqual([{ kind: 'access_denied', reference, reported: true }]);
    expect(reader).toHaveBeenCalledTimes(1);
  });

  it('asks nothing for an answer without a mapped failure', async () => {
    const reader = jest.fn().mockResolvedValue(NO_RUN_NOTICES);
    const view = await renderHook(() => useStoredBlockedNotices(7, stored({ failure: undefined }), reader));
    expect(view.result.current).toEqual([]);
    expect(reader).not.toHaveBeenCalled();
  });

  it('shows the cap stop of a stored answer at once, before the route answers', async () => {
    const reader = jest.fn().mockReturnValue(new Promise<RunNotices>(() => undefined));
    const view = await renderHook(() =>
      useStoredBlockedNotices(7, stored({ failure: { code: 'CAP_REACHED', cap: 'max_tool_calls', notice: { kind: 'cap_reached', reported: false } } }), reader),
    );
    expect(view.result.current).toEqual([{ kind: 'cap_reached', reported: false }]);
  });
});
