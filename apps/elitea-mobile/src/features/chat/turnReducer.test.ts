import { EventStreamParser } from '@elitea/client-core/stream';
import { loadFixtureBytes, type FixtureName } from '@/features/chat/__fixtures__/loadFixture';
import { CAP_ASK_ADMIN, blockedNoticeLines } from '@/features/chat/blockedNotice';
import { parseFrame, type Frame } from '@/features/chat/frames';
import {
  GENERIC_FAILURE,
  INITIAL_TURN,
  isTurnTerminal,
  reduceTurn,
  type TurnState,
} from '@/features/chat/turnReducer';
import { gid } from '@/test/ids';

function framesOf(name: FixtureName): Frame[] {
  const parser = new EventStreamParser();
  return [...parser.push(loadFixtureBytes(name)), ...parser.end()].map(parseFrame);
}

/** Folds frames the way the client does: stop at the first terminal frame. */
function play(name: FixtureName): { state: TurnState; consumed: number; total: number; history: TurnState[] } {
  const frames = framesOf(name);
  let state = INITIAL_TURN;
  const history: TurnState[] = [];
  let consumed = 0;
  for (const frame of frames) {
    state = reduceTurn(state, frame);
    history.push(state);
    consumed += 1;
    if (isTurnTerminal(frame)) break;
  }
  return { state, consumed, total: frames.length, history };
}

describe('turnReducer over fixtures', () => {
  it('accumulates deltas, then replaces with the final whole reply', () => {
    const { state, history, consumed, total } = play('simple-answer');
    expect(history.map((s) => s.content)).toContain('Hello, ');
    expect(state).toMatchObject({ phase: 'done', content: 'Hello, café ☕ world.', error: null });
    // The final agent_response is terminal: pipeline_finish after it is never needed.
    expect(consumed).toBe(total - 1);
  });

  it('shows a tool status line while a tool runs', () => {
    const { state, history } = play('tool-call');
    expect(history.some((s) => s.status === 'Searching the web…')).toBe(true);
    expect(state).toMatchObject({ phase: 'done', status: null, content: 'Found two results.' });
  });

  it('keeps going after an intermediate response and separates the paragraphs', () => {
    const { state } = play('intermediate-response');
    expect(state).toMatchObject({ phase: 'done', content: 'Step one done.\n\nFinal answer.' });
  });

  it('uses execution.failed safe_message and retryable', () => {
    const { state } = play('execution-failed');
    expect(state).toMatchObject({
      phase: 'failed',
      content: 'Partial ',
      error: { message: 'The execution deadline was exceeded.', retryable: true },
    });
  });

  it('maps a budget refusal to a plain message, not retryable, and names the budget', () => {
    const { state } = play('budget-refusal');
    expect(state).toMatchObject({
      phase: 'failed',
      error: { message: expect.stringMatching(/^Your budget in this project is used up/), retryable: false, budget: 'member' },
    });
  });

  it.each([
    ['PROJECT_BUDGET_EXHAUSTED', 'project', /^This project's shared budget is used up/],
    ['MODEL_BUDGET_EXHAUSTED', 'unknown', /^The model budget is used up/],
  ])('maps %s to the %s budget', (code, budget, text) => {
    const state = reduceTurn(INITIAL_TURN, { kind: 'failed', failure: { code, safe_message: 'raw', retryable: true } });
    expect(state.error).toEqual({ message: expect.stringMatching(text), retryable: false, budget });
  });

  it('shows the provider sentence, with no usage card, for a refusal by the model provider (#4904)', () => {
    const state = reduceTurn(INITIAL_TURN, { kind: 'failed', failure: { code: 'MODEL_PROVIDER_QUOTA_REFUSED', safe_message: 'raw', retryable: true } });
    expect(state.phase).toBe('failed');
    expect(state.error).toEqual({
      message: 'The model provider refused the request because of its own quota or billing. Ask an administrator to check the provider account.',
      retryable: false,
      code: 'MODEL_PROVIDER_QUOTA_REFUSED',
    });
    expect(state.error?.budget).toBeUndefined();
  });

  it('keeps the budget text for a run that an older server recorded as MODEL_BUDGET_EXHAUSTED (#4904)', () => {
    const state = reduceTurn(INITIAL_TURN, { kind: 'failed', failure: { code: 'MODEL_BUDGET_EXHAUSTED', safe_message: 'raw', retryable: false } });
    expect(state.error).toEqual({ message: expect.stringMatching(/^The model budget is used up/), retryable: false, budget: 'unknown' });
  });

  it('shows the cap stop notice with the cap name for a CAP_REACHED failure (ADR-0058 E6.6)', () => {
    const state = reduceTurn(INITIAL_TURN, {
      kind: 'failed',
      failure: { code: 'CAP_REACHED', cap: 'max_tool_calls', safe_message: 'The run stopped because it reached the maximum number of tool calls an administrator set.', retryable: true },
    });
    expect(state.phase).toBe('failed');
    expect(state.error).toMatchObject({ code: 'CAP_REACHED', cap: 'max_tool_calls', retryable: false, notice: { kind: 'cap_reached', reported: false } });
    expect(blockedNoticeLines(state.error!.notice!, state.error!.cap)).toEqual(['The run stopped at its limit.', 'Limit: maximum number of tool calls', CAP_ASK_ADMIN]);
    // Without a cap name the notice still shows, without the limit line.
    const unnamed = reduceTurn(INITIAL_TURN, { kind: 'failed', failure: { code: 'CAP_REACHED' } });
    expect(unnamed.error).toMatchObject({ code: 'CAP_REACHED', notice: { kind: 'cap_reached' } });
    expect(unnamed.error?.cap).toBeUndefined();
  });

  it('parses the cap of an execution.failed frame', () => {
    const frame = parseFrame({ id: '9', event: 'execution.failed', data: '{"code":"CAP_REACHED","cap":"max_wall_seconds","safe_message":"x","retryable":false}' });
    expect(frame).toEqual({ kind: 'failed', failure: { code: 'CAP_REACHED', cap: 'max_wall_seconds', safe_message: 'x', retryable: false } });
    expect(reduceTurn(INITIAL_TURN, frame).error?.cap).toBe('max_wall_seconds');
  });

  it('a cap name that does not fit is dropped, never the failure frame', () => {
    const long = 'x'.repeat(200);
    const frame = parseFrame({ id: '9', event: 'execution.failed', data: JSON.stringify({ code: 'CAP_REACHED', cap: long, safe_message: 'x' }) });
    expect(frame.kind).toBe('failed');
    const state = reduceTurn(INITIAL_TURN, frame);
    expect(state.error).toMatchObject({ code: 'CAP_REACHED', notice: { kind: 'cap_reached' } });
    expect(blockedNoticeLines(state.error!.notice!, state.error!.cap)).toEqual(['The run stopped at its limit.', CAP_ASK_ADMIN]);
  });

  it('keeps the blocked notice of a failure frame (client contract 1.72) and the failure code', () => {
    const node = (type: string, extra: Record<string, unknown> = {}): Frame => ({ kind: 'node', node: { type, ...extra } });
    const framed = reduceTurn(INITIAL_TURN, node('error', {
      content: 'refused',
      response_metadata: { blocked_notice: { kind: 'guardrail', stage: 'input', reported: true, detector: 'never-kept' } },
    }));
    expect(framed.error).toEqual({ message: 'refused', retryable: true, notice: { kind: 'guardrail', stage: 'input', reported: true } });
    expect(reduceTurn(INITIAL_TURN, node('error', { content: 'x', response_metadata: { blocked_notice: { kind: 'unknown_kind' } } })).error?.notice).toBeUndefined();
    expect(reduceTurn(INITIAL_TURN, { kind: 'failed', failure: { code: 'MODEL_RATE_LIMITED', safe_message: 'slow down', retryable: true } }).error)
      .toEqual({ message: 'slow down', retryable: true, code: 'MODEL_RATE_LIMITED' });
    expect(reduceTurn(INITIAL_TURN, { kind: 'failed', failure: { code: 'MODEL_TIMEOUT', safe_message: 'late' } }).error).toEqual({ message: 'late', retryable: false, code: 'MODEL_TIMEOUT' });
  });

  // Issue 3504: execution.failed carries response_metadata.blocked_notice since E6.1b; the
  // reducer prefers it, and keeps the code-derived notice for a frame without one.
  it('reads the blocked notice of an execution.failed frame, reported false included', () => {
    const frame = parseFrame({
      id: '9',
      event: 'execution.failed',
      data: JSON.stringify({
        code: 'EXECUTION_SUSPENDED',
        safe_message: 'An administrator stopped this run. The task may be incomplete.',
        retryable: false,
        response_metadata: { blocked_notice: { kind: 'suspended', reported: false, scope: 'agent' } },
      }),
    });
    expect(reduceTurn(INITIAL_TURN, frame).error).toEqual({
      message: 'An administrator stopped this run. The task may be incomplete.',
      retryable: false,
      code: 'EXECUTION_SUSPENDED',
      notice: { kind: 'suspended', reported: false },
    });
    const budget = parseFrame({
      id: '10',
      event: 'execution.failed',
      data: JSON.stringify({ code: 'MEMBER_BUDGET_EXHAUSTED', response_metadata: { blocked_notice: { kind: 'budget_exceeded', reported: true } } }),
    });
    expect(reduceTurn(INITIAL_TURN, budget).error).toMatchObject({ budget: 'member', notice: { kind: 'budget_exceeded', reported: true } });
    const cap = parseFrame({
      id: '11',
      event: 'execution.failed',
      data: JSON.stringify({ code: 'CAP_REACHED', cap: 'max_tool_calls', response_metadata: { blocked_notice: { kind: 'cap_reached', reported: true } } }),
    });
    expect(reduceTurn(INITIAL_TURN, cap).error).toMatchObject({ code: 'CAP_REACHED', cap: 'max_tool_calls', notice: { kind: 'cap_reached', reported: true } });
  });

  it('keeps the code-derived notice for an execution.failed frame without one', () => {
    for (const metadata of [undefined, {}, { blocked_notice: { kind: 'a_future_kind', reported: true } }]) {
      const frame = parseFrame({
        id: '9',
        event: 'execution.failed',
        data: JSON.stringify({ code: 'CAP_REACHED', safe_message: 'x', ...(metadata === undefined ? {} : { response_metadata: metadata }) }),
      });
      expect(frame.kind).toBe('failed');
      expect(reduceTurn(INITIAL_TURN, frame).error?.notice).toEqual({ kind: 'cap_reached', reported: false });
    }
    const plain = parseFrame({ id: '9', event: 'execution.failed', data: '{"code":"MODEL_TIMEOUT","safe_message":"late"}' });
    expect(reduceTurn(INITIAL_TURN, plain).error?.notice).toBeUndefined();
  });

  it('ends on llm_error', () => {
    const { state, consumed, total } = play('llm-error');
    expect(state.phase).toBe('failed');
    expect(state.error?.message).toBe('[provider error text]');
    expect(consumed).toBe(total);
  });

  it('treats a run-level HITL pause as terminal', () => {
    const { state, consumed, total } = play('hitl-terminal');
    // This synthesised interrupt has no interrupt_id and no actions: nothing
    // mobile can answer, so the pause is unanswerable here (the UI offers the
    // web app). The worker golden frames cover the real shapes.
    expect(state).toMatchObject({ phase: 'paused', status: null, pause: null });
    expect(consumed).toBe(total);
  });

  it('does NOT end the turn on a fan-out child HITL pause', () => {
    const frames = framesOf('hitl-fanout-child');
    expect(isTurnTerminal(frames[1])).toBe(false);
    const { state, consumed, total } = play('hitl-fanout-child');
    expect(consumed).toBe(total);
    expect(state).toMatchObject({ phase: 'done', content: 'Sibling output.' });
  });

  it('ends on mcp_authorization_required only when it carries authorization_requests', () => {
    const frames = framesOf('mcp-authorization');
    expect(isTurnTerminal(frames[1])).toBe(false);
    expect(isTurnTerminal(frames[2])).toBe(true);
    expect(play('mcp-authorization').state.phase).toBe('paused');
  });

  it('asks for a REST refill on replay_reset', () => {
    const { state, history } = play('replay-reset');
    expect(history[0].refreshRequests).toBe(1);
    expect(state).toMatchObject({ phase: 'done', content: 'whole tail' });
  });
});

describe('turnReducer edge cases', () => {
  const node = (type: string, extra: Record<string, unknown> = {}): Frame => ({ kind: 'node', node: { type, ...extra } });

  it('pipeline_finish uses its content only when nothing streamed', () => {
    expect(reduceTurn(INITIAL_TURN, node('pipeline_finish', { content: 'snapshot' })).content).toBe('snapshot');
    const streamed = reduceTurn(INITIAL_TURN, node('agent_llm_chunk', { content: 'live' }));
    expect(reduceTurn(streamed, node('pipeline_finish', { content: 'other' })).content).toBe('live');
  });

  it('ignores frames after the turn settled', () => {
    const done = reduceTurn(INITIAL_TURN, node('pipeline_finish'));
    expect(reduceTurn(done, node('agent_llm_chunk', { content: 'late' }))).toBe(done);
  });

  it('counts unknown and invalid frames without failing', () => {
    let s = reduceTurn(INITIAL_TURN, node('brand_new_type'));
    s = reduceTurn(s, { kind: 'invalid', event: 'execution.node_event' });
    s = reduceTurn(s, { kind: 'other', event: 'index.ingest.completed' });
    expect(s.unknownFrames).toBe(3);
    expect(s.phase).toBe('streaming');
  });

  it('ignores non-string content and the thinking channel', () => {
    const s = reduceTurn(INITIAL_TURN, node('agent_llm_chunk', { content: { x: 1 }, thinking: 'hmm' }));
    expect(s.content).toBe('');
  });

  it('falls back to a generic message for an empty failure', () => {
    expect(reduceTurn(INITIAL_TURN, node('agent_exception')).error?.message).toBe(GENERIC_FAILURE);
    expect(reduceTurn(INITIAL_TURN, { kind: 'failed', failure: {} }).error).toEqual({
      message: GENERIC_FAILURE,
      retryable: false,
    });
  });
});

describe('parseFrame', () => {
  it('validates node events at the boundary', () => {
    expect(parseFrame({ id: '1', event: 'execution.node_event', data: 'not json' }).kind).toBe('invalid');
    expect(parseFrame({ id: '1', event: 'execution.node_event', data: '{"type":5}' }).kind).toBe('invalid');
    expect(parseFrame({ id: '1', event: 'execution.node_event', data: '{"type":"x","extra":1}' })).toEqual({
      kind: 'node',
      node: { type: 'x', extra: 1 },
    });
    expect(parseFrame({ id: '1', event: 'index.ingest.completed', data: '{}' })).toEqual({
      kind: 'other',
      event: 'index.ingest.completed',
    });
  });
});

describe('turnReducer and client contract 1.38', () => {
  it('reads the participant keys and leaves an agent_state frame inert', () => {
    const chunk = parseFrame({
      id: '1',
      event: 'execution.node_event',
      data: `{"type":"agent_llm_chunk","content":"Hi","participant_id":"${gid(7)}","addressed_to":[],"response_metadata":{}}`,
    });
    expect(chunk).toMatchObject({ kind: 'node', node: { participant_id: gid(7), addressed_to: [] } });
    const started = reduceTurn({ ...INITIAL_TURN, phase: 'streaming' }, chunk);
    const state = parseFrame({
      id: '1',
      event: 'execution.node_event',
      data: `{"type":"agent_state","participant_id":"${gid(7)}","addressed_to":[],"state":"speaking","response_metadata":{}}`,
    });
    expect(state).toMatchObject({ kind: 'node', node: { type: 'agent_state', state: 'speaking' } });
    const after = reduceTurn(started, state);
    expect(after).toEqual(started);
    expect(isTurnTerminal(state)).toBe(false);
  });
});
