import { renderHook, waitFor } from '@testing-library/react-native';

import { NO_RUN_NOTICES, type GuardrailNotice, type RunNotices } from '@/api/queries/guardrailNotices';
import { NOTICE_FAILURE_CODES } from '@/features/chat/blockedNotice';
import type { ChatMessage } from '@/features/chat/messageModel';
import { INITIAL_TURN, reduceTurn } from '@/features/chat/turnReducer';
import { readGuardrailNotices, turnAsksForNotices, turnNotices } from '@/features/chat/useGuardrailNotices';
import type { LiveTurn } from '@/features/chat/turnController';
import { setCredential, setSession } from '@/state/session';
import { __resetStoredBlockedNoticesForTests, storedNoticeRun, useStoredBlockedNotices } from '@/features/chat/useStoredBlockedNotices';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());

const notice: GuardrailNotice = {
  kind: 'redacted', stage: 'input', action: 'mask', guardrail: 'pii', detector: 'personal_data',
  labels: ['email'], requests: 1, first_seen_at: '2026-11-13T10:00:00Z',
};
const found: RunNotices = { notices: [notice], blocked: [] };

describe('readGuardrailNotices (issue 2012)', () => {
  it('asks once more when the first read is empty (the verdict was not written yet)', async () => {
    const fetcher = jest.fn().mockResolvedValueOnce(NO_RUN_NOTICES).mockResolvedValueOnce(found);
    expect(await readGuardrailNotices(gid(7), 'run-1', new AbortController().signal, fetcher)).toEqual(found);
    expect(fetcher).toHaveBeenCalledTimes(2);
  });

  it('asks once, not forever, and does not ask again after a found notice', async () => {
    const empty = jest.fn().mockResolvedValue(NO_RUN_NOTICES);
    expect(await readGuardrailNotices(gid(7), 'run-1', new AbortController().signal, empty)).toEqual(NO_RUN_NOTICES);
    expect(empty).toHaveBeenCalledTimes(2);
    const hit = jest.fn().mockResolvedValue(found);
    await readGuardrailNotices(gid(7), 'run-1', new AbortController().signal, hit);
    expect(hit).toHaveBeenCalledTimes(1);
  });

  it('a blocked notice alone is a found answer: no second read', async () => {
    const blockedOnly: RunNotices = { notices: [], blocked: [{ kind: 'cap_reached', reported: false }] };
    const fetcher = jest.fn().mockResolvedValue(blockedOnly);
    expect(await readGuardrailNotices(gid(7), 'run-1', new AbortController().signal, fetcher)).toEqual(blockedOnly);
    expect(fetcher).toHaveBeenCalledTimes(1);
  });

  it('stops when the turn view goes away', async () => {
    const controller = new AbortController();
    const fetcher = jest.fn().mockImplementation(async () => { controller.abort(); return NO_RUN_NOTICES; });
    await readGuardrailNotices(gid(7), 'run-1', controller.signal, fetcher);
    expect(fetcher).toHaveBeenCalledTimes(1);
  });
});

describe('which ended turns ask the notices route (ADR-0058 E6.6)', () => {
  const failedWith = (code: string) => reduceTurn({ ...INITIAL_TURN, phase: 'streaming' }, { kind: 'failed', failure: { code, safe_message: 'x' } });

  it.each([...NOTICE_FAILURE_CODES])('asks for the mapped failure code %s', (code) => {
    expect(turnAsksForNotices(failedWith(code))).toBe(true);
  });

  it('does not ask for a known failure code that maps to no notice kind, a pause or a running turn', () => {
    expect(turnAsksForNotices(failedWith('MODEL_TIMEOUT'))).toBe(false);
    expect(turnAsksForNotices(failedWith('DEADLINE_EXCEEDED'))).toBe(false);
    expect(turnAsksForNotices({ ...INITIAL_TURN, phase: 'paused' })).toBe(false);
    expect(turnAsksForNotices({ ...INITIAL_TURN, phase: 'streaming' })).toBe(false);
  });

  it('asks for a failure without a code: an older server reports a guardrail block as a failure node frame', () => {
    expect(turnAsksForNotices(reduceTurn({ ...INITIAL_TURN, phase: 'streaming' }, { kind: 'node', node: { type: 'llm_error', content: 'blocked' } }))).toBe(true);
    expect(turnAsksForNotices(reduceTurn({ ...INITIAL_TURN, phase: 'streaming' }, { kind: 'node', node: { type: 'agent_exception', content: 'boom' } }))).toBe(true);
    expect(turnAsksForNotices(reduceTurn({ ...INITIAL_TURN, phase: 'streaming' }, { kind: 'failed', failure: {} }))).toBe(true);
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

describe('a start an active suspension refused (ADR-0058 E6.9, issue 3510)', () => {
  it("shows the 409 body's notice as the turn's notice, with no run to ask about", () => {
    const live = {
      questionId: 'q-1',
      userText: 'hi',
      turn: { ...INITIAL_TURN, phase: 'failed', error: { message: 'An administrator stopped this agent.', retryable: false, notice: { kind: 'suspended', reported: true } } },
      execution: null,
      queued: false,
    } as unknown as LiveTurn;
    expect(turnNotices(live, NO_RUN_NOTICES)).toEqual({
      runId: 'question-q-1',
      blocked: [{ kind: 'suspended', reported: true }],
      notices: [],
      explainsFailure: true,
    });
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
    const first = await renderHook(() => useStoredBlockedNotices(gid(7), stored(), reader));
    await waitFor(() => expect(first.result.current).toEqual([{ kind: 'access_denied', reference, reported: true }]));
    const second = await renderHook(() => useStoredBlockedNotices(gid(7), stored(), reader));
    expect(second.result.current).toEqual([{ kind: 'access_denied', reference, reported: true }]);
    expect(reader).toHaveBeenCalledTimes(1);
  });

  it('asks nothing for an answer without a mapped failure', async () => {
    const reader = jest.fn().mockResolvedValue(NO_RUN_NOTICES);
    const view = await renderHook(() => useStoredBlockedNotices(gid(7), stored({ failure: undefined }), reader));
    expect(view.result.current).toEqual([]);
    expect(reader).not.toHaveBeenCalled();
  });

  it('shares one read between two rows of the same run that mount together', async () => {
    let answer: (found: RunNotices) => void = () => undefined;
    const reader = jest.fn().mockReturnValue(new Promise<RunNotices>((resolve) => { answer = resolve; }));
    const a = await renderHook(() => useStoredBlockedNotices(gid(7), stored(), reader));
    const b = await renderHook(() => useStoredBlockedNotices(gid(7), stored(), reader));
    expect(reader).toHaveBeenCalledTimes(1);
    answer({ notices: [], blocked: [{ kind: 'access_denied', reported: false }] });
    await waitFor(() => expect(a.result.current).toEqual([{ kind: 'access_denied', reported: false }]));
    await waitFor(() => expect(b.result.current).toEqual([{ kind: 'access_denied', reported: false }]));
  });

  it('records the answer of a row that scrolled away mid-read, and remembers an empty answer', async () => {
    let answer: (found: RunNotices) => void = () => undefined;
    const reader = jest.fn().mockReturnValue(new Promise<RunNotices>((resolve) => { answer = resolve; }));
    const gone = await renderHook(() => useStoredBlockedNotices(gid(7), stored(), reader));
    await gone.unmount();
    answer(NO_RUN_NOTICES);
    for (let i = 0; i < 5; i += 1) await Promise.resolve();
    const back = await renderHook(() => useStoredBlockedNotices(gid(7), stored(), reader));
    expect(back.result.current).toEqual([]);
    expect(reader).toHaveBeenCalledTimes(1);
  });

  it('forgets every read on sign-out, so another session never sees this one\'s reference', async () => {
    setCredential({ kind: 'pat', token: 't' });
    const reader = jest.fn().mockResolvedValue({ notices: [], blocked: [{ kind: 'access_denied', reference: 'a3b4c5d6e7f8091a2b3c4d5e6f708192', reported: true }] } satisfies RunNotices);
    const first = await renderHook(() => useStoredBlockedNotices(gid(7), stored(), reader));
    await waitFor(() => expect(first.result.current).toHaveLength(1));
    await first.unmount();
    setSession({ credential: null });
    setCredential({ kind: 'pat', token: 'u' });
    const next = await renderHook(() => useStoredBlockedNotices(gid(7), stored(), jest.fn().mockReturnValue(new Promise<RunNotices>(() => undefined))));
    expect(next.result.current).toEqual([]);
  });

  it('shows the cap stop of a stored answer at once, before the route answers, and without a run', async () => {
    const reader = jest.fn().mockReturnValue(new Promise<RunNotices>(() => undefined));
    const capped = { code: 'CAP_REACHED', cap: 'max_tool_calls', notice: { kind: 'cap_reached', reported: false } } as const;
    const view = await renderHook(() => useStoredBlockedNotices(gid(7), stored({ failure: capped }), reader));
    expect(view.result.current).toEqual([{ kind: 'cap_reached', reported: false }]);
    const noRun = await renderHook(() => useStoredBlockedNotices(gid(7), stored({ failure: capped, runId: undefined }), reader));
    expect(noRun.result.current).toEqual([{ kind: 'cap_reached', reported: false }]);
    expect(reader).toHaveBeenCalledTimes(1);
  });
});
