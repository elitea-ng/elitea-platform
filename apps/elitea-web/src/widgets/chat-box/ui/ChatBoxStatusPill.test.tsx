/**
 * #3544: the run status above the composer, as v1's `ChatStatusPill` showed it.
 */
import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { ChatMessage } from '@/features/chat-messages';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { ChatBoxStatusPill, chatStatusOf } from './ChatBoxStatusPill';
import { settleStoppedPause } from './hooks/useChatBoxComposer';

const question = (id: string, userId: string): ChatMessage => ({ id, role: 'user', name: 'Reader', content: 'Refund order 2001', createdAt: '2026-12-10T10:00:00Z', userId });

function answer(patch: Partial<ChatMessage> | Readonly<Record<string, unknown>>): ChatMessage {
  return { id: 'a1', role: 'assistant', content: '', createdAt: '2026-12-10T10:00:01Z', questionId: 'q1', ...patch } as ChatMessage;
}

const hitlCard = (guardrailType: string) => ({ interrupt_id: 'int-1', guardrail_type: guardrailType, node_name: 'Review', message: 'Review: Refund order 2001' });

describe('chatStatusOf', () => {
  it('reads a pipeline pause as paused, whatever the target is known as', () => {
    const history = [question('q1', '6'), answer({ hitlInterrupts: [hitlCard('pipeline_hitl')] })];
    expect(chatStatusOf(history, { userId: '6', entity: undefined })).toEqual({ kind: 'paused', entity: 'pipeline' });
  });

  it('reads an agent question as an agent pause, and a streaming answer as running', () => {
    expect(chatStatusOf([question('q1', '6'), answer({ hitlInterrupts: [hitlCard('clarifying_question')] })], { userId: '6', entity: 'agent' }))
      .toEqual({ kind: 'paused', entity: 'agent' });
    expect(chatStatusOf([question('q1', '6'), answer({ isStreaming: true })], { userId: '6', entity: 'pipeline' }))
      .toEqual({ kind: 'running', entity: 'pipeline' });
  });

  it('shows nothing for a chat with a model only, a settled answer, a decided card or another person’s turn', () => {
    expect(chatStatusOf([question('q1', '6'), answer({ isStreaming: true })], { userId: '6', entity: undefined })).toBeUndefined();
    expect(chatStatusOf([question('q1', '6'), answer({})], { userId: '6', entity: 'agent' })).toBeUndefined();
    expect(chatStatusOf([question('q1', '6'), answer({ hitlInterrupts: [{ ...hitlCard('pipeline_hitl'), decided: true }] })], { userId: '6', entity: 'pipeline' })).toBeUndefined();
    expect(chatStatusOf([question('q1', '9'), answer({ hitlInterrupts: [hitlCard('pipeline_hitl')] })], { userId: '6', entity: 'pipeline' })).toBeUndefined();
  });

  it('shows the pause to a reader whose id has not loaded (an empty id)', () => {
    const history = [question('q1', '6'), answer({ hitlInterrupts: [hitlCard('pipeline_hitl')] })];
    expect(chatStatusOf(history, { userId: '', entity: 'pipeline' })).toEqual({ kind: 'paused', entity: 'pipeline' });
  });

  it('clears every pause the stop strips, so no card stays behind', () => {
    // The bindings' shapes do not matter here, only that the settle drops them.
    const paused = answer({
      hitlInterrupts: [hitlCard('pipeline_hitl')],
      staticPause: { messageId: 'a1', kind: 'root' },
      nodeRecoveryRequired: { responseMessageId: 'a1' },
      fanoutParked: true,
    });
    const settled = settleStoppedPause(paused);
    expect([settled.staticPause, settled.nodeRecoveryRequired, settled.fanoutParked, settled.hitlInterrupts]).toEqual([undefined, undefined, undefined, undefined]);
  });

  it('shows nothing once Stop settled the paused answer', () => {
    const paused = answer({ hitlInterrupts: [hitlCard('pipeline_hitl')] });
    expect(chatStatusOf([question('q1', '6'), settleStoppedPause(paused)], { userId: '6', entity: 'pipeline' })).toBeUndefined();
  });
});

describe('ChatBoxStatusPill', () => {
  it('says the pipeline is paused for input, or running', () => {
    const { rerender } = renderWithTheme(<ChatBoxStatusPill status={{ kind: 'paused', entity: 'pipeline' }} />);
    expect(screen.getByRole('status')).toHaveTextContent('Pipeline paused — waiting for your input...');
    rerender(<ChatBoxStatusPill status={{ kind: 'running', entity: 'pipeline' }} />);
    expect(screen.getByRole('status')).toHaveTextContent('Pipeline is running...');
    rerender(<ChatBoxStatusPill status={{ kind: 'running', entity: 'agent' }} />);
    expect(screen.getByRole('status')).toHaveTextContent('Agent is running...');
    rerender(<ChatBoxStatusPill status={undefined} />);
    expect(screen.queryByRole('status')).toBeNull();
  });
});
