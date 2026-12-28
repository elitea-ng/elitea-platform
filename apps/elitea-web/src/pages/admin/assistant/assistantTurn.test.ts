import { describe, expect, it } from 'vitest';

import { EMPTY_TURN, turnFailed, turnFrame, turnStarted, type TurnState } from './assistantTurn';

const ID = 'pl_0123456789abcdef0123456789abcdef';

function run(frames: readonly Record<string, unknown>[]): TurnState {
  let state = turnStarted(EMPTY_TURN, 'Which projects have no budget?', 'q');
  frames.forEach((frame, index) => {
    state = turnFrame(state, frame, `f${String(index)}`);
  });
  return state;
}

describe('the events of a turn', () => {
  it('starts running with the question', () => {
    const state = turnStarted(EMPTY_TURN, 'Hello', 'q');
    expect(state.running).toBe(true);
    expect(state.items).toEqual([{ kind: 'user', id: 'q', text: 'Hello' }]);
  });

  it('joins pieces of an answer and ends on the final frame', () => {
    const state = run([
      { type: 'agent_llm_chunk', content: 'Three ' },
      { type: 'agent_llm_chunk', content: 'projects.' },
      { type: 'agent_response', content: 'Three projects.' },
    ]);
    expect(state.running).toBe(false);
    expect(state.items.filter((item) => item.kind === 'answer')).toEqual([{ kind: 'answer', id: 'f0', text: 'Three projects.' }]);
  });

  it('takes the whole answer when no piece came', () => {
    const state = run([{ type: 'full_message', content: 'Done.' }]);
    expect(state.items[1]).toEqual({ kind: 'answer', id: 'f0', text: 'Done.' });
    expect(state.running).toBe(false);
  });

  it('adds one card for a plan tool result, once', () => {
    const tool = {
      type: 'agent_tool_end',
      response_metadata: { tool_name: 'plan_set_budget', tool_output: JSON.stringify({ plan_id: ID, summary: 'Set a budget' }) },
    };
    const state = run([tool, tool]);
    expect(state.items.filter((item) => item.kind === 'plan')).toHaveLength(1);
  });

  it('shows no card for the result of a read tool', () => {
    const state = run([{ type: 'agent_tool_end', response_metadata: { tool_name: 'list_users', tool_output: '{"users":[]}' } }]);
    expect(state.items.some((item) => item.kind === 'plan')).toBe(false);
  });

  it('ends with a failure on an error frame, and once', () => {
    const state = run([{ type: 'error', content: 'x' }, { type: 'agent_exception' }]);
    expect(state.running).toBe(false);
    expect(state.items.filter((item) => item.kind === 'failed')).toHaveLength(1);
  });

  it('starts a new answer after a plan card', () => {
    const state = run([
      { type: 'agent_llm_chunk', content: 'Plan:' },
      { type: 'agent_tool_end', response_metadata: { tool_name: 'plan_set_budget', tool_output: { plan_id: ID } } },
      { type: 'agent_llm_chunk', content: 'Review it.' },
    ]);
    expect(state.items.map((item) => item.kind)).toEqual(['user', 'answer', 'plan', 'answer']);
  });

  it('ignores a frame it does not know', () => {
    expect(run([{ type: 'agent_graph_something' }, { content: 'no type' }]).items).toHaveLength(1);
  });

  it('does not fail a turn that is not running', () => {
    expect(turnFailed(EMPTY_TURN, 'x')).toBe(EMPTY_TURN);
  });
});
