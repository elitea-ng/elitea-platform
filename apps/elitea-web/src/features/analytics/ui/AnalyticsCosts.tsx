import { memo, useMemo } from 'react';
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import CircularProgress from '@mui/material/CircularProgress';
import { useTheme } from '@mui/material/styles';
import { Bar, BarChart, ResponsiveContainer, Tooltip as RechartsTooltip, XAxis, YAxis } from 'recharts';

import { t } from '@/shared/i18n';

import { useProjectCostsQuery } from '../api/useAnalytics';
import { agentRow, costShareTotal, modelRow, toolRow, userRow } from '../lib/estimate';
import { fmtNum, fmtUsd } from '../lib/format';
import { ChartTooltip } from './components/ChartTooltip';
import { AnalyticsLoadError } from './components/DetailStatus';
import { EstimateCard, EstimateNotice, EstimateTiles, EstimateUnavailable } from './components/EstimateShell';
import type { EstimateTile } from './components/EstimateShell';
import { CostTable, ToolOperationTable } from './components/EstimateTables';
import type { EstimateRow, ToolOperationRow } from './components/EstimateTables';

/**
 * The Costs tab.
 *
 * ── AN ESTIMATE, AND IT SAYS SO ──
 *
 * The model figures here are tokens from `gateway.llm_request_logs` multiplied
 * by the price catalogue in `gateway.gateway_models`. The tool fees (web
 * search, page reads, browser time) are not estimated: they are what the tool
 * provider billed, and they are part of the total, of the daily trend and of
 * the user and agent tables. It is NOT what the billing path
 * accounted: that figure is `kpis.total_cost`, from the budget accumulators,
 * and it is what the Overview COST tile shows. The two can differ, and the
 * notice at the top of this tab is what keeps a reader from treating this one
 * as an invoice.
 *
 * ── WHEN IT CANNOT ANSWER ──
 *
 * Two states, and they are different. No `estimate` block means this database
 * has no request log. `cost_dimension_available: false` means the log is there
 * and the price catalogue prices nothing that was called in the window — an
 * operator fixes that on the LLM Proxy screen, so the message points there
 * rather than at the deployment.
 *
 * A model the catalogue does not carry keeps its token counts in the tables and
 * shows "not priced" in its money cells. Pricing it at zero would make an
 * under-priced deployment look cheap, which is the failure this whole screen is
 * arranged to avoid.
 */
export interface AnalyticsCostsProps {
  readonly projectId: string | undefined;
  readonly dateFrom: string;
  readonly dateTo: string;
}

function AnalyticsCostsImpl({ projectId, dateFrom, dateTo }: AnalyticsCostsProps): ReactNode {
  const theme = useTheme();
  const { data, isFetching, isError, error } = useProjectCostsQuery(projectId, { dateFrom, dateTo }, true);
  const estimate = data?.estimate;

  const tiles: readonly EstimateTile[] = useMemo(() => {
    if (estimate === undefined || !estimate.cost_dimension_available) return [];
    const caption = t('analytics.costs.tileCaption', 'estimated USD cost');
    return [
      {
        key: 'total',
        label: t('analytics.costs.totalLabel', 'TOTAL COST'),
        value: fmtUsd(estimate.totals.total_cost),
        caption,
      },
      {
        key: 'input',
        label: t('analytics.costs.inputLabel', 'INPUT TOKEN COST'),
        value: fmtUsd(estimate.totals.input_cost),
        caption,
      },
      {
        key: 'output',
        label: t('analytics.costs.outputLabel', 'OUTPUT TOKEN COST'),
        value: fmtUsd(estimate.totals.output_cost),
        caption,
      },
      ...toolFeeTiles(estimate),
      {
        key: 'priced',
        label: t('analytics.costs.pricedLabel', 'PRICED CALLS'),
        value: `${fmtNum(estimate.priced_calls)} / ${fmtNum(estimate.totals.calls)}`,
        caption: t('analytics.costs.pricedCaption', 'calls the catalogue prices'),
      },
    ];
  }, [estimate]);

  const modelRows = useMemo(() => (estimate?.by_model ?? []).map(modelRow), [estimate]);
  const userRows = useMemo(() => (estimate?.by_user ?? []).map(userRow), [estimate]);
  const agentRows = useMemo(() => (estimate?.by_agent ?? []).map(agentRow), [estimate]);
  const toolRows = useMemo(() => (estimate?.by_tool ?? []).map(toolRow), [estimate]);
  const toolOperationRows = useMemo(() => (estimate?.by_tool_operation ?? []).map(toolOperationRow), [estimate]);

  if (isFetching) {
    return (
      <Box sx={{ display: 'flex', justifyContent: 'center', padding: theme.spacing(8) }}>
        <CircularProgress size={32} />
      </Box>
    );
  }
  if (isError) {
    return <AnalyticsLoadError error={error} />;
  }
  if (estimate === undefined) {
    return (
      <EstimateUnavailable
        detail={t(
          'analytics.costs.noSource',
          'This deployment carries no gateway request log, which is what a cost estimate is computed from.',
        )}
      />
    );
  }
  if (!estimate.cost_dimension_available) {
    return (
      <EstimateUnavailable
        detail={t(
          'analytics.costs.noPrice',
          'No model called in this window has a price in the model catalogue. Set a price on the LLM Proxy screen to see estimated cost here.',
        )}
      />
    );
  }

  const axisStroke = theme.vars.palette.role.textMuted;
  const axisTickStyle = { fill: axisStroke, fontSize: theme.typography.labelSmall.fontSize };
  const shareTotal = costShareTotal(estimate);

  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: theme.spacing(2) }}>
      <EstimateNotice>
        {t(
          'analytics.costs.estimateNotice',
          'Costs are estimated from the local model-price table. The accounted figure is on the Overview tab; actual provider invoices may differ.',
        )}
      </EstimateNotice>
      <EstimateTiles tiles={tiles} />
      <ToolFeesNotice estimate={estimate} />
      {estimate.unpriced_calls > 0 && (
        <EstimateNotice>
          {t(
            'analytics.costs.unpricedNotice',
            // Phrased so the count is not the subject of a verb. The i18n shim
            // has no plural rule, so "{{count}} calls" prints "1 calls".
            'Calls that used a model the catalogue does not price: {{count}}. Their tokens are counted and their cost is not.',
            { count: estimate.unpriced_calls },
          )}
        </EstimateNotice>
      )}
      {estimate.daily.length > 0 && (
        <EstimateCard
          title={t('analytics.costs.chartTitle', 'Daily Cost Trend')}
          subtitle={t('analytics.costs.chartSubtitle', 'Estimated cost per day')}
        >
          <Box sx={{ width: '100%', overflow: 'hidden', flex: 1, minHeight: 200 }}>
            <ResponsiveContainer width="100%" height={240}>
              <BarChart data={[...estimate.daily]}>
                <XAxis
                  dataKey="date"
                  tick={axisTickStyle}
                  tickFormatter={(value: string) => value.slice(5)}
                  axisLine={{ stroke: axisStroke }}
                  tickLine={{ stroke: axisStroke }}
                />
                <YAxis
                  tick={axisTickStyle}
                  tickFormatter={(value: number) => fmtUsd(value)}
                  axisLine={{ stroke: axisStroke }}
                  tickLine={{ stroke: axisStroke }}
                  width={90}
                />
                <RechartsTooltip content={<ChartTooltip />} />
                <Bar
                  dataKey="total_cost"
                  name={t('analytics.costs.seriesTotal', 'Estimated cost')}
                  fill={theme.vars.palette.status.draft}
                />
              </BarChart>
            </ResponsiveContainer>
          </Box>
        </EstimateCard>
      )}
      <CostTable
        title={t('analytics.costs.byUserTitle', 'Cost by User')}
        subtitle={
          estimate.by_user_truncated
            ? t('analytics.costs.byUserTruncated', 'The busiest callers; the list was capped')
            : t('analytics.costs.byUserSubtitle', 'Every caller in the window')
        }
        entityColumn={t('analytics.costs.columnUser', 'User')}
        rows={userRows}
        shareTotal={shareTotal}
        emptyMessage={t('analytics.costs.byUserEmpty', 'No call in this window resolved to a user.')}
      />
      <CostTable
        title={t('analytics.costs.byModelTitle', 'Cost by Model')}
        subtitle={
          estimate.by_model_truncated
            ? t('analytics.costs.byModelTruncated', 'The busiest models; the list was capped')
            : t('analytics.costs.byModelSubtitle', 'Every model in the window')
        }
        entityColumn={t('analytics.costs.columnModel', 'Model')}
        rows={modelRows}
        shareTotal={shareTotal}
        emptyMessage={t('analytics.costs.byModelEmpty', 'No model was called in this window.')}
      />
      {toolOperationRows.length > 0 && (
        <ToolOperationTable
          title={t('analytics.costs.byToolOperationTitle', 'Tool Fees by Provider and Operation')}
          subtitle={t(
            'analytics.costs.byToolOperationSubtitle',
            'Web searches, page reads and browser time, as billed',
          )}
          rows={toolOperationRows}
        />
      )}
      <AgentAndToolCostTables
        estimate={estimate}
        agentRows={agentRows}
        toolRows={toolRows}
        shareTotal={shareTotal}
      />
    </Box>
  );
}

export const AnalyticsCosts = memo(AnalyticsCostsImpl);

type CostsEstimate = NonNullable<NonNullable<ReturnType<typeof useProjectCostsQuery>['data']>['estimate']>;

/** What the tool fees are and are not, shown once the window has any. */
function ToolFeesNotice({ estimate }: { readonly estimate: CostsEstimate }): ReactNode {
  if (toolFeeTiles(estimate).length === 0) return null;
  return (
    <EstimateNotice>
      {t(
        'analytics.costs.toolFeesNotice',
        'Tool fees are added to the total as the tool providers billed them. Crawl and map are billed as page reads. A refused call costs nothing, and a search that is retried can be charged twice.',
      )}
    </EstimateNotice>
  );
}

/** The tool fees tile, when the window has any tool operation. */
function toolFeeTiles(estimate: CostsEstimate): readonly EstimateTile[] {
  if (estimate.totals.tool_calls === undefined || estimate.totals.tool_calls === 0) return [];
  return [
    {
      key: 'tools',
      label: t('analytics.costs.toolFeesLabel', 'TOOL FEES'),
      value: fmtUsd(estimate.totals.tool_cost),
      caption: t('analytics.costs.toolFeesCaption', 'billed by tool providers'),
    },
  ];
}

function toolOperationRow(row: NonNullable<CostsEstimate['by_tool_operation']>[number]): ToolOperationRow {
  return {
    key: `${row.provider}/${row.operation}/${row.unit}`,
    provider: row.provider,
    operation: row.operation,
    unit: row.unit,
    operations: row.operations,
    units: row.units,
    cost: row.cost,
  };
}

interface AgentAndToolCostTablesProps {
  readonly estimate: NonNullable<ReturnType<typeof useProjectCostsQuery>['data']>['estimate'];
  readonly agentRows: readonly EstimateRow[];
  readonly toolRows: readonly EstimateRow[];
  readonly shareTotal: number;
}

/**
 * The agent and tool cost tables (issue #875), split out of AnalyticsCostsImpl
 * to keep that function under the complexity budget.
 *
 * Each table is ABSENT when its dimension is unavailable — the same contract
 * the Agents/Tools tabs' own `*_dimension_available` flags hold — never
 * rendered as an empty table, which would read as "no agent/tool ran" for a
 * window this deployment cannot correlate at all.
 */
function AgentAndToolCostTables({
  estimate,
  agentRows,
  toolRows,
  shareTotal,
}: AgentAndToolCostTablesProps): ReactNode {
  if (estimate === undefined) return null;
  return (
    <>
      {estimate.agent_dimension_available && (
        <CostTable
          title={t('analytics.costs.byAgentTitle', 'Cost by Agent')}
          subtitle={
            estimate.by_agent_truncated
              ? t('analytics.costs.byAgentTruncated', 'The busiest agents; the list was capped')
              : t('analytics.costs.byAgentSubtitle', 'Every agent run correlated to a call in the window')
          }
          entityColumn={t('analytics.costs.columnAgent', 'Agent')}
          rows={agentRows}
          shareTotal={shareTotal}
          emptyMessage={t('analytics.costs.byAgentEmpty', 'No agent run correlated to a call in this window.')}
        />
      )}
      {estimate.tool_dimension_available && (
        <CostTable
          title={t('analytics.costs.byToolTitle', 'Cost by Tool')}
          subtitle={
            estimate.by_tool_truncated
              ? t('analytics.costs.byToolTruncated', 'The busiest tools; the list was capped')
              : t(
                  'analytics.costs.byToolSubtitle',
                  "Each execution's LLM spend attributed to every tool it called",
                )
          }
          entityColumn={t('analytics.costs.columnTool', 'Tool')}
          rows={toolRows}
          shareTotal={shareTotal}
          emptyMessage={t('analytics.costs.byToolEmpty', 'No tool call correlated to a call in this window.')}
        />
      )}
    </>
  );
}
