/**
 * The cost of a part of a run (issue 4142): the amount the gateway billed, from
 * the usage ledger, once every model call has its ledger row.
 *
 * FOUR STATES, NEVER MIXED. `settled` is the billed amount. `settling` means
 * rows are still expected. `unknown` means the amount cannot be determined and
 * has a reason. `estimate` is a server from before client contract 1.143, which
 * sends no settlement: only then is the catalogue estimate used.
 *
 * ABSENCE IS NOT ZERO. Only `settled` and a priced `estimate` have an amount.
 * A state this build does not know reads as `unknown`.
 */
import type { AnalyticsEvaluationSettlement, AnalyticsUsageFigures } from '@/shared/api/generated/model';

const SETTLED = 'evaluation.cost_settled';
const SETTLING = 'evaluation.cost_settling';
/** The reason of a cost that a call without a price or a token count makes unknown. */
export const UNPRICED = 'evaluation.cost_unpriced';
const NANO_PER_USD = 1_000_000_000;

export interface CostFigure {
  readonly state: 'settled' | 'settling' | 'unknown' | 'estimate';
  /** US dollars; `undefined` unless the amount is known. */
  readonly usd: number | undefined;
  /** The registered code that says why the cost is unknown. */
  readonly reason: string | undefined;
  readonly billedCalls: number | undefined;
  readonly expectedCalls: number | undefined;
}

export function usdOfNano(nano: number | undefined): number | undefined {
  return nano === undefined ? undefined : nano / NANO_PER_USD;
}

export function isSettling(settlement: AnalyticsEvaluationSettlement | undefined): boolean {
  return settlement?.state === SETTLING;
}

/** The estimate, when it prices every call; a sum with an unpriced call is a lower bound and not a cost. */
function estimateOf(figures: AnalyticsUsageFigures | undefined): CostFigure {
  const priced = figures !== undefined && figures.unpriced_calls === 0;
  return { state: 'estimate', usd: priced ? figures.total_cost : undefined, reason: undefined, billedCalls: undefined, expectedCalls: undefined };
}

export function costOf(settlement: AnalyticsEvaluationSettlement | undefined, figures: AnalyticsUsageFigures | undefined): CostFigure {
  if (settlement === undefined) return estimateOf(figures);
  const calls = { billedCalls: settlement.billed_calls, expectedCalls: settlement.expected_calls };
  if (settlement.state === SETTLED && settlement.billed_nano_usd !== undefined) {
    return { state: 'settled', usd: usdOfNano(settlement.billed_nano_usd), reason: undefined, ...calls };
  }
  if (isSettling(settlement)) return { state: 'settling', usd: undefined, reason: undefined, ...calls };
  return { state: 'unknown', usd: undefined, reason: settlement.reason, ...calls };
}
