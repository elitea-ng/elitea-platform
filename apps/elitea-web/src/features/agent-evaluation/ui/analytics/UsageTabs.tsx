/**
 * The Costs and the Tokens tab of a run: the figures of the whole run, then the
 * same figures by user and by model. Each table holds every call of the run, so
 * it adds up to the cards.
 *
 * COST. The total is the billed cost, in its state (`settledCost.ts`): settled
 * with an amount, settling, or unknown with a reason. The usage ledger bills a
 * call as one amount, so there is no billed input or output: those two are the
 * catalogue estimate, and read "Unknown" when a call has no price. No record
 * holds the cost of the cached tokens, so there is no figure for it.
 */
import type { ReactNode } from 'react';

import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { AnalyticsEvaluationRun, AnalyticsRunModel, AnalyticsRunUser, AnalyticsUsageFigures } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import type { GridTableColumn } from '@/shared/ui/grid-table';

import { modelLabel, userLabel } from '../../lib/analyticsLabels';
import { formatBilled, formatCost, formatCostShort, formatCount } from '../../lib/insightsFormat';
import { costOf } from '../../lib/settledCost';
import { estimateOf, isLogged } from '../../lib/usageRow';
import { FigureCards, type FigureCard } from './FigureCards';
import { FigureTable } from './FigureTable';

const noteSx: SxProps<Theme> = { color: 'role.textMuted' };

type UsageRow = AnalyticsRunUser | AnalyticsRunModel;

const labels = {
  total: () => t('features.agentEvaluation.insights.total', 'Total'),
  input: () => t('features.agentEvaluation.analytics.input', 'Input'),
  output: () => t('features.agentEvaluation.analytics.output', 'Output'),
  cacheRead: () => t('features.agentEvaluation.analytics.cacheRead', 'Cache read'),
  cacheWrite: () => t('features.agentEvaluation.analytics.cacheWrite', 'Cache write'),
  calls: () => t('features.agentEvaluation.export.calls', 'Calls'),
  inputEstimate: () => t('features.agentEvaluation.analytics.inputEstimate', 'Input (estimate)'),
  outputEstimate: () => t('features.agentEvaluation.analytics.outputEstimate', 'Output (estimate)'),
  totalEstimate: () => t('features.agentEvaluation.analytics.totalEstimate', 'Total (estimate)'),
};

function estimate(figures: AnalyticsUsageFigures, value: number | undefined): string {
  const usd = estimateOf(figures, value);
  return usd === undefined ? t('features.agentEvaluation.insights.costUnknown', 'Unknown') : formatCost(usd);
}

/** A row that only the ledger names has a billed cost and no other figure. */
const rowEstimate = (row: UsageRow, value: number | undefined): string => (isLogged(row) ? estimate(row, value) : formatCount(undefined));
const rowCount = (row: UsageRow, value: number | undefined): string => formatCount(isLogged(row) ? value : undefined);

const costColumns = <Row extends UsageRow>(): readonly GridTableColumn<Row>[] => [
  { field: 'calls', label: labels.calls(), align: 'right', render: (row) => rowCount(row, row.llm_calls) },
  { field: 'total', label: labels.total(), align: 'right', render: (row) => formatCostShort(costOf(row.settlement, row)) },
  { field: 'total-estimate', label: labels.totalEstimate(), align: 'right', render: (row) => rowEstimate(row, row.total_cost) },
  { field: 'input', label: labels.inputEstimate(), align: 'right', render: (row) => rowEstimate(row, row.input_cost) },
  { field: 'output', label: labels.outputEstimate(), align: 'right', render: (row) => rowEstimate(row, row.output_cost) },
];

const tokenColumns = <Row extends UsageRow>(): readonly GridTableColumn<Row>[] => [
  { field: 'calls', label: labels.calls(), align: 'right', render: (row) => rowCount(row, row.llm_calls) },
  { field: 'total', label: labels.total(), align: 'right', render: (row) => rowCount(row, row.total_tokens) },
  { field: 'input', label: labels.input(), align: 'right', render: (row) => rowCount(row, row.prompt_tokens) },
  { field: 'output', label: labels.output(), align: 'right', render: (row) => rowCount(row, row.completion_tokens) },
  { field: 'cache-read', label: labels.cacheRead(), align: 'right', render: (row) => rowCount(row, row.cache_read_tokens) },
  { field: 'cache-write', label: labels.cacheWrite(), align: 'right', render: (row) => rowCount(row, row.cache_write_tokens) },
];

interface UsageTablesProps {
  readonly analytics: AnalyticsEvaluationRun;
  readonly columns: <Row extends UsageRow>() => readonly GridTableColumn<Row>[];
}

function UsageTables({ analytics, columns }: UsageTablesProps): ReactNode {
  const empty = t('features.agentEvaluation.analytics.noCalls', 'No model call was recorded for this run.');
  return (
    <>
      <FigureTable<AnalyticsRunUser>
        title={t('features.agentEvaluation.analytics.byUser', 'By user')}
        columns={[{ field: 'user', label: t('features.agentEvaluation.analytics.colUser', 'User'), width: '2fr', render: userLabel }, ...columns<AnalyticsRunUser>()]}
        rows={analytics.by_user ?? []}
        rowKey={(row) => (row.user_id === '' ? 'none' : row.user_id)}
        emptyMessage={empty}
        testId="run-analytics-users"
      />
      <FigureTable<AnalyticsRunModel>
        title={t('features.agentEvaluation.analytics.byModel', 'By model')}
        columns={[{ field: 'model', label: t('features.agentEvaluation.analytics.colModel', 'Model'), width: '2fr', render: modelLabel }, ...columns<AnalyticsRunModel>()]}
        rows={analytics.by_model ?? []}
        rowKey={(row) => `${row.provider}/${row.model}`}
        emptyMessage={empty}
        testId="run-analytics-models"
      />
    </>
  );
}

interface UsageTabProps {
  readonly analytics: AnalyticsEvaluationRun;
  readonly totals: AnalyticsUsageFigures;
}

export function CostsTab({ analytics, totals }: UsageTabProps): ReactNode {
  const cards: readonly FigureCard[] = [
    { key: 'total', label: labels.total(), value: formatBilled(costOf(analytics.settlement, totals)) },
    { key: 'total-estimate', label: labels.totalEstimate(), value: estimate(totals, totals.total_cost) },
    { key: 'input', label: labels.inputEstimate(), value: estimate(totals, totals.input_cost) },
    { key: 'output', label: labels.outputEstimate(), value: estimate(totals, totals.output_cost) },
  ];
  return (
    <>
      <FigureCards cards={cards} testId="run-analytics-costs" />
      <Typography variant="bodySmall" sx={noteSx}>
        {t(
          'features.agentEvaluation.analytics.costNote',
          'The total is the billed cost from the usage ledger. The input and output costs are estimates at the catalogue rate. Cached tokens are part of the input, and their cost is not recorded apart.',
        )}
      </Typography>
      <UsageTables analytics={analytics} columns={costColumns} />
    </>
  );
}

export function TokensTab({ analytics, totals }: UsageTabProps): ReactNode {
  const cards: readonly FigureCard[] = [
    { key: 'total', label: labels.total(), value: formatCount(totals.total_tokens) },
    { key: 'input', label: labels.input(), value: formatCount(totals.prompt_tokens) },
    { key: 'output', label: labels.output(), value: formatCount(totals.completion_tokens) },
    { key: 'cache-read', label: labels.cacheRead(), value: formatCount(totals.cache_read_tokens) },
    { key: 'cache-write', label: labels.cacheWrite(), value: formatCount(totals.cache_write_tokens) },
  ];
  return (
    <>
      <FigureCards cards={cards} testId="run-analytics-tokens" />
      <Typography variant="bodySmall" sx={noteSx}>
        {t('features.agentEvaluation.analytics.tokenNote', 'Cache read and cache write tokens are part of the input tokens.')}
      </Typography>
      <UsageTables analytics={analytics} columns={tokenColumns} />
    </>
  );
}
