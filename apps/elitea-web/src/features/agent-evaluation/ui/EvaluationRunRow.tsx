/** One run in the Runs list: its state, its verdict and what a person can do with it. */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { EvalRun } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import { isRunTerminal } from '../model/useEvalRuns';
import { RunLimitNotes, RunTriggerBadge } from './RunProvenance';
import { RunRowMenu } from './RunRowMenu';
import { RunVerdict } from './RunVerdict';

const rowSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: 1.5, paddingY: 1, paddingX: 1.5 };
const textSx: SxProps<Theme> = { color: 'role.text' };
const mutedSx: SxProps<Theme> = { color: 'role.textMuted' };
const errorSx: SxProps<Theme> = { color: 'role.danger' };

export interface EvaluationRunRowProps {
  readonly run: EvalRun;
  readonly canStop: boolean;
  readonly isExporting: boolean;
  readonly onOpenScorecard: () => void;
  readonly onStop: () => void;
  readonly onExport: () => void;
  /** Absent when the caller may not see the usage. */
  readonly onOpenAnalytics: (() => void) | undefined;
}

export function EvaluationRunRow(props: EvaluationRunRowProps): ReactNode {
  const { run } = props;
  return (
    <Box sx={rowSx} data-testid={`evaluation-run-row-${run.id}`}>
      <Typography variant="bodyMedium" sx={textSx}>{run.status}</Typography>
      {/*
        The PROGRESS is shown for every run, terminal or not. A run that
        finished having scored two of ten cases is a different fact from a
        run that scored all ten, and the headline alone cannot say which.
      */}
      <Typography variant="bodySmall" sx={mutedSx}>
        {t('features.agentEvaluation.runs.progress', '{{done}} of {{total}} case(s)', {
          done: run.progress.done,
          total: run.progress.total,
        })}
      </Typography>
      {/*
        A null headline is SAID, not printed as 0. Zero is a real and very
        bad score, and a run that scored nothing has not earned it.
      */}
      <Typography variant="bodySmall" sx={textSx}>
        {run.headline_score === null || run.headline_score === undefined
          ? t('features.agentEvaluation.runs.noScore', 'No score')
          : t('features.agentEvaluation.runs.score', 'Score {{score}}', { score: run.headline_score })}
      </Typography>
      <RunVerdict run={run} testId={`evaluation-run-verdict-${run.id}`} />
      <RunTriggerBadge run={run} />
      <RunLimitNotes run={run} />
      {run.error !== undefined && run.error !== '' && (
        <Typography role="alert" variant="bodySmall" sx={errorSx}>
          {run.error}
        </Typography>
      )}
      <BaseBtn variant="text" data-testid={`evaluation-run-open-${run.id}`} onClick={props.onOpenScorecard}>
        {t('features.agentEvaluation.runs.openScorecard', 'Scorecard')}
      </BaseBtn>
      {props.canStop && !isRunTerminal(run.status) && (
        <BaseBtn variant="text" data-testid={`evaluation-run-cancel-${run.id}`} onClick={props.onStop}>
          {t('features.agentEvaluation.runs.cancel', 'Stop')}
        </BaseBtn>
      )}
      <RunRowMenu runId={run.id} onOpenAnalytics={props.onOpenAnalytics} onExport={props.onExport} isExporting={props.isExporting} />
    </Box>
  );
}
