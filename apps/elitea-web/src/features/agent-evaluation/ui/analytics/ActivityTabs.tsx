/**
 * The Tools and the Health tab of a run, from the records the server already
 * keeps: the steps of the case runs, and the gateway's log for the model calls.
 *
 * NO RECORD IS NOT "NONE". A case run without recorded steps is named, so an
 * empty table is not read as a run that used no tools.
 */
import type { ReactNode } from 'react';

import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { AnalyticsEvaluationEvent, AnalyticsEvaluationRun, AnalyticsEvaluationTool } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import type { GridTableColumn } from '@/shared/ui/grid-table';

import { eventLabel } from '../../lib/analyticsLabels';
import { formatCount, formatMs } from '../../lib/insightsFormat';
import { FigureTable } from './FigureTable';

const noteSx: SxProps<Theme> = { color: 'role.text' };

/** What the recorded steps do not cover; `undefined` when they cover every case run. */
function coverageNote(analytics: AnalyticsEvaluationRun, isAgentRun: boolean): string | undefined {
  if (!isAgentRun) {
    return t('features.agentEvaluation.analytics.noAgentRun', 'This run answered each case with one model turn, so it used no tools.');
  }
  const coverage = analytics.step_coverage;
  if (coverage === undefined || coverage.recorded_runs === 0) {
    return t('features.agentEvaluation.analytics.noSteps', 'The steps of this run are not recorded, so its tool calls are unknown.');
  }
  if (coverage.recorded_runs >= coverage.case_runs) return undefined;
  return t('features.agentEvaluation.analytics.partialSteps', 'Steps are recorded for {{recorded}} of {{total}} case run(s). The other tool calls are unknown.', {
    recorded: coverage.recorded_runs,
    total: coverage.case_runs,
  });
}

function CoverageNote({ analytics, isAgentRun }: ActivityTabProps): ReactNode {
  const note = coverageNote(analytics, isAgentRun);
  if (note === undefined) return null;
  return (
    <Typography variant="bodySmall" sx={noteSx} data-testid="run-analytics-coverage">
      {note}
    </Typography>
  );
}

interface ActivityTabProps {
  readonly analytics: AnalyticsEvaluationRun;
  /** The run executed its cases as agent runs, so it could use tools. */
  readonly isAgentRun: boolean;
}

const toolColumns = (): readonly GridTableColumn<AnalyticsEvaluationTool>[] => [
  { field: 'tool_name', label: t('features.agentEvaluation.analytics.colTool', 'Tool'), width: '2fr' },
  { field: 'toolkit_name', label: t('features.agentEvaluation.analytics.colToolkit', 'Toolkit'), width: '1.5fr' },
  { field: 'calls', label: t('features.agentEvaluation.export.calls', 'Calls'), align: 'right', render: (row) => formatCount(row.calls) },
  { field: 'users', label: t('features.agentEvaluation.analytics.colUsers', 'Users'), align: 'right', render: (row) => formatCount(row.users) },
  { field: 'latency', label: t('features.agentEvaluation.analytics.colLatency', 'Avg latency'), align: 'right', render: (row) => formatMs(row.avg_duration_ms) },
  { field: 'errors', label: t('features.agentEvaluation.verdict.countErrors', 'Errors'), align: 'right', render: (row) => formatCount(row.errors) },
];

export function ToolsTab({ analytics, isAgentRun }: ActivityTabProps): ReactNode {
  return (
    <>
      <CoverageNote analytics={analytics} isAgentRun={isAgentRun} />
      <FigureTable
        title={t('features.agentEvaluation.analytics.tabTools', 'Tools')}
        columns={toolColumns()}
        rows={analytics.tools ?? []}
        rowKey={(row) => `${row.toolkit_id ?? ''}/${row.tool_name}`}
        emptyMessage={t('features.agentEvaluation.analytics.noTools', 'No tool call is recorded for this run.')}
        testId="run-analytics-tools"
      />
    </>
  );
}

const eventColumns = (): readonly GridTableColumn<AnalyticsEvaluationEvent>[] => [
  { field: 'event_type', label: t('features.agentEvaluation.analytics.colEvent', 'Event type'), width: '2fr', render: (row) => eventLabel(row.event_type) },
  { field: 'total', label: t('features.agentEvaluation.insights.total', 'Total'), align: 'right', render: (row) => formatCount(row.total) },
  { field: 'errors', label: t('features.agentEvaluation.verdict.countErrors', 'Errors'), align: 'right', render: (row) => formatCount(row.errors) },
  { field: 'error_rate', label: t('features.agentEvaluation.analytics.colErrorRate', 'Error rate'), align: 'right', render: (row) => `${formatCount(row.error_rate)}%` },
  { field: 'latency', label: t('features.agentEvaluation.analytics.colLatency', 'Avg latency'), align: 'right', render: (row) => formatMs(row.avg_duration_ms) },
];

export function HealthTab({ analytics, isAgentRun }: ActivityTabProps): ReactNode {
  return (
    <>
      <CoverageNote analytics={analytics} isAgentRun={isAgentRun} />
      <FigureTable
        title={t('features.agentEvaluation.analytics.tabHealth', 'Health')}
        columns={eventColumns()}
        rows={analytics.health ?? []}
        rowKey={(row) => row.event_type}
        emptyMessage={t('features.agentEvaluation.analytics.noEvents', 'No event is recorded for this run.')}
        testId="run-analytics-health"
      />
    </>
  );
}
