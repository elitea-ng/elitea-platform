/**
 * How the cost of `canDeleteAiMessage` grows with the length of a
 * conversation (#4883).
 *
 * The list asks it for every answer, and each ask scans the history for the
 * question the answer replies to, so the work of one render is the sum over
 * the answers of the messages before them: it grows with the square of the
 * conversation. The test counts operations, not seconds: the reads of `id`
 * of the history's messages while the function is asked about every answer
 * once, for histories of 10, 100, 1,000 and 10,000 messages. The bound is N
 * log N. A function that finds a question in constant time (an index built
 * once per render) passes it.
 *
 * It fails today, and `it.fails` says so: the case goes red when the fix
 * (the rendering issue of ADR-0076, #4862) lands, and the mark must come out.
 */
import { describe, expect, it } from 'vitest';

import type { ChatMessage } from '../../lib/convertMessagesToChatHistory';
import { canDeleteAiMessage } from './canDeleteAiMessage';

/** `messages` messages, a question and its answer in turn; `count` is called at every read of an `id`. */
function conversation(messages: number, count: () => void): ChatMessage[] {
  const history: ChatMessage[] = [];
  const counted = (message: Record<string, unknown>): ChatMessage => {
    const id = message['id'];
    Object.defineProperty(message, 'id', {
      get: () => {
        count();
        return id;
      },
      enumerable: true,
    });
    return message as unknown as ChatMessage;
  };
  for (let index = 0; index < messages / 2; index += 1) {
    history.push(counted({ id: `q${String(index)}`, role: 'user', userId: 'me', content: 'question' }));
    history.push(counted({ id: `a${String(index)}`, role: 'assistant', questionId: `q${String(index)}` }));
  }
  return history;
}

function readsForOneRender(messages: number): number {
  let reads = 0;
  const history = conversation(messages, () => {
    reads += 1;
  });
  reads = 0;
  for (const message of history) {
    if (message.role !== 'user') canDeleteAiMessage(history, message, 'me');
  }
  return reads;
}

describe('canDeleteAiMessage over a long conversation', () => {
  it('is true for the reader of the question and false for another (the behaviour the scaling bound leaves alone)', () => {
    const history = conversation(4, () => undefined);
    const answer = history[1];
    if (answer === undefined) throw new Error('fixture');
    expect(canDeleteAiMessage(history, answer, 'me')).toBe(true);
    expect(canDeleteAiMessage(history, answer, 'someone-else')).toBe(false);
  });

  it.fails('reads the history at most N log N times for a history of N messages (#4862)', () => {
    for (const messages of [10, 100, 1_000, 10_000]) {
      const reads = readsForOneRender(messages);
      expect(reads, `${String(messages)} messages`).toBeLessThanOrEqual(2 * messages * Math.max(1, Math.log2(messages)));
    }
  });
});
