/** The rows of the "Usage per case" card (issue 4163): every case of the run, joined to its usage. */
import type { AnalyticsEvaluationCase, AnalyticsEvaluationRun, EvalRunResult } from '@/shared/api/generated/model';

import { caseTurns } from './runInsights';

export interface CaseUsageRow {
  readonly caseId: string;
  readonly input: string | undefined;
  readonly timedOut: boolean;
  /** `undefined` when the gateway recorded no call for the case. */
  readonly usage: AnalyticsEvaluationCase | undefined;
}

/** Empty when the per-case figures could not be read. */
export function caseUsageRows(results: readonly EvalRunResult[], analytics: AnalyticsEvaluationRun | undefined): CaseUsageRow[] {
  if (analytics?.available !== true || analytics.by_case === undefined) return [];
  const usages = new Map(analytics.by_case.map((entry) => [entry.case_id, entry]));
  const inputs = new Map<string, string>();
  for (const result of results) {
    const input: unknown = result.evidence?.['input'];
    if (typeof input === 'string') inputs.set(result.dataset_case_id, input);
  }
  const truncated = analytics.by_case_truncated === true;
  const turns = caseTurns(results);
  const listed = new Set(turns.map((turn) => turn.caseId));
  const rows = turns.map((turn) => ({ caseId: turn.caseId, input: inputs.get(turn.caseId), timedOut: turn.timedOut, usage: usages.get(turn.caseId) }));
  // A cut list says nothing about the cases it left out, so they get no row.
  const known = truncated ? rows.filter((row) => row.usage !== undefined) : rows;
  // A case with calls and no result row still counts toward the run's total.
  const extra = analytics.by_case.filter((entry) => !listed.has(entry.case_id));
  return [...known, ...extra.map((entry) => ({ caseId: entry.case_id, input: undefined, timedOut: false, usage: entry }))];
}
