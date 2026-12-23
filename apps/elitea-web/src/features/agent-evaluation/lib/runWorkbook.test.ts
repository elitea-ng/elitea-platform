import { describe, expect, it } from 'vitest';

import type { AnalyticsEvaluationRun } from '@/shared/api/generated/model';

import { ANALYTICS, RUN, scorecardOf } from '../__tests__/runAnalyticsFixtures';
import { runWorkbook } from './runWorkbook';

const labels = { date: '20 Dec 2026', suite: 'Nightly', dataset: 'Support', version: 'base' };

function sheet(source: Partial<Parameters<typeof runWorkbook>[0]>, name: string) {
  const sheets = runWorkbook({ scorecard: scorecardOf(), labels, analytics: ANALYTICS, usageNote: undefined, ...source });
  return sheets.find((entry) => entry.name === name)?.rows;
}

describe('runWorkbook', () => {
  it('states the verdict, the reason and the counts of the run', () => {
    const rows = sheet({}, 'Summary');
    expect(rows).toContainEqual(['Verdict', 'Warning']);
    expect(rows).toContainEqual(['Reason', '1 of 1 target(s) missed']);
    expect(rows).toContainEqual(['Met all targets', 0]);
    expect(rows).toContainEqual(['Missed', 3]);
    expect(rows).toContainEqual(['Billed cost (USD)', 0.06]);
  });

  it('holds a result as the scorecard shows it, without a score for a failed one', () => {
    const rows = sheet({}, 'Results') ?? [];
    expect(rows[1]).toEqual(['11', 'What is new?', 'Helpfulness', 'ok', 50, '>= 70', 'Missed', '=cmd|calc']);
    expect(rows[2]).toEqual(['12', undefined, 'Helpfulness', 'error', undefined, '>= 70', undefined, 'timed out']);
  });

  it('never holds the steps of a case', () => {
    const sheets = runWorkbook({ scorecard: scorecardOf(), labels, analytics: ANALYTICS, usageNote: undefined });
    expect(JSON.stringify(sheets)).not.toContain('a step output');
  });

  it('has usage rows that add up to the run', () => {
    for (const name of ['Usage by user', 'Usage by model']) {
      const rows = (sheet({}, name) ?? []).slice(1);
      expect(rows.reduce((sum, row) => sum + Number(row[1]), 0)).toBe(5);
      expect(rows.reduce((sum, row) => sum + Number(row[2]), 0)).toBeCloseTo(0.06);
    }
  });

  it('has no usage sheet without an analytics answer, and says why', () => {
    const sheets = runWorkbook({ scorecard: scorecardOf(), labels, analytics: undefined, usageNote: 'Not permitted.' });
    expect(sheets.map((entry) => entry.name)).toEqual(['Summary', 'Results']);
    expect(sheets[0]?.rows).toContainEqual(['Usage', 'Not permitted.']);
  });

  it('writes an unknown cost in words and never as 0', () => {
    const totals = { ...ANALYTICS.totals, unpriced_calls: 1, total_cost: undefined };
    const analytics = { ...ANALYTICS, totals, settlement: { state: 'evaluation.cost_unknown', reason: 'evaluation.cost_unpriced' } };
    const rows = sheet({ analytics: analytics as unknown as AnalyticsEvaluationRun }, 'Summary');
    expect(rows).toContainEqual(['Billed cost (USD)', 'Unknown: a model call has no price or no token count']);
    expect(rows).toContainEqual(['Estimated cost (USD)', 'Unknown']);
  });

  it('leaves the lost figures of a row that only the ledger names empty', () => {
    const [first] = ANALYTICS.by_model ?? [];
    const lost = { ...first, model: 'lost', llm_calls: 0, total_tokens: 0, total_cost: undefined };
    const analytics = { ...ANALYTICS, by_model: [lost] } as unknown as AnalyticsEvaluationRun;
    expect(sheet({ analytics }, 'Usage by model')?.[1]).toEqual(['p / lost', undefined, 0.04]);
  });

  it('shows no verdict for a run without one', () => {
    const { summary: _summary, ...run } = RUN;
    expect(JSON.stringify(sheet({ scorecard: scorecardOf(run) }, 'Summary'))).not.toContain('Verdict');
  });
});
