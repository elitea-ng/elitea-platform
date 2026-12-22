/**
 * A run's insights (issue 2011, step A): consumption, efficiency and the
 * comparison with the previous run on the same dataset.
 *
 * A run of one model call per case (`predict_blocking`) has no trajectory or
 * tool metric to show. A run that executed its cases as agent runs
 * (`runtime_plane`, step B) adds the Trajectory card and the tool metrics of the
 * Efficiency card, both read from the per-step run evidence stored with each
 * case.
 */
import { useMemo, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { EliteaApiError } from '@/shared/api/generated/mutator';
import type { EvalScorecard } from '@/shared/api/generated/model';

import { compareRuns } from '../lib/runComparison';
import { limitRows } from '../lib/runLimits';
import { caseTurns, summarizeEfficiency } from '../lib/runInsights';
import { summarizeTrajectory } from '../lib/trajectory';
import { isRunTerminal } from '../model/useEvalRuns';
import { usePreviousRun, useRunAnalytics } from '../model/useRunInsights';
import { ComparisonCard } from './RunComparisonCard';
import { RunCaseUsageCard } from './RunCaseUsageCard';
import { ConsumptionCard, EfficiencyStrip } from './RunInsightCards';
import { RunLimitsCard } from './RunLimitsCard';
import { TrajectoryCard } from './TrajectoryCard';

const rootSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: '0.75rem' };

function gapOf(error: unknown): 'forbidden' | 'unavailable' | undefined {
  if (!(error instanceof EliteaApiError) || error.failure.kind !== 'http') return undefined;
  if (error.failure.status === 403) return 'forbidden';
  return error.failure.status === 501 || error.failure.status === 404 ? 'unavailable' : undefined;
}

export interface RunInsightsProps {
  readonly projectId: string | undefined;
  readonly scorecard: EvalScorecard;
  /** Dimension names by id, from the run's frozen snapshot. */
  readonly dimensionNames: ReadonlyMap<string, string>;
}

export function RunInsights({ projectId, scorecard, dimensionNames }: RunInsightsProps): ReactNode {
  const run = scorecard.run;
  // A run still in flight has partial figures: they are shown once it stops.
  const settled = isRunTerminal(run.status);
  const analyticsQuery = useRunAnalytics(projectId, run.id, settled);
  const { previous, scorecard: previousScorecard, loading } = usePreviousRun(projectId, run, settled);
  const previousAnalytics = useRunAnalytics(projectId, previous?.id, settled && previous !== undefined);

  const efficiency = useMemo(
    () => summarizeEfficiency(caseTurns(scorecard.results), analyticsQuery.data),
    [scorecard.results, analyticsQuery.data],
  );
  // Why the run did not get the execution mode its saved limits asked for.
  const executionNote = run.snapshot?.execution_note === '' ? undefined : run.snapshot?.execution_note;
  const isAgentRun = run.execution_mode === 'runtime_plane';
  const trajectory = useMemo(
    () => (isAgentRun ? summarizeTrajectory(scorecard.results) : undefined),
    [isAgentRun, scorecard.results],
  );
  const comparison = useMemo(() => {
    if (previous === undefined || previousScorecard.data === undefined) return undefined;
    return compareRuns(
      { run, results: scorecard.results, analytics: analyticsQuery.data },
      { run: previous, results: previousScorecard.data.results, analytics: previousAnalytics.data },
    );
  }, [run, scorecard.results, analyticsQuery.data, previous, previousScorecard.data, previousAnalytics.data]);
  const limits = useMemo(
    () => limitRows(run, analyticsQuery.data, efficiency.totalCases),
    [run, analyticsQuery.data, efficiency.totalCases],
  );

  if (!settled) return null;
  return (
    <Box sx={rootSx} data-testid="run-insights">
      {executionNote !== undefined && (
        <Typography variant="bodySmall" color="text.secondary" data-testid="run-execution-note">
          {executionNote}
        </Typography>
      )}
      <ConsumptionCard analytics={analyticsQuery.data} gap={gapOf(analyticsQuery.error)} />
      <RunCaseUsageCard analytics={analyticsQuery.data} results={scorecard.results} />
      <RunLimitsCard rows={limits} />
      <EfficiencyStrip efficiency={efficiency} trajectory={trajectory} />
      {isAgentRun && <TrajectoryCard summary={trajectory} />}
      <ComparisonCard comparison={comparison} noPrevious={previous === undefined && !loading} dimensionNames={dimensionNames} />
    </Box>
  );
}
