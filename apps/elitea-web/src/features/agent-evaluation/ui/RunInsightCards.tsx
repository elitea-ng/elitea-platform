/**
 * The consumption and efficiency cards of a run (issue 2011, step A). The
 * comparison with the previous run is in `RunComparisonCard.tsx`.
 *
 * Every card is a pure function of the values it is handed. A figure that was
 * not recorded reads "not recorded"; it is never printed as 0.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { AnalyticsEvaluationRun, AnalyticsUsageFigures } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { formatAnswerTime, formatBilled, formatCost, formatCostShort, formatCount, formatMs } from '../lib/insightsFormat';
import type { Efficiency } from '../lib/runInsights';
import { costOf, type CostFigure } from '../lib/settledCost';
import type { TrajectorySummary } from '../lib/trajectory';

const cardSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  gap: '0.25rem',
  padding: '0.75rem',
  border: (theme) => `1px solid ${theme.vars.palette.divider}`,
  borderRadius: (theme) => theme.vars.shape.radiusMd,
};
const stripSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', gap: '1.5rem' };
const rowSx: SxProps<Theme> = { display: 'flex', gap: '1.5rem', flexWrap: 'wrap' };

function Stat({ label, value, testId }: { readonly label: string; readonly value: string; readonly testId: string }): ReactNode {
  return (
    <Box data-testid={testId}>
      <Typography variant="bodySmall" color="text.secondary" component="div">
        {label}
      </Typography>
      <Typography variant="labelMedium" component="div">
        {value}
      </Typography>
    </Box>
  );
}

interface RoleRowProps {
  readonly role: string;
  readonly figures: AnalyticsUsageFigures | undefined;
  readonly cost: CostFigure;
  readonly testId: string;
}

function RoleRow({ role, figures, cost, testId }: RoleRowProps): ReactNode {
  return (
    <Box sx={rowSx} data-testid={testId}>
      <Typography variant="bodyMedium" sx={{ minWidth: '4rem' }}>
        {role}
      </Typography>
      <Typography variant="bodyMedium">
        {t('features.agentEvaluation.insights.tokens', '{{tokens}} tokens', { tokens: formatCount(figures?.total_tokens) })}
      </Typography>
      {cost.state !== 'estimate' && (
        <Typography variant="bodyMedium" data-testid={`${testId}-billed`}>
          {formatBilled(cost)}
        </Typography>
      )}
      <Typography variant="bodyMedium" color={cost.state === 'estimate' ? 'text.primary' : 'role.text'}>
        {cost.state === 'estimate'
          ? formatCost(figures?.total_cost)
          : t('features.agentEvaluation.insights.estimated', '{{amount}} estimated', { amount: formatCost(figures?.total_cost) })}
      </Typography>
      <Typography variant="bodySmall" color="text.secondary">
        {t('features.agentEvaluation.insights.calls', '{{calls}} call(s)', { calls: formatCount(figures?.llm_calls) })}
      </Typography>
    </Box>
  );
}

export interface ConsumptionCardProps {
  /** `undefined` while loading; a state, not an error, for the gaps below. */
  readonly analytics: AnalyticsEvaluationRun | undefined;
  /** Why there is nothing to show: no permission, or not on this deployment. */
  readonly gap: 'forbidden' | 'unavailable' | undefined;
}

function gapText(analytics: AnalyticsEvaluationRun | undefined, gap: ConsumptionCardProps['gap']): string | undefined {
  if (gap === 'forbidden') {
    return t('features.agentEvaluation.insights.forbidden', 'Consumption figures need the analytics permission.');
  }
  if (gap === 'unavailable') {
    return t('features.agentEvaluation.insights.unavailable', 'This deployment does not record consumption.');
  }
  if (analytics?.available === false) {
    return analytics.unavailable_reason === 'log_pruned'
      ? t('features.agentEvaluation.insights.pruned', 'The gateway no longer holds this run’s calls.')
      : t('features.agentEvaluation.insights.beforeAttribution', 'This run started before consumption was recorded.');
  }
  return undefined;
}

export function ConsumptionCard({ analytics, gap }: ConsumptionCardProps): ReactNode {
  const reason = gapText(analytics, gap);
  return (
    <Box sx={cardSx} data-testid="run-consumption">
      <Typography variant="labelMedium">{t('features.agentEvaluation.insights.consumption', 'Consumption')}</Typography>
      {reason !== undefined && (
        <Typography variant="bodySmall" color="text.secondary" data-testid="run-consumption-gap">
          {reason}
        </Typography>
      )}
      {reason === undefined && analytics?.available === true && (
        <>
          <RoleRow role={t('features.agentEvaluation.insights.agent', 'Agent')} figures={analytics.agent} cost={costOf(analytics.agent_settlement, analytics.agent)} testId="run-consumption-agent" />
          <RoleRow role={t('features.agentEvaluation.insights.judge', 'Judge')} figures={analytics.judge} cost={costOf(analytics.judge_settlement, analytics.judge)} testId="run-consumption-judge" />
          <RoleRow role={t('features.agentEvaluation.insights.total', 'Total')} figures={analytics.totals} cost={costOf(analytics.settlement, analytics.totals)} testId="run-consumption-total" />
          <Typography variant="bodySmall" color="text.secondary">
            {analytics.settlement === undefined
              ? t('features.agentEvaluation.insights.estimate', 'Money is an estimate at the catalogue rate.')
              : t(
                  'features.agentEvaluation.insights.billedNote',
                  'The billed cost comes from the usage ledger and is shown when every model call is billed. The estimate uses the catalogue rate.',
                )}
          </Typography>
        </>
      )}
    </Box>
  );
}

export interface EfficiencyStripProps {
  readonly efficiency: Efficiency;
  /** Present for a run whose cases were agent runs: the tool metrics join the strip. */
  readonly trajectory?: TrajectorySummary | undefined;
}

/** Tool calls per measured case, one decimal; `undefined` when no case was measured. */
function toolCallsPerCase(trajectory: TrajectorySummary): number | undefined {
  const measured = trajectory.cases.length;
  return measured === 0 ? undefined : Math.round((trajectory.toolCalls / measured) * 10) / 10;
}

function ToolMetrics({ trajectory }: { readonly trajectory: TrajectorySummary }): ReactNode {
  return (
    <>
      <Stat
        label={t('features.agentEvaluation.insights.toolCallsPerCase', 'Tool calls per case')}
        value={formatCount(toolCallsPerCase(trajectory))}
        testId="run-efficiency-tool-calls"
      />
      <Stat label={t('features.agentEvaluation.insights.toolErrors', 'Tool errors')} value={formatCount(trajectory.toolErrors)} testId="run-efficiency-tool-errors" />
      <Stat label={t('features.agentEvaluation.insights.retries', 'Retries')} value={formatCount(trajectory.retries)} testId="run-efficiency-retries" />
    </>
  );
}

export function EfficiencyStrip({ efficiency, trajectory }: EfficiencyStripProps): ReactNode {
  const partial = efficiency.measuredCases < efficiency.totalCases;
  return (
    <Box sx={cardSx} data-testid="run-efficiency">
      <Typography variant="labelMedium">{t('features.agentEvaluation.insights.efficiency', 'Efficiency')}</Typography>
      <Box sx={stripSx}>
        <Stat label={t('features.agentEvaluation.insights.p50', 'Latency p50')} value={formatMs(efficiency.p50Ms)} testId="run-efficiency-p50" />
        <Stat label={t('features.agentEvaluation.insights.p95', 'Latency p95')} value={formatMs(efficiency.p95Ms)} testId="run-efficiency-p95" />
        {trajectory !== undefined && (
          <Stat
            label={t('features.agentEvaluation.insights.finalAnswerP50', 'Final answer p50')}
            value={formatAnswerTime(efficiency.finalAnswerP50Ms)}
            testId="run-efficiency-final-answer"
          />
        )}
        <Stat
          label={t('features.agentEvaluation.insights.timeouts', 'Timeouts')}
          value={formatCount(efficiency.measuredCases === 0 ? undefined : efficiency.timeouts)}
          testId="run-efficiency-timeouts"
        />
        <Stat label={t('features.agentEvaluation.insights.tokensPerCase', 'Tokens per case')} value={formatCount(efficiency.tokensPerCase)} testId="run-efficiency-tokens" />
        <Stat label={t('features.agentEvaluation.insights.costPerCase', 'Cost per case')} value={efficiency.costPerCase === undefined ? formatCost(undefined) : formatCostShort(efficiency.costPerCase)} testId="run-efficiency-cost" />
        {trajectory !== undefined && <ToolMetrics trajectory={trajectory} />}
      </Box>
      {trajectory !== undefined && efficiency.finalAnswerCases < efficiency.totalCases && (
        <Typography variant="bodySmall" color="role.text" data-testid="run-efficiency-final-answer-partial">
          {t('features.agentEvaluation.insights.finalAnswerPartial', 'The final-answer time is known for {{measured}} of {{total}} case(s).', {
            measured: efficiency.finalAnswerCases,
            total: efficiency.totalCases,
          })}
        </Typography>
      )}
      {partial && (
        <Typography variant="bodySmall" color="text.secondary" data-testid="run-efficiency-partial">
          {t('features.agentEvaluation.insights.partial', 'Latency was recorded for {{measured}} of {{total}} case(s).', {
            measured: efficiency.measuredCases,
            total: efficiency.totalCases,
          })}
        </Typography>
      )}
    </Box>
  );
}
