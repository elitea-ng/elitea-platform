/** Display formatting for the insights cards. `undefined` is "not recorded", never zero. */
import { t } from '@/shared/i18n';
import { formatSmallUsd } from '@/shared/lib/money';

import { UNPRICED, type CostFigure } from './settledCost';

function notRecorded(): string {
  return t('features.agentEvaluation.insights.notRecorded', 'not recorded');
}

export function formatMs(value: number | undefined): string {
  if (value === undefined) return notRecorded();
  if (value >= 1000) {
    return t('features.agentEvaluation.insights.seconds', '{{value}} s', { value: (value / 1000).toFixed(1) });
  }
  return t('features.agentEvaluation.insights.milliseconds', '{{value}} ms', { value: Math.round(value) });
}

export function formatCount(value: number | undefined): string {
  return value === undefined ? notRecorded() : new Intl.NumberFormat().format(value);
}

const CENT = 0.01;

/** Money of a run in USD. A missing price is not "free", and a non-zero amount is never shown as zero. */
export function formatCost(value: number | undefined): string {
  if (value === undefined) return t('features.agentEvaluation.insights.unpriced', 'not priced');
  if (value < CENT) return formatSmallUsd(value);
  return new Intl.NumberFormat(undefined, {
    style: 'currency',
    currency: 'USD',
    maximumFractionDigits: value < 1 ? 4 : 2,
  }).format(value);
}

/** A signed difference, or "no comparison" when one side is missing. */
export function formatDelta(value: number | undefined, format: (n: number) => string): string {
  if (value === undefined) return t('features.agentEvaluation.insights.noComparison', 'n/a');
  const sign = value > 0 ? '+' : value < 0 ? '-' : '';
  return `${sign}${format(Math.abs(value))}`;
}

/** A change as a signed whole percent ("+60%"); "n/a" when the reference is 0 or a side is missing. */
export function formatPercent(value: number | undefined): string {
  if (value === undefined) return t('features.agentEvaluation.insights.noComparison', 'n/a');
  const rounded = Math.round(value);
  return `${rounded > 0 ? '+' : ''}${rounded}%`;
}

/** Why a billed cost is unknown, in words. A code this build does not know gets the plain sentence. */
function unknownCostText(reason: string | undefined): string {
  switch (reason) {
    case UNPRICED:
      return t('features.agentEvaluation.insights.costUnpriced', 'Unknown: a model call has no price or no token count');
    case 'evaluation.cost_rows_missing':
      return t('features.agentEvaluation.insights.costRowsMissing', 'Unknown: the usage ledger does not have every model call');
    case 'evaluation.cost_calls_missing':
      return t('features.agentEvaluation.insights.costCallsMissing', 'Unknown: the request log does not have every model call');
    case 'evaluation.cost_ledger_unavailable':
      return t('features.agentEvaluation.insights.costLedgerUnavailable', 'Unknown: the usage ledger could not be read');
    case undefined:
    default:
      return t('features.agentEvaluation.insights.costUnknown', 'Unknown');
  }
}

/** The billed cost with its state: an amount only when it is settled. */
export function formatBilled(cost: CostFigure): string {
  switch (cost.state) {
    case 'settled':
      return t('features.agentEvaluation.insights.costBilled', 'Settled: {{amount}} billed', { amount: formatCost(cost.usd) });
    case 'settling':
      return t('features.agentEvaluation.insights.costSettlingCalls', 'Settling: {{billed}} of {{expected}} calls billed', {
        billed: formatCount(cost.billedCalls),
        expected: formatCount(cost.expectedCalls),
      });
    case 'unknown':
      return unknownCostText(cost.reason);
    case 'estimate':
      return formatCost(cost.usd);
  }
}

/** The same, short, for a cell that has only room for a value. */
export function formatCostShort(cost: CostFigure): string {
  if (cost.state === 'settling') return t('features.agentEvaluation.insights.costSettling', 'Settling');
  if (cost.state === 'unknown') return t('features.agentEvaluation.insights.costUnknown', 'Unknown');
  return formatCost(cost.usd);
}

/** The final-answer time of a case or a run; it reads Unknown, not "not recorded", when it is missing. */
export function formatAnswerTime(value: number | undefined): string {
  return value === undefined ? t('features.agentEvaluation.insights.answerUnknown', 'Unknown') : formatMs(value);
}
