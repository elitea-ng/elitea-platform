/**
 * One result of a scorecard: the case, the dimension it was scored on, the
 * score with Met or Missed against that dimension's target, and the reason.
 *
 * A CASE THAT COULD NOT BE SCORED shows its status and its verdict, never a
 * zero. Zero is a real and very bad score; printing it for an unscorable case
 * would report a bad prompt as a bad agent. A case that ENDED AT A LIMIT says
 * so (issue 4165): nothing failed and no run was cancelled, that one case was
 * cut off and the run went on.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { EvalRun, EvalRunResult } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { StatusChip } from '@/shared/ui/status-chip';

import { endedAtLimit, scorecardResultAnchor, targetVerdict } from '../lib/scorecardSummary';
import { HumanScoreCell } from './HumanScoreCell';

const rowSx: SxProps<Theme> = {
  display: 'flex',
  alignItems: 'flex-start',
  flexWrap: 'wrap',
  gap: 1.5,
  py: 0.5,
  // Focused only from the Enhance with AI list, to show which result it opened.
  '&:focus': { outline: (theme) => `0.125rem solid ${theme.vars.palette.focus.ring}` },
};
const mutedSx: SxProps<Theme> = { color: 'role.textMuted' };

/**
 * The reason text on a result, if it has one.
 *
 * The verdict is free-form jsonb, so `verdict.reason` and `verdict.error` are
 * both strings the server may write, and both are what a person reads: the
 * first explains a score, the second explains why there is none.
 */
function resultReason(result: EvalRunResult): string | undefined {
  const verdict: Record<string, unknown> | undefined = result.verdict;
  if (verdict === undefined) return undefined;
  const reason = verdict['reason'] ?? verdict['error'];
  return typeof reason === 'string' && reason !== '' ? reason : undefined;
}

/** Why an unscored case has no score, in a word a person reads: the limit it ended at, or its status. */
function unscoredCause(result: EvalRunResult): string {
  const limit = endedAtLimit(result);
  if (limit === 'time') return t('features.agentEvaluation.scorecard.endedAtTime', 'ended at the time limit');
  if (limit === 'steps') return t('features.agentEvaluation.scorecard.endedAtSteps', 'ended at the step limit');
  if (limit === 'usage') return t('features.agentEvaluation.scorecard.endedAtUsage', 'ended at a token or cost limit');
  if (limit === 'budget_estimate') {
    return t('features.agentEvaluation.scorecard.refusedByEstimate', 'refused: its estimated cost did not fit the budget');
  }
  if (limit === 'budget')
    return t('features.agentEvaluation.scorecard.refusedByBudget', 'the project budget is used up');
  return result.status;
}

/** The score cell: the normalised number, or the reason there is none. */
function resultScoreText(result: EvalRunResult): string {
  if (result.status === 'pending_human') {
    return t('features.agentEvaluation.scorecard.pendingHuman', 'Waiting for a human score');
  }
  if (result.status !== 'ok' || result.normalized_score === null || result.normalized_score === undefined) {
    return t('features.agentEvaluation.scorecard.unscored', 'Not scored ({{status}})', {
      status: unscoredCause(result),
    });
  }
  return t('features.agentEvaluation.scorecard.score', '{{score}} / 100', {
    score: result.normalized_score,
  });
}

/** A result a person scores: waiting for one, or already carrying one. */
function isHumanResult(result: EvalRunResult): boolean {
  return result.status === 'pending_human' || result.verdict?.['scored_by'] === 'human';
}

export interface ScorecardResultRowProps {
  readonly projectId: string | undefined;
  readonly run: EvalRun;
  readonly result: EvalRunResult;
  /** The snapshot's dimension names by id. */
  readonly dimensionNames: ReadonlyMap<string, string>;
}

export function ScorecardResultRow(props: ScorecardResultRowProps): ReactNode {
  const { projectId, run, result, dimensionNames } = props;
  const verdict = targetVerdict(result);
  const reason = resultReason(result);
  return (
    <Box id={scorecardResultAnchor(result.id)} tabIndex={-1} sx={rowSx} data-testid={`scorecard-result-${result.id}`}>
      <Typography variant="bodySmall">
        {t('features.agentEvaluation.scorecard.caseLabel', 'Case {{id}}', { id: result.dataset_case_id })}
      </Typography>
      <Typography variant="bodySmall" sx={mutedSx} data-testid={`scorecard-result-dimension-${result.id}`}>
        {dimensionNames.get(result.dimension_id) ?? result.dimension_id}
      </Typography>
      <Typography variant="bodyMedium">{resultScoreText(result)}</Typography>
      {verdict !== undefined && (
        <StatusChip
          variant="text"
          tone={verdict === 'met' ? 'success' : 'danger'}
          label={
            verdict === 'met'
              ? t('features.agentEvaluation.scorecard.targetMet', 'Met')
              : t('features.agentEvaluation.scorecard.targetMissed', 'Missed')
          }
          data-testid={`scorecard-result-target-${result.id}`}
        />
      )}
      {reason !== undefined && (
        <Typography variant="bodySmall" sx={mutedSx}>
          {reason}
        </Typography>
      )}
      {isHumanResult(result) && <HumanScoreCell projectId={projectId} run={run} result={result} />}
    </Box>
  );
}
