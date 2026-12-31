/**
 * How the cost of `splitStreamingMarkdown` grows while an answer streams
 * (#4883).
 *
 * The chat splits the whole answer again for every token, and the splitter
 * reads every line of it: the work of a whole stream is the sum over its
 * tokens of the lines so far, that is, it grows with the square of the
 * answer. The test counts operations, not seconds: every regular-expression
 * match (`test` or `exec`) the splitter makes, summed over a stream of N
 * tokens. The bound is N log N. A splitter that remembers where it stopped
 * (work per token that does not depend on the answer so far) passes it.
 *
 * It fails today, and `it.fails` says so: the case goes red when the fix lands
 * and the mark must come out. The fix is the streaming rendering issue of
 * ADR-0076 (#4862).
 */
import { afterEach, describe, expect, it, vi } from 'vitest';

import { splitStreamingMarkdown } from './streamingMarkdown';

/** Five words to a line and a blank line after every fourth line: blocks that really split. */
function streamedAnswer(tokens: number): string[] {
  const steps: string[] = [];
  let text = '';
  for (let index = 0; index < tokens; index += 1) {
    const endOfLine = index % 5 === 4;
    const endOfBlock = endOfLine && index % 20 === 19;
    text += `w${String(index)}${endOfBlock ? '\n\n' : endOfLine ? '\n' : ' '}`;
    steps.push(text);
  }
  return steps;
}

/** Regular-expression matches made while splitting every prefix of a stream of `tokens` tokens. */
function matchesForStream(tokens: number): number {
  const steps = streamedAnswer(tokens);
  // A spy without an implementation calls the real method and counts the call.
  const test = vi.spyOn(RegExp.prototype, 'test');
  const exec = vi.spyOn(RegExp.prototype, 'exec');
  try {
    for (const step of steps) splitStreamingMarkdown(step);
    return test.mock.calls.length + exec.mock.calls.length;
  } finally {
    test.mockRestore();
    exec.mockRestore();
  }
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe('splitStreamingMarkdown over a whole stream', () => {
  it.fails('makes a number of matches of at most N log N for N tokens (#4862)', () => {
    for (const tokens of [10, 100, 1_000, 2_000]) {
      const matches = matchesForStream(tokens);
      const allowed = 3 * tokens * Math.max(1, Math.log2(tokens));
      expect(matches, `${String(tokens)} tokens`).toBeLessThanOrEqual(allowed);
    }
  });
});
