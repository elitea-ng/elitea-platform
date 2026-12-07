import { describe, expect, it } from 'vitest';

import type { ChatMessage } from '@/features/chat-messages';

import { turnViewOf } from './cloudTranscriptModel';

function answer(toolActions: unknown[]): ChatMessage {
  return { id: 'm1', role: 'assistant', content: '', toolActions } as unknown as ChatMessage;
}

describe('turnViewOf', () => {
  it("shows an opened pull request as its sentence, with the link, not its JSON", () => {
    const output = JSON.stringify({ status: 'ok', message: 'Pull request #7 opened: https://github.com/o/r/pull/7', pull_request: 7, url: 'https://github.com/o/r/pull/7' });
    const view = turnViewOf(answer([{ id: 'c1', type: 'tool', name: 'open_pull_request', status: 'complete', toolOutputs: output }]));
    expect(view.items[0]).toMatchObject({
      tool: 'open_pull_request',
      remote: true,
      result: { ok: true, summary: 'Pull request #7 opened: https://github.com/o/r/pull/7' },
      link: { href: 'https://github.com/o/r/pull/7', label: 'Open pull request #7' },
    });
    const pushed = JSON.stringify({ status: 'ok', message: 'Pushed 2 commit(s)', branch: 'cloud_v2', url: 'https://gitlab.example.com/g/r/-/tree/cloud_v2' });
    const push = turnViewOf(answer([{ id: 'c2', type: 'tool', name: 'git_push', status: 'complete', toolOutputs: pushed }]));
    expect(push.items[0]).toMatchObject({ result: { summary: 'Pushed 2 commit(s)' }, link: { href: 'https://gitlab.example.com/g/r/-/tree/cloud_v2', label: 'Open branch cloud_v2' } });
  });

  it('keeps any other tool result as it came', () => {
    const view = turnViewOf(answer([{ id: 'c2', type: 'tool', name: 'read_file', status: 'complete', toolOutputs: '{"message":"x"}' }]));
    expect(view.items[0]).toMatchObject({ result: { summary: '{"message":"x"}' } });
  });
});

describe('the cloud sub-agent lanes (client contract 1.48)', () => {
  it('shows each temporary child under its spawn_agent row, named, as a remote lane', () => {
    const message = {
      ...answer([{ id: 'call-spawn', type: 'tool', name: 'spawn_agent', status: 'complete', toolOutputs: '{}' }]),
      subAgents: [
        {
          agentId: 'a_1',
          parentCallId: 'call-spawn',
          ordinal: 1,
          displayName: 'Owl',
          avatar: 'default:owl',
          status: 'completed',
          items: [
            { type: 'tool', callId: 'k1', tool: 'grep', argsSummary: 'run_agent', ok: false, summary: 'no match' },
            { type: 'tool', callId: 'k2', tool: 'read_file' },
            { type: 'text', text: 'Found it.' },
          ],
          steps: 2,
          result: 'Found it.',
        },
      ],
    } as unknown as ChatMessage;
    const view = turnViewOf(message);
    expect(view.subAgents).toHaveLength(1);
    const lane = view.subAgents?.[0];
    expect(lane).toMatchObject({ agentId: 'a_1', parentCallId: 'call-spawn', displayName: 'Owl', avatar: 'default:owl', temporary: true, status: 'completed', steps: 2, result: 'Found it.' });
    expect(lane?.items).toEqual([
      { type: 'tool', key: 'ck1', callId: 'k1', tool: 'grep', argsSummary: 'run_agent', remote: true, result: { ok: false, summary: 'no match', truncated: false } },
      { type: 'tool', key: 'ck2', callId: 'k2', tool: 'read_file', argsSummary: '', remote: true },
      { type: 'text', key: 'ta_1-2', text: 'Found it.' },
    ]);
  });

  it('gives a reloaded lane whose call has no tool row a spawn_agent row of its own, once per call', () => {
    const lane = (agentId: string, ordinal: number) => ({ agentId, parentCallId: 'call-gone', ordinal, status: 'completed', items: [] });
    const message = { ...answer([{ id: 'c-other', type: 'tool', name: 'read_file', status: 'complete', toolOutputs: 'x' }]), subAgents: [lane('a_1', 1), lane('a_2', 2)] } as unknown as ChatMessage;
    const view = turnViewOf(message);
    const tools = view.items.flatMap((item) => (item.type === 'tool' ? [[item.tool, item.callId]] : []));
    expect(tools).toEqual([
      ['read_file', 'c-other'],
      ['spawn_agent', 'call-gone'],
    ]);
  });

  it('an answer without sub-agents has no lanes', () => {
    expect(turnViewOf(answer([])).subAgents).toBeUndefined();
  });
});

describe('a refused cloud answer (ADR-0058 E6.4)', () => {
  const failed = (extra: Partial<ChatMessage>): ChatMessage =>
    ({ id: 'a1', role: 'assistant', content: '', exception: 'refused by entry-x', failureCode: 'MODEL_REQUEST_REJECTED', ...extra }) as unknown as ChatMessage;

  it("carries the failure frame's notice and the run the notices route is asked for", () => {
    const blockedNotice = { kind: 'guardrail' as const, stage: 'input' as const, reported: true };
    const error = turnViewOf(failed({ blockedNotice, executionId: 'exec-1' })).error;
    expect(error).toMatchObject({ code: 'MODEL_REQUEST_REJECTED', execution_id: 'exec-1', notices: [blockedNotice] });
  });

  it('a failure without a notice keeps its error alone, and a reloaded answer is asked by its task id', () => {
    const error = turnViewOf(failed({ taskId: 'task-9' })).error;
    expect(error?.notices).toBeUndefined();
    expect(error?.execution_id).toBe('task-9');
    expect(error?.message).toBe('refused by entry-x');
  });

  it("carries the reference the web chat shows for the answer: its task, else its thread (ADR-0058 E8.13b)", () => {
    expect(turnViewOf(failed({ taskId: 'task-9', threadId: 'thread-1' })).error?.support_ref).toBe('task-9');
    expect(turnViewOf(failed({ threadId: 'thread-1' })).error?.support_ref).toBe('thread-1');
    expect(turnViewOf(failed({})).error).not.toHaveProperty('support_ref');
  });
});
