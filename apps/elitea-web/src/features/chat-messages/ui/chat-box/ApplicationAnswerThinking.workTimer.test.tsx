/**
 * Issue 3914: "Worked for" kept counting after the answer was on screen.
 *
 * The turn stays busy until `pipeline_finish`, which the worker sends only
 * after it has settled the run; the model finished at `agent_llm_end`. The
 * timer stops there, and runs on when more work starts.
 */
import { act, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { applyChatStreamFrame, type ChatStreamContext } from '../../lib/chatStreamReducer';
import { SocketMessageType } from '../../lib/chatStreamFrame';
import type { ChatMessage } from '../../lib/convertMessagesToChatHistory';
import type { SubAgentGroupable } from '../../lib/subAgentGrouping';
import { ApplicationAnswerThinking } from './ApplicationAnswerThinking';

const START = Date.parse('2026-12-16T10:00:00Z');
const iso = (offsetMs: number) => new Date(START + offsetMs).toISOString();
const MESSAGE_ID = 'answer-1';
const CONTEXT: ChatStreamContext = { name: 'Agent', now: () => iso(0) };

function step(id: string, status: string, endedAt?: string) {
  return {
    id, type: 'tool', name: 'search', status, toolOutputs: 'ok',
    created_at: iso(0), timestamp: endedAt ?? iso(0), ...(endedAt === undefined ? {} : { ended_at: endedAt }),
  };
}
const asActions = (list: object[]) => list as unknown as SubAgentGroupable[];
const label = () => screen.getByRole('button', { name: /Worked for/ }).textContent;

describe('"Worked for" stops when the model has finished (issue 3914)', () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'] });
    vi.setSystemTime(START + 5000);
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it('holds still after agent_llm_end while the turn waits for pipeline_finish', () => {
    renderWithTheme(
      <ApplicationAnswerThinking isStreaming workEndedAt={iso(4000)} actions={asActions([step('t1', 'complete', iso(2000))])} />,
    );
    expect(label()).toContain('4s');
    act(() => {
      vi.advanceTimersByTime(10_000);
    });
    expect(label()).toContain('4s');
  });

  it('keeps counting while a step still runs, even after a model step ended', () => {
    renderWithTheme(
      <ApplicationAnswerThinking isStreaming workEndedAt={iso(4000)} actions={asActions([step('t1', 'processing')])} />,
    );
    act(() => {
      vi.advanceTimersByTime(10_000);
    });
    expect(label()).toContain('15s');
  });

  it('keeps counting while a step waits for an approval or a sub-agent lane still runs', () => {
    const { rerender } = renderWithTheme(
      <ApplicationAnswerThinking isStreaming workEndedAt={iso(4000)} actions={asActions([step('t1', 'action_required')])} />,
    );
    act(() => {
      vi.advanceTimersByTime(10_000);
    });
    expect(label()).toContain('15s');
    const lane = { agentId: 'a1', parentCallId: 't1', ordinal: 1, status: 'running' as const, items: [] };
    rerender(<ApplicationAnswerThinking isStreaming workEndedAt={iso(4000)} subAgents={[lane]} actions={asActions([step('t1', 'complete', iso(2000))])} />);
    act(() => {
      vi.advanceTimersByTime(5_000);
    });
    expect(label()).toContain('20s');
  });
});

describe('llmEndedAt in the stream reducer (issue 3914)', () => {
  const pending = (): ChatMessage => ({
    id: MESSAGE_ID, role: 'assistant', name: 'Agent', content: 'Hello', createdAt: iso(0), isStreaming: true, isLoading: false,
  });
  const frame = (type: string, extra: Record<string, unknown> = {}) => ({ type, message_id: MESSAGE_ID, stream_id: 's-1', ...extra });

  it('is stamped by the model step closing and cleared by the next one starting', () => {
    const ended = applyChatStreamFrame([pending()], frame(SocketMessageType.AgentLlmEnd, {
      created_at: iso(4000), response_metadata: { tool_run_id: 'run-1', thinking_steps: [] },
    }), CONTEXT);
    expect(ended[0]?.llmEndedAt).toBe(iso(4000));
    expect(ended[0]?.isStreaming).toBe(true);

    const restarted = applyChatStreamFrame(ended, frame(SocketMessageType.AgentLlmStart, { created_at: iso(6000) }), CONTEXT);
    expect(restarted[0]?.llmEndedAt).toBeUndefined();
  });

  it('is not stamped from the browser clock when the frame has no server time', () => {
    const ended = applyChatStreamFrame([pending()], frame(SocketMessageType.AgentLlmEnd, {
      response_metadata: { tool_run_id: 'run-1', thinking_steps: [] },
    }), CONTEXT);
    expect(ended[0]?.llmEndedAt).toBeUndefined();
  });

  it('is not stamped by a pipeline LLM node, which other nodes may follow', () => {
    const ended = applyChatStreamFrame([pending()], frame(SocketMessageType.AgentLlmEnd, {
      created_at: iso(4000),
      response_metadata: { tool_run_id: 'run-1', thinking_steps: [{ tool_run_id: 'node-1', text: 'x', metadata: { node_type: 'llm' } }] },
    }), CONTEXT);
    expect(ended[0]?.llmEndedAt).toBeUndefined();
  });
});
