/**
 * The RUNS sub-view of the agent editor's Evaluation tab: start a run, follow
 * it, open its scorecard.
 *
 * FOLLOWED BY POLLING, NOT BY A SOCKET. The reference subscribes to an
 * `eval_run_progress` namespace; there is no socket server in this platform
 * (#126 deleted `internal/api/socketio`, #615 recorded the decision), and the
 * reference's own hook already documents a polling fallback and refuses to
 * trust `socketConnected` without a join ack. `GET eval_run` carries
 * `progress{done,total}` and the status, so the poll is a port and not a
 * downgrade — see `useEvalRuns`, where it stops itself at a terminal status.
 */
import { useMemo, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import CircularProgress from '@mui/material/CircularProgress';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { EvalDataset, EvalRun, EvalSuite } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import { splitByScorability, useCodeScoringAvailable } from '../lib/dimensionScoring';
import type { VersionName } from '../lib/runLabels';
import { useEvalDimensions } from '../model/useEvalDimensions';
import { useEvalDatasets, useEvalRunMutations, useEvalRuns } from '../model/useEvalRuns';
import { useEvalSuites } from '../model/useEvalSuites';
import { useEvaluationPermissions } from '../model/useEvaluationPermissions';
import { RunTooLargeError, useRunExport } from '../model/useRunExport';
import { EvaluationRunRow } from './EvaluationRunRow';
import { EvaluationStatus } from './EvaluationStatus';
import { RunScorecard } from './RunScorecard';
import { RunSuitesPanel } from './RunSuitesPanel';
import { UnscoredDimensionsNote } from './UnscoredDimensionsNote';
import { RunStartForm } from './RunStartForm';
import type { AgentId, VersionId } from '@elitea/client-core/ids';

const rootSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: '0.5rem' };
const alertSx: SxProps<Theme> = { color: 'role.danger' };
const statusSx: SxProps<Theme> = { color: 'role.text' };

/** What Export to Excel is doing, and why it gave no file. */
function RunExportStatus({ error, isPending }: { readonly error: Error | null; readonly isPending: boolean }): ReactNode {
  if (isPending) {
    return (
      <Typography component="output" variant="bodySmall" sx={statusSx}>
        {t('features.agentEvaluation.runs.exporting', 'Preparing the Excel file…')}
      </Typography>
    );
  }
  if (error === null) return null;
  return (
    <Typography role="alert" variant="bodySmall" sx={alertSx} data-testid="evaluation-run-export-error">
      {error instanceof RunTooLargeError
        ? t(
            'features.agentEvaluation.runs.exportTooLarge',
            'This run is too large for one Excel file. No file was made. Use a smaller dataset or fewer dimensions.',
          )
        : t('features.agentEvaluation.runs.exportFailed', 'The Excel file could not be made. Try again.')}
    </Typography>
  );
}

/** The run limits editor behind a toggle, so the runs list stays the first thing on the tab. */
function RunLimitsToggle(props: {
  readonly projectId: string | undefined;
  readonly suites: readonly EvalSuite[];
  readonly datasets: readonly EvalDataset[] | undefined;
  readonly canEdit: boolean;
}): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <>
      <BaseBtn variant="text" data-testid="run-limits-toggle" onClick={() => setOpen((previous) => !previous)}>
        {open
          ? t('features.agentEvaluation.runs.hideLimits', 'Hide run limits')
          : t('features.agentEvaluation.runs.showLimits', 'Run limits')}
      </BaseBtn>
      {open && <RunSuitesPanel projectId={props.projectId} suites={props.suites} datasets={props.datasets} canEdit={props.canEdit} />}
    </>
  );
}

export interface EvaluationRunsViewProps {
  readonly projectId: string | undefined;
  readonly applicationId: AgentId | undefined;
  /** The version a new run scores. Without it there is nothing to run. */
  readonly applicationVersionId: VersionId | undefined;
  /** The agent's versions, to name the one a run scored. */
  readonly versions?: readonly VersionName[] | undefined;
  /** Opens the Analytics page of a run. Without it the menu has no such item. */
  readonly onOpenAnalytics?: ((runId: string) => void) | undefined;
}

export function EvaluationRunsView(props: EvaluationRunsViewProps): ReactNode {
  const { projectId, applicationId, applicationVersionId, versions, onOpenAnalytics } = props;
  const permissions = useEvaluationPermissions(projectId);
  const [openScorecardId, setOpenScorecardId] = useState<string | undefined>(undefined);

  const runsQuery = useEvalRuns(permissions.canReadRuns ? projectId : undefined, applicationId);
  const datasetsQuery = useEvalDatasets(permissions.canReadDatasets ? projectId : undefined, applicationId);
  const dimensionsQuery = useEvalDimensions(permissions.canRead ? projectId : undefined, applicationId);
  const suitesQuery = useEvalSuites(permissions.canReadRuns ? projectId : undefined);
  const mutations = useEvalRunMutations(projectId);
  const exporter = useRunExport();
  const exportRun = (run: EvalRun): void =>
    exporter.mutate({
      projectId: projectId ?? '',
      run,
      names: { datasets: datasetsQuery.data, suites: suitesQuery.data, versions },
      canViewAnalytics: permissions.canViewAnalytics,
    });

  // The `ai` and `human` engines are always scored; the `code` engine only
  // where the deployment has a code sandbox. Offering a `code`-only dimension
  // on a deployment without one would produce a 501 the person could not have
  // predicted from the form, so it is left out AND named, with the reason.
  const codeAvailable = useCodeScoringAvailable();
  const { runnable: runnableDimensions, unscored: unscoredDimensions } = useMemo(
    () => splitByScorability(dimensionsQuery.data, codeAvailable),
    [dimensionsQuery.data, codeAvailable],
  );

  if (!permissions.canReadRuns) {
    return (
      <Typography component="output" variant="bodyMedium">
        {t(
          'features.agentEvaluation.runs.noReadPermission',
          'You do not have permission to view this project’s evaluation runs.',
        )}
      </Typography>
    );
  }

  const runs = runsQuery.data ?? [];

  return (
    <Box sx={rootSx} data-testid="evaluation-runs-view">
      <Typography variant="labelMedium">{t('features.agentEvaluation.runs.title', 'Runs')}</Typography>

      {permissions.canStartRuns && (
        <>
          <RunStartForm
            projectId={projectId}
            runs={runsQuery.data}
            datasets={datasetsQuery.data ?? []}
            dimensions={runnableDimensions}
            suites={suitesQuery.data ?? []}
            applicationId={applicationId}
            applicationVersionId={applicationVersionId}
            isStarting={mutations.start.isPending}
            error={mutations.start.error}
            onStart={(input) => mutations.start.mutate(input)}
          />
          <UnscoredDimensionsNote dimensions={unscoredDimensions} />
        </>
      )}

      <RunLimitsToggle
        projectId={projectId}
        suites={suitesQuery.data ?? []}
        datasets={datasetsQuery.data}
        canEdit={permissions.canStartRuns}
      />

      {runsQuery.isPending ? (
        <CircularProgress aria-label={t('features.agentEvaluation.runs.loading', 'Loading runs')} />
      ) : (
        <EvaluationStatus
          isError={runsQuery.isError}
          isEmpty={runs.length === 0}
          errorText={t('features.agentEvaluation.runs.loadFailed', 'Failed to load the evaluation runs.')}
          emptyText={t('features.agentEvaluation.runs.empty', 'No runs yet.')}
        />
      )}

      <RunExportStatus error={exporter.error} isPending={exporter.isPending} />

      {runs.map((run) => (
        <EvaluationRunRow
          key={run.id}
          run={run}
          canStop={permissions.canStartRuns}
          isExporting={exporter.isPending}
          onOpenScorecard={() => setOpenScorecardId(run.id)}
          onStop={() => mutations.cancel.mutate(run.id)}
          onExport={() => exportRun(run)}
          onOpenAnalytics={
            permissions.canViewAnalytics && onOpenAnalytics !== undefined ? () => onOpenAnalytics(run.id) : undefined
          }
        />
      ))}

      <RunScorecard
        projectId={projectId}
        runId={openScorecardId}
        onClose={() => setOpenScorecardId(undefined)}
      />
    </Box>
  );
}
