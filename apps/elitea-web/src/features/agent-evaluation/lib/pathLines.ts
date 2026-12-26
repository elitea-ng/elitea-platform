/**
 * "Expected vs actual" of a run's cases (issue 4135): one line per expected-path
 * rule, read from the path results of the case (`evidence.path_check.lines`).
 *
 * Several dimensions can judge the same case, each one its own group of rules,
 * so the lines of a case are collected from every result of it and a rule that
 * two results both name is listed once. Two identical required calls inside ONE
 * result are two rules and are listed as two. A result that was skipped has no lines.
 * Nothing is made up: a case with no path result has no lines, and a rule that
 * could not be judged says so instead of passing.
 */
import type { EvalRunResult } from '@/shared/api/generated/model';

export type PathLineState = 'held' | 'broken' | 'unjudged';

export interface PathLineView {
  readonly rule: string;
  readonly expected: string;
  readonly actual: string;
  readonly state: PathLineState;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function parseLine(raw: unknown): PathLineView | undefined {
  if (!isRecord(raw)) return undefined;
  const { rule, expected, actual, held, judged } = raw;
  if (typeof rule !== 'string' || typeof expected !== 'string' || typeof actual !== 'string') return undefined;
  const state: PathLineState = judged !== true ? 'unjudged' : held === true ? 'held' : 'broken';
  return { rule, expected, actual, state };
}

function linesOf(result: EvalRunResult): readonly PathLineView[] {
  const evidence: Record<string, unknown> | undefined = result.evidence;
  const check = evidence?.['path_check'];
  if (!isRecord(check) || !Array.isArray(check['lines'])) return [];
  return check['lines'].flatMap((raw) => {
    const line = parseLine(raw);
    return line === undefined ? [] : [line];
  });
}

/** The rule lines of each case, by case id, in the order the server judged them. */
export function pathLinesByCase(results: readonly EvalRunResult[]): ReadonlyMap<string, readonly PathLineView[]> {
  const byCase = new Map<string, PathLineView[]>();
  // How many times each line is already listed for a case. A result names its
  // own lines n times; only the part beyond what an earlier result listed is new.
  const listed = new Map<string, number>();
  for (const result of results) {
    const inThisResult = new Map<string, number>();
    for (const line of linesOf(result)) {
      const key = `${result.dataset_case_id}\u0000${line.rule}\u0000${line.expected}`;
      const nth = (inThisResult.get(key) ?? 0) + 1;
      inThisResult.set(key, nth);
      if (nth <= (listed.get(key) ?? 0)) continue;
      listed.set(key, nth);
      byCase.set(result.dataset_case_id, [...(byCase.get(result.dataset_case_id) ?? []), line]);
    }
  }
  return byCase;
}

/** How many of a case's lines are broken, for the row's summary. */
export function brokenLineCount(lines: readonly PathLineView[] | undefined): number {
  return lines?.filter((line) => line.state === 'broken').length ?? 0;
}
