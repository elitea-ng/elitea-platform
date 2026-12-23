/**
 * One run's scorecard.
 *
 * A result bound to a human dimension waits as `pending_human`; a reviewer with
 * the right scores it here (HumanScoreCell), which turns it into a score and
 * moves the headline. `unavailable` still names each capability this release
 * does not serve, with its reason.
 *
 * A CASE THAT COULD NOT BE SCORED shows its status and its verdict, never a
 * zero. Zero is a real and very bad score; printing it for an unscorable case
 * would report a bad prompt as a bad agent.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import CircularProgress from '@mui/material/CircularProgress';
import Typography from '@mui/material/Typography';

import type { EvalRun, EvalScorecard } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';

import { isRunTerminal, useEvalRun, useEvalScorecard } from '../model/useEvalRuns';
import { useEvaluationPermissions } from '../model/useEvaluationPermissions';
import { summarizeDimensions, targetVerdict } from '../lib/scorecardSummary';
import { EnhanceWithAi } from './EnhanceWizard';
import { RunInsights } from './RunInsights';
import { HeadlineRuleNote, RunLimitNotes, RunTriggerBadge } from './RunProvenance';
import { RunVerdict } from './RunVerdict';
import { ScorecardDimensionTable } from './ScorecardDimensionTable';
import { ScorecardResultRow } from './ScorecardResultRow';

const contentSx = { display: 'flex', flexDirection: 'column', gap: 1, pt: 2 } as const;
const provenanceSx = { display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: 1 } as const;

function ScorecardHeadline({ scorecard }: { readonly scorecard: EvalScorecard }): ReactNode {
  const scored = scorecard.headline_score !== null && scorecard.headline_score !== undefined;
  return (
    <>
      <Typography variant="labelMedium" data-testid="scorecard-headline">
        {scored
          ? t('features.agentEvaluation.scorecard.headline', 'Overall {{score}} / 100', {
              score: scorecard.headline_score,
            })
          : t('features.agentEvaluation.scorecard.noHeadline', 'This run produced no score.')}
      </Typography>
      {scored && <HeadlineRuleNote run={scorecard.run} />}
      <Box sx={provenanceSx}>
        <RunTriggerBadge run={scorecard.run} />
        <RunLimitNotes run={scorecard.run} />
      </Box>
    </>
  );
}


interface ScorecardBodyProps {
  readonly projectId: string | undefined;
  readonly scorecard: EvalScorecard;
  /** The LIVE run, from the progress poll — not the snapshot inside `scorecard`. */
  readonly liveRun: EvalRun | undefined;
}

function dimensionNamesOf(run: EvalRun): ReadonlyMap<string, string> {
  return new Map(Object.entries(run.snapshot?.dimensions ?? {}).map(([id, dimension]) => [id, dimension.name ?? id]));
}

/** Enhance reads a finished run that missed a target, spends tokens and quotes the instructions. */
function canEnhanceRun(
  permissions: { readonly canStartRuns: boolean; readonly canReadVersions: boolean },
  run: EvalRun | undefined,
  scorecard: EvalScorecard | undefined,
): boolean {
  if (!permissions.canStartRuns || !permissions.canReadVersions || run?.status !== 'finished') return false;
  // Results read while the run was still going are not the whole run: wait for the finished ones.
  if (scorecard?.run.status !== 'finished') return false;
  return scorecard.results.some((result) => targetVerdict(result) === 'missed');
}

/**
 * Everything inside the dialog. Split out of `RunScorecard` to keep that
 * function inside the §3.5 cyclomatic-complexity budget of 12, and because it
 * has no queries of its own: it is a pure function of the two values above.
 */
function ScorecardBody({ projectId, scorecard, liveRun }: ScorecardBodyProps): ReactNode {
  const dimensionNames = dimensionNamesOf(scorecard.run);
  return (
    <>
      <Typography variant="bodySmall" color="text.secondary" data-testid="scorecard-progress">
        {t('features.agentEvaluation.runs.progress', '{{done}} of {{total}} case(s)', {
          done: liveRun?.progress.done ?? 0,
          total: liveRun?.progress.total ?? 0,
        })}
        {liveRun !== undefined && !isRunTerminal(liveRun.status)
          ? t('features.agentEvaluation.scorecard.stillRunning', ' — still running')
          : ''}
      </Typography>

      <ScorecardHeadline scorecard={scorecard} />
      {/* The live run: a human score or the end of the run moves the verdict. */}
      <RunVerdict run={liveRun ?? scorecard.run} testId="scorecard-verdict" />

      {/*
        WHAT ACTUALLY RAN. `predict_blocking` is one blocking LLM turn per case
        — no tools, no toolkits, no memory — so a reader must not take these
        numbers for a measurement of the whole agent.
      */}
      <Typography variant="bodySmall" color="text.secondary" data-testid="scorecard-execution-mode">
        {scorecard.run.execution_mode === 'predict_blocking'
          ? t(
              'features.agentEvaluation.scorecard.predictBlocking',
              'Scored by running the agent’s instructions as a single model turn. Tools and toolkits were not used.',
            )
          : t('features.agentEvaluation.scorecard.runtimePlane', 'Scored by running the agent.')}
      </Typography>

      <RunInsights projectId={projectId} scorecard={scorecard} dimensionNames={dimensionNames} />

      {scorecard.results.length === 0 && (
        <Typography component="output" variant="bodyMedium">
          {t('features.agentEvaluation.scorecard.empty', 'This run has no results yet.')}
        </Typography>
      )}

      <ScorecardDimensionTable rows={summarizeDimensions(scorecard.run, scorecard.results)} />

      {scorecard.results.map((result) => (
        <ScorecardResultRow
          key={result.id}
          projectId={projectId}
          run={scorecard.run}
          result={result}
          dimensionNames={dimensionNames}
        />
      ))}

      {/*
        The named gaps. Rendering them is what stops "no human scores shown"
        from reading as "nobody has entered one".
      */}
      {scorecard.unavailable.length > 0 && (
        <Box data-testid="scorecard-unavailable">
          <Typography variant="bodySmall" color="text.secondary">
            {t('features.agentEvaluation.scorecard.unavailableTitle', 'Not served by this release:')}
          </Typography>
          {scorecard.unavailable.map((gap) => (
            <Typography key={gap.key} variant="bodySmall" color="text.secondary">
              {gap.reason}
            </Typography>
          ))}
        </Box>
      )}
    </>
  );
}

export interface RunScorecardProps {
  readonly projectId: string | undefined;
  /** `undefined` keeps the dialog closed. */
  readonly runId: string | undefined;
  readonly onClose: () => void;
}

export function RunScorecard(props: RunScorecardProps): ReactNode {
  const { projectId, runId, onClose } = props;
  /*
   * TWO READS, and both are needed.
   *
   * `useEvalRun` is the PROGRESS FEED — it polls `GET eval_run` while the run
   * is active and stops itself at a terminal status. `useEvalScorecard` is the
   * results table, and the `run` embedded in its response is a SNAPSHOT of the
   * moment that page was fetched. Rendering the header from the snapshot would
   * leave a scorecard opened on a running run showing "1 of 10" for ever, which
   * reads as a run that stopped.
   */
  const runQuery = useEvalRun(projectId, runId);
  const scorecardQuery = useEvalScorecard(projectId, runId);
  const scorecard = scorecardQuery.data;
  const liveRun = runQuery.data ?? scorecard?.run;
  const permissions = useEvaluationPermissions(projectId);
  const canEnhance = canEnhanceRun(permissions, liveRun, scorecard);

  return (
    <BaseModal
      open={runId !== undefined}
      variant="complex"
      data-testid="run-scorecard"
      title={t('features.agentEvaluation.scorecard.title', 'Scorecard')}
      onClose={onClose}
      actions={{ confirmText: t('features.agentEvaluation.scorecard.close', 'Close') }}
      onConfirm={onClose}
      content={
        <Box sx={contentSx}>
          {scorecardQuery.isPending && runId !== undefined && (
            <CircularProgress
              aria-label={t('features.agentEvaluation.scorecard.loading', 'Loading the scorecard')}
            />
          )}
          {scorecardQuery.isError && (
            <Typography role="alert" variant="bodyMedium">
              {t('features.agentEvaluation.scorecard.loadFailed', 'Failed to load this run’s scorecard.')}
            </Typography>
          )}

          {scorecard !== undefined && <ScorecardBody projectId={projectId} scorecard={scorecard} liveRun={liveRun} />}
          {canEnhance && scorecard !== undefined && (
            <Box>
              <EnhanceWithAi projectId={projectId} scorecard={scorecard} />
            </Box>
          )}
        </Box>
      }
    />
  );
}
