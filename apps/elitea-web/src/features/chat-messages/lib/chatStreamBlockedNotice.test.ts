/**
 * ADR-0058 E6.3: a failure frame's `response_metadata.blocked_notice` lands on
 * the answer, and an `agent_tool_error`'s on the refused call for the tool
 * kinds only. The notices are the contract's examples.
 */
import { describe, expect, it } from 'vitest';

import { blockedNoticeExampleValues } from '@/test/blockedNoticeExamples';

import { applyChatStreamFrame, type ChatStreamContext, type ToolAction } from './chatStreamReducer';
import { SocketMessageType } from './chatStreamFrame';
import type { ChatMessage } from './convertMessagesToChatHistory';

const MESSAGE_ID = '63c6d989-2860-5d68-9e3e-3587c63350d3';
const CONTEXT: ChatStreamContext = { name: 'Agent', now: () => '2026-12-06T00:00:00.000Z' };
const examples = blockedNoticeExampleValues();

function pending(): ChatMessage {
  return { id: MESSAGE_ID, role: 'assistant', name: 'Agent', content: '', createdAt: '2026-12-06T00:00:00.000Z', isStreaming: true, isLoading: true };
}

function frame(type: string, extra: Record<string, unknown> = {}) {
  return { type, message_id: MESSAGE_ID, stream_id: 's-1', ...extra };
}

describe('blocked notices on the stream', () => {
  for (const type of [SocketMessageType.Error, SocketMessageType.LlmError, SocketMessageType.AgentException]) {
    it(`a ${type} frame carries its notice onto the answer`, () => {
      const next = applyChatStreamFrame([pending()], frame(type, { content: 'refused', response_metadata: { blocked_notice: examples.BlockedNoticeCapReached } }), CONTEXT);
      expect(next[0]?.exception).toBe('refused');
      expect(next[0]?.blockedNotice?.kind).toBe('cap_reached');
    });
  }

  it('a failure frame without a notice, or with an unknown kind, gives none', () => {
    const plain = applyChatStreamFrame([pending()], frame(SocketMessageType.Error, { content: 'boom' }), CONTEXT);
    expect(plain[0]?.blockedNotice).toBeUndefined();
    const unknown = applyChatStreamFrame([pending()], frame(SocketMessageType.Error, { content: 'boom', response_metadata: { blocked_notice: { kind: 'future', reported: true } } }), CONTEXT);
    expect(unknown[0]?.blockedNotice).toBeUndefined();
  });

  it('a new turn clears the last failure notice', () => {
    const failed = applyChatStreamFrame([pending()], frame(SocketMessageType.Error, { content: 'x', response_metadata: { blocked_notice: examples.BlockedNoticeRateLimited } }), CONTEXT);
    const next = applyChatStreamFrame([{ ...failed[0] as ChatMessage, isStreaming: true }], frame(SocketMessageType.AgentStart, {}), CONTEXT);
    expect(next[0]?.blockedNotice).toBeUndefined();
  });

  function refusedTool(notice: unknown): ToolAction | undefined {
    let history = applyChatStreamFrame([pending()], frame(SocketMessageType.AgentToolStart, { response_metadata: { tool_run_id: 'r1', tool_name: 'fetch' } }), CONTEXT);
    history = applyChatStreamFrame(history, frame(SocketMessageType.AgentToolError, { content: 'refused', response_metadata: { tool_run_id: 'r1', blocked_notice: notice } }), CONTEXT);
    return (history[0]?.toolActions as readonly ToolAction[] | undefined)?.[0];
  }

  for (const name of ['BlockedNoticeToolDenied', 'BlockedNoticeApprovalRejected', 'BlockedNoticeEgressRefused']) {
    it(`an agent_tool_error puts ${name} on the refused call`, () => {
      const action = refusedTool(examples[name]);
      expect(action?.['status']).toBe('error');
      expect((action?.['blockedNotice'] as { kind?: string } | undefined)?.kind).toBe(examples[name]?.kind);
    });
  }

  it('a notice of a turn kind is not a tool-row notice', () => {
    expect(refusedTool(examples.BlockedNoticeRateLimited)?.['blockedNotice']).toBeUndefined();
  });
});
