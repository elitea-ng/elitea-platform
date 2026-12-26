import { describe, expect, it } from 'vitest';

import type { EvalRunResult } from '@/shared/api/generated/model';

import { brokenLineCount, pathLinesByCase } from './pathLines';

function result(caseId: string, dimension: string, lines: unknown): EvalRunResult {
  return {
    id: `${caseId}-${dimension}`, run_id: '1', dataset_case_id: caseId, dimension_id: dimension,
    status: 'ok', native_score: 1, normalized_score: 100, evidence: { path_check: { lines } },
  };
}

const forbidden = { rule: 'forbidden_tool', expected: 'forbidden: getPost', actual: 'called 1 time(s)', held: false, judged: true };
const budget = { rule: 'max_tool_calls', expected: 'at most 3 tool call(s)', actual: '5 tool call(s)', held: false, judged: true };
const required = { rule: 'required_call', expected: 'required: getUser', actual: 'called 2 time(s)', held: true, judged: true };

describe('pathLinesByCase', () => {
  it('collects the lines of every dimension that judged a case, and lists a rule once', () => {
    const lines = pathLinesByCase([
      result('a', '1', [required]),
      result('a', '2', [forbidden]),
      result('a', '3', [budget, forbidden]),
    ]);
    expect(lines.get('a')?.map((line) => [line.rule, line.state])).toEqual([
      ['required_call', 'held'],
      ['forbidden_tool', 'broken'],
      ['max_tool_calls', 'broken'],
    ]);
    expect(brokenLineCount(lines.get('a'))).toBe(2);
  });

  it('lists two identical required calls of one result as two, and still lists a rule two results share once', () => {
    const first = { ...required, held: true };
    const second = { ...required, held: false, actual: 'called 1 time(s)' };
    const lines = pathLinesByCase([result('a', '1', [first, second]), result('a', '2', [first, second])]);
    expect(lines.get('a')?.map((line) => line.state)).toEqual(['held', 'broken']);
    expect(brokenLineCount(lines.get('a'))).toBe(1);
  });

  it('reads a rule that was not judged as unjudged, never as held', () => {
    const lines = pathLinesByCase([result('a', '1', [{ ...required, held: false, judged: false }])]);
    expect(lines.get('a')?.[0]?.state).toBe('unjudged');
    expect(brokenLineCount(lines.get('a'))).toBe(0);
  });

  it('has no lines for a case that no path dimension judged or a malformed record', () => {
    const lines = pathLinesByCase([
      { ...result('a', '1', []), evidence: { input: 'q' } },
      result('b', '1', 'nope'),
      result('c', '1', [{ rule: 1 }, null, 'x']),
    ]);
    expect(lines.size).toBe(0);
    expect(brokenLineCount(undefined)).toBe(0);
  });
});
