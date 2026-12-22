/**
 * The sheets of a run's Excel file (issue 4144).
 *
 * ONLY WHAT THE SCREEN SHOWS. The results come from the same read as the
 * scorecard, so the server's masking and output settings already apply, and a
 * row holds what the scorecard shows for it. The agent's steps, with their
 * arguments and outputs, are not in the file. The usage sheets are made only
 * from an analytics answer the caller was allowed to read.
 *
 * ABSENCE IS NOT ZERO. A figure nobody recorded is an empty cell, and a cost
 * that is not settled is its state in words, never 0.
 */
import type {
  AnalyticsEvaluationRun,
  AnalyticsEvaluationSettlement,
  AnalyticsUsageFigures,
  EvalRunResult,
  EvalScorecard,
} from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import type { Sheet, SheetCell } from '@/shared/lib/xlsx';

import { eventLabel, modelLabel, userLabel } from './analyticsLabels';
import { formatBilled } from './insightsFormat';
import { summaryCounts, verdictText } from './runSummary';
import type { RunLabels } from './runLabels';
import { resultReason, summarizeDimensions, targetVerdict } from './scorecardSummary';
import { costOf } from './settledCost';
import { estimateOf, isLogged } from './usageRow';

type Row = readonly SheetCell[];

export interface WorkbookSource {
  readonly scorecard: EvalScorecard;
  readonly labels: RunLabels;
  /** Absent when the caller may not read the usage, or there is none. */
  readonly analytics: AnalyticsEvaluationRun | undefined;
  /** Why the usage sheets are missing, in words. */
  readonly usageNote: string | undefined;
}

function costCell(settlement: AnalyticsEvaluationSettlement | undefined, figures: AnalyticsUsageFigures): SheetCell {
  const cost = costOf(settlement, figures);
  return cost.usd ?? formatBilled(cost);
}

function estimateCell(figures: AnalyticsUsageFigures, value: number | undefined): SheetCell {
  return estimateOf(figures, value) ?? t('features.agentEvaluation.insights.costUnknown', 'Unknown');
}

function summarySheet({ scorecard, labels, analytics, usageNote }: WorkbookSource): Sheet {
  const { run } = scorecard;
  const verdict = verdictText(run);
  const rows: Row[] = [
    [t('features.agentEvaluation.export.run', 'Run'), labels.date],
    ...(labels.suite === undefined ? [] : [[t('features.agentEvaluation.export.suite', 'Suite'), labels.suite]]),
    [t('features.agentEvaluation.export.dataset', 'Dataset'), labels.dataset],
    [t('features.agentEvaluation.export.version', 'Version'), labels.version],
    [t('features.agentEvaluation.export.status', 'Status'), run.status],
    [t('features.agentEvaluation.export.score', 'Overall score (0 to 100)'), scorecard.headline_score ?? undefined],
  ];
  if (verdict !== undefined && run.summary !== undefined) {
    rows.push([t('features.agentEvaluation.export.verdict', 'Verdict'), verdict.label]);
    rows.push([t('features.agentEvaluation.export.reason', 'Reason'), verdict.reasons.join(' · ')]);
    for (const count of summaryCounts(run.summary)) rows.push([count.label, count.value]);
  }
  if (analytics?.totals !== undefined) {
    rows.push([t('features.agentEvaluation.export.billed', 'Billed cost (USD)'), costCell(analytics.settlement, analytics.totals)]);
    rows.push([t('features.agentEvaluation.export.estimated', 'Estimated cost (USD)'), estimateCell(analytics.totals, analytics.totals.total_cost)]);
  }
  if (usageNote !== undefined) rows.push([t('features.agentEvaluation.export.usage', 'Usage'), usageNote]);
  return { name: t('features.agentEvaluation.export.sheetSummary', 'Summary'), rows };
}

function metText(result: EvalRunResult): string | undefined {
  const verdict = targetVerdict(result);
  if (verdict === undefined) return undefined;
  return verdict === 'met'
    ? t('features.agentEvaluation.scorecard.targetMet', 'Met')
    : t('features.agentEvaluation.scorecard.targetMissed', 'Missed');
}

function resultsSheet({ scorecard }: WorkbookSource): Sheet {
  const dimensions = new Map(summarizeDimensions(scorecard.run, []).map((row) => [row.id, row]));
  const input = (result: EvalRunResult): string | undefined => {
    const value: unknown = result.evidence?.['input'];
    return typeof value === 'string' ? value : undefined;
  };
  return {
    name: t('features.agentEvaluation.export.sheetResults', 'Results'),
    rows: [
      [
        t('features.agentEvaluation.export.case', 'Case'),
        t('features.agentEvaluation.export.input', 'Input'),
        t('features.agentEvaluation.export.dimension', 'Dimension'),
        t('features.agentEvaluation.export.status', 'Status'),
        t('features.agentEvaluation.export.resultScore', 'Score (0 to 100)'),
        t('features.agentEvaluation.export.target', 'Target'),
        t('features.agentEvaluation.export.targetMet', 'Against the target'),
        t('features.agentEvaluation.export.reason', 'Reason'),
      ],
      ...scorecard.results.map((result) => {
        const dimension = dimensions.get(result.dimension_id);
        return [
          result.dataset_case_id,
          input(result),
          dimension?.name ?? result.dimension_id,
          result.status,
          result.status === 'ok' ? (result.normalized_score ?? undefined) : undefined,
          dimension?.target,
          metText(result),
          resultReason(result),
        ];
      }),
    ],
  };
}

function usageRows(
  first: string,
  rows: readonly (AnalyticsUsageFigures & { readonly label: string; readonly settlement?: AnalyticsEvaluationSettlement | undefined })[],
): readonly Row[] {
  return [
    [
      first,
      t('features.agentEvaluation.export.calls', 'Calls'),
      t('features.agentEvaluation.export.billed', 'Billed cost (USD)'),
      t('features.agentEvaluation.export.estimated', 'Estimated cost (USD)'),
      t('features.agentEvaluation.export.totalTokens', 'Total tokens'),
      t('features.agentEvaluation.export.inputTokens', 'Input tokens'),
      t('features.agentEvaluation.export.outputTokens', 'Output tokens'),
      t('features.agentEvaluation.export.cacheRead', 'Cache read tokens'),
      t('features.agentEvaluation.export.cacheWrite', 'Cache write tokens'),
    ],
    ...rows.map((row) => {
      // Only the ledger names this row: its other figures are not recorded.
      if (!isLogged(row)) return [row.label, undefined, costCell(row.settlement, row)];
      return [
        row.label,
        row.llm_calls,
        costCell(row.settlement, row),
        estimateCell(row, row.total_cost),
        row.total_tokens,
        row.prompt_tokens,
        row.completion_tokens,
        row.cache_read_tokens,
        row.cache_write_tokens,
      ];
    }),
  ];
}

function usageSheets(analytics: AnalyticsEvaluationRun): readonly Sheet[] {
  const sheets: Sheet[] = [];
  if (analytics.by_user !== undefined) {
    sheets.push({
      name: t('features.agentEvaluation.export.sheetUsers', 'Usage by user'),
      rows: usageRows(
        t('features.agentEvaluation.analytics.colUser', 'User'),
        analytics.by_user.map((row) => ({ ...row, label: userLabel(row) })),
      ),
    });
  }
  if (analytics.by_model !== undefined) {
    sheets.push({
      name: t('features.agentEvaluation.export.sheetModels', 'Usage by model'),
      rows: usageRows(
        t('features.agentEvaluation.analytics.colModel', 'Model'),
        analytics.by_model.map((row) => ({ ...row, label: modelLabel(row) })),
      ),
    });
  }
  if (analytics.tools !== undefined) {
    sheets.push({
      name: t('features.agentEvaluation.export.sheetTools', 'Tools'),
      rows: [
        [
          t('features.agentEvaluation.analytics.colTool', 'Tool'),
          t('features.agentEvaluation.analytics.colToolkit', 'Toolkit'),
          t('features.agentEvaluation.export.calls', 'Calls'),
          t('features.agentEvaluation.analytics.colUsers', 'Users'),
          t('features.agentEvaluation.export.avgLatency', 'Avg latency (ms)'),
          t('features.agentEvaluation.verdict.countErrors', 'Errors'),
        ],
        ...analytics.tools.map((row) => [row.tool_name, row.toolkit_name, row.calls, row.users, row.avg_duration_ms, row.errors]),
      ],
    });
  }
  if (analytics.health !== undefined) {
    sheets.push({
      name: t('features.agentEvaluation.export.sheetHealth', 'Health'),
      rows: [
        [
          t('features.agentEvaluation.analytics.colEvent', 'Event type'),
          t('features.agentEvaluation.insights.total', 'Total'),
          t('features.agentEvaluation.verdict.countErrors', 'Errors'),
          t('features.agentEvaluation.export.errorRate', 'Error rate (%)'),
          t('features.agentEvaluation.export.avgLatency', 'Avg latency (ms)'),
        ],
        ...analytics.health.map((row) => [eventLabel(row.event_type), row.total, row.errors, row.error_rate, row.avg_duration_ms]),
      ],
    });
  }
  return sheets;
}

export function runWorkbook(source: WorkbookSource): readonly Sheet[] {
  return [summarySheet(source), resultsSheet(source), ...(source.analytics === undefined ? [] : usageSheets(source.analytics))];
}

/** The characters of a workbook, for the size limit of an export. */
export function workbookSize(sheets: readonly Sheet[]): number {
  let size = 0;
  for (const sheet of sheets) for (const row of sheet.rows) for (const cell of row) size += cell === undefined ? 0 : String(cell).length;
  return size;
}
