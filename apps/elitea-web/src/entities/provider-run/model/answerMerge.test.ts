import { describe, expect, it } from 'vitest';

import { answerFragment, createAnswerMerge } from './answerMerge';

describe('createAnswerMerge (issue 3975)', () => {
  it('shows the stream when it is ahead, and the poll adds nothing it already showed', () => {
    const merge = createAnswerMerge();
    expect(merge.fromStream(0, 'Refunds live')).toBe('Refunds live');
    expect(merge.fromPoll('Refunds ')).toBe('');
    expect(merge.fromPoll('live')).toBe('');
    expect(merge.fromStream(1, ' in billing.')).toBe(' in billing.');
    expect(merge.fromPoll(' in billing.')).toBe('');
  });

  it('lets the poll catch up from where a stream that fell behind stopped', () => {
    const merge = createAnswerMerge();
    expect(merge.fromStream(0, 'Refunds ')).toBe('Refunds ');
    expect(merge.fromPoll('Refunds live in ')).toBe('live in ');
    // A late stream frame that the poll already showed adds only what is new.
    expect(merge.fromStream(1, 'live in billing.')).toBe('billing.');
  });

  it('gives the stream up for good at a lost frame, so the answer never has a hole', () => {
    const merge = createAnswerMerge();
    expect(merge.fromStream(0, 'A ')).toBe('A ');
    expect(merge.fromStream(2, 'C ')).toBe('');
    expect(merge.fromStream(3, 'D')).toBe('');
    expect(merge.fromPoll('A ')).toBe('');
    expect(merge.fromPoll('B ')).toBe('B ');
    expect(merge.fromPoll('C D')).toBe('C D');
  });

  it('takes nothing more from a closed stream (Stop)', () => {
    const merge = createAnswerMerge();
    merge.closeStream();
    expect(merge.fromStream(0, 'late')).toBe('');
    expect(merge.fromPoll('polled')).toBe('polled');
  });
});

describe('answerFragment', () => {
  it('reads the llm_chunk envelope, as a string or parsed, and nothing else', () => {
    expect(answerFragment('{"event":"llm_chunk","data":{"text":"Refunds "}}')).toBe('Refunds ');
    expect(answerFragment({ event: 'llm_chunk', data: { text: 'x' } })).toBe('x');
    for (const other of [
      'Searching the graph',
      '{"event":"tool_start","data":{"text":"x"}}',
      '{"event":"llm_chunk","data":{"text":""}}',
      '{"event":"llm_chunk"}',
      '{not json',
      null,
      42,
    ]) {
      expect(answerFragment(other)).toBeNull();
    }
  });
});
