/**
 * One verdict per run limit (issue 4157), derived from what the run already
 * returns: the limits frozen in `run.snapshot.limits`, `limit_reached` and
 * `limit_unchecked` on the run, and the analytics' per-case agent figures.
 * Nothing here needs a field the API does not send.
 *
 * EACH LIMIT IS JUDGED ON ITS OWN. The run row stores one reached limit (the
 * first the run hit), so a run that went over three limits shows one. Here a
 * limit is Over when its own figure is at or above it, whatever another limit
 * did.
 *
 * ONLY THE AGENT'S CALLS COUNT, as in the server (`limits.go`, issue 4156):
 * the judge's calls are not part of any limit's used value.
 *
 * ABSENCE IS NOT WITHIN. When the used figure cannot be read (the analytics are
 * missing, were pruned or were cut) or a model call has no price, the verdict
 * is Unknown, never Within. A limit already known to be reached stays Over: a
 * token count and a priced cost only grow.
 */
import type { AnalyticsEvaluationRun, EvalRun } from '@/shared/api/generated/model';

export type LimitKey = 'tokensPerCase' | 'costPerCase' | 'tokensPerRun' | 'costPerRun';
export type LimitVerdict = 'over' | 'within' | 'unknown';

export interface LimitRow {
  readonly key: LimitKey;
  readonly limit: number;
  readonly verdict: LimitVerdict;
  /** Per run: the agent's figure. Per case: the highest case. `undefined` when it could not be read. */
  readonly used: number | undefined;
  /** Per case only: cases at or over the limit, and cases the run measured. */
  readonly casesOver: number | undefined;
  readonly cases: number | undefined;
  /** Per case only: cases whose cost is unknown because a call has no price. */
  readonly casesUnknown: number | undefined;
  /** A per-run limit the run went over and did not stop at (`on_run_limit` is `report`). */
  readonly reportedOnly: boolean;
}

function present(value: number | null | undefined): value is number {
  return typeof value === 'number' && Number.isFinite(value);
}

type Figures = NonNullable<AnalyticsEvaluationRun['agent']>;
type Kind = 'tokens' | 'cost';

/** The agent's figures when the analytics could be read; `undefined` when they could not. */
function agentFigures(analytics: AnalyticsEvaluationRun | undefined): Figures | undefined {
  return analytics?.available === true ? analytics.agent : undefined;
}

function usedOf(figures: Figures | undefined, kind: Kind): number | undefined {
  return kind === 'tokens' ? figures?.total_tokens : figures?.total_cost;
}

/** A cost with an unpriced call is a lower bound: it cannot be told within. */
function costUnpriced(figures: Figures | undefined, run: EvalRun): boolean {
  return (figures?.unpriced_calls ?? 0) > 0 || run.limit_unchecked === 'cost';
}

function runVerdict(run: EvalRun, kind: Kind, limit: number, figures: Figures | undefined): LimitVerdict {
  const used = usedOf(figures, kind);
  if (run.limit_reached === kind || (present(used) && used >= limit)) return 'over';
  if (figures === undefined || (kind === 'cost' && costUnpriced(figures, run))) return 'unknown';
  return 'within';
}

function perRunRow(run: EvalRun, analytics: AnalyticsEvaluationRun | undefined, kind: Kind, limit: number): LimitRow {
  const figures = agentFigures(analytics);
  const verdict = runVerdict(run, kind, limit, figures);
  return {
    key: kind === 'tokens' ? 'tokensPerRun' : 'costPerRun',
    limit,
    verdict,
    used: usedOf(figures, kind),
    casesOver: undefined,
    cases: undefined,
    casesUnknown: undefined,
    reportedOnly: verdict === 'over' && run.snapshot?.limits?.on_run_limit === 'report',
  };
}

interface CaseTally {
  readonly over: number;
  readonly unknown: number;
  readonly highest: number | undefined;
}

function tallyCases(rows: readonly CaseFigures[], kind: Kind, limit: number): CaseTally {
  let over = 0;
  let unknown = 0;
  let highest: number | undefined;
  for (const entry of rows) {
    const used = usedOf(entry.agent, kind);
    if (present(used) && (highest === undefined || used > highest)) highest = used;
    if (present(used) && used >= limit) over += 1;
    else if (kind === 'cost' && entry.agent.unpriced_calls > 0) unknown += 1;
  }
  return { over, unknown, highest };
}

type CaseFigures = NonNullable<AnalyticsEvaluationRun['by_case']>[number];

function perCaseRow(analytics: AnalyticsEvaluationRun | undefined, kind: Kind, limit: number, cases: number): LimitRow {
  const key = kind === 'tokens' ? 'tokensPerCase' : 'costPerCase';
  const readable = analytics?.available === true && analytics.by_case_truncated !== true;
  const rows = readable ? analytics.by_case : undefined;
  if (rows === undefined) {
    return { key, limit, reportedOnly: false, verdict: 'unknown', used: undefined, casesOver: undefined, cases, casesUnknown: undefined };
  }
  const tally = tallyCases(rows, kind, limit);
  let verdict: LimitVerdict = 'within';
  if (tally.over > 0) verdict = 'over';
  else if (tally.unknown > 0) verdict = 'unknown';
  return { key, limit, reportedOnly: false, verdict, used: tally.highest, casesOver: tally.over, cases, casesUnknown: tally.unknown };
}

/** The limits the run was started with, one row each, in the order the form shows them. */
export function limitRows(run: EvalRun, analytics: AnalyticsEvaluationRun | undefined, cases: number): LimitRow[] {
  const limits = run.snapshot?.limits;
  if (limits === undefined) return [];
  const rows: LimitRow[] = [];
  if (present(limits.token_limit_per_case)) rows.push(perCaseRow(analytics, 'tokens', limits.token_limit_per_case, cases));
  if (present(limits.cost_limit_per_case)) rows.push(perCaseRow(analytics, 'cost', limits.cost_limit_per_case, cases));
  if (present(limits.token_limit_per_run)) rows.push(perRunRow(run, analytics, 'tokens', limits.token_limit_per_run));
  if (present(limits.cost_limit_per_run)) rows.push(perRunRow(run, analytics, 'cost', limits.cost_limit_per_run));
  return rows;
}
