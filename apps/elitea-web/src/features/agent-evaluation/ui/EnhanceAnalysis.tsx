/**
 * Step 1 of Enhance with AI (issue 4158): how much of the run missed, which
 * cases did, and the model's diagnosis.
 *
 * The figures and the cases come from the run's stored results, so they are
 * shown while the model still works and also when it fails. The diagnosis is
 * the model's own text and is labelled so: the step does not claim that it
 * names the cases.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { EvalEnhanceProposal } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { ShortIds, shortId } from '@/shared/ui/IdText';

import type { MissedResult, RunAnalysis } from '../lib/runAnalysis';

const sectionSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 1 };
const figuresSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', gap: 3 };
const missedSx: SxProps<Theme> = {
  display: 'flex',
  flexWrap: 'wrap',
  alignItems: 'center',
  gap: 1.5,
  py: 0.5,
  borderBottom: (theme) => `1px solid ${theme.vars.palette.divider}`,
};
const inputSx: SxProps<Theme> = { color: 'role.textMuted', flexBasis: '100%', overflowWrap: 'anywhere' };
const mutedSx: SxProps<Theme> = { color: 'role.textMuted' };

function Figure({
  label,
  value,
  testId,
  detail,
}: {
  readonly label: string;
  readonly value: string;
  readonly testId: string;
  /** What is behind the figure: the case ids or the dimension names. */
  readonly detail?: string | undefined;
}): ReactNode {
  return (
    <Box data-testid={testId}>
      <Typography variant="bodySmall" component="div" sx={mutedSx}>
        {label}
      </Typography>
      <Typography variant="labelMedium" component="div">
        {value}
      </Typography>
      {detail !== undefined && (
        <Typography variant="bodySmall" component="div" sx={mutedSx} data-testid={`${testId}-detail`}>
          {detail}
        </Typography>
      )}
    </Box>
  );
}

function ofText(count: number, total: number): string {
  return t('features.agentEvaluation.analysis.ofTotal', '{{count}} of {{total}}', { count, total });
}

function MissedRow({ entry, onOpen }: { readonly entry: MissedResult; readonly onOpen: (resultId: string) => void }): ReactNode {
  return (
    <Box component="li" sx={missedSx} data-testid={`enhance-missed-${entry.resultId}`}>
      <Typography variant="labelMedium">
        <ShortIds text={t('features.agentEvaluation.scorecard.caseLabel', 'Case {{id}}', { id: entry.caseId })} />
      </Typography>
      <Typography variant="bodySmall">{entry.dimensionName}</Typography>
      <Typography variant="bodySmall">
        {entry.score === undefined
          ? t('features.agentEvaluation.analysis.scoreUnknown', 'Score unknown')
          : t('features.agentEvaluation.scorecard.score', '{{score}} / 100', { score: entry.score })}
      </Typography>
      <BaseBtn
        variant="text"
        onClick={() => onOpen(entry.resultId)}
        aria-label={t('features.agentEvaluation.analysis.openResultLabel', 'Show the result of case {{id}} on {{dimension}}', {
          id: shortId(entry.caseId),
          dimension: entry.dimensionName,
        })}
        data-testid={`enhance-missed-open-${entry.resultId}`}
      >
        {t('features.agentEvaluation.analysis.openResult', 'Show result')}
      </BaseBtn>
      {entry.input !== undefined && (
        <Typography variant="bodySmall" sx={inputSx}>
          {entry.input}
        </Typography>
      )}
    </Box>
  );
}

export interface EnhanceAnalysisProps {
  readonly analysis: RunAnalysis;
  /** `undefined` while the model works, or when it failed. */
  readonly proposal: EvalEnhanceProposal | undefined;
  /** Opens one result on the scorecard behind the wizard. */
  readonly onOpenResult: (resultId: string) => void;
}

export function EnhanceAnalysis({ analysis, proposal, onOpenResult }: EnhanceAnalysisProps): ReactNode {
  return (
    <Box sx={sectionSx} data-testid="enhance-analysis">
      <Box sx={figuresSx}>
        <Figure
          label={t('features.agentEvaluation.analysis.casesEvaluated', 'Cases evaluated')}
          value={ofText(analysis.casesEvaluated, analysis.casesTotal)}
          testId="enhance-figure-cases"
        />
        <Figure
          label={t('features.agentEvaluation.analysis.targetsMissed', 'Targets missed on average')}
          value={ofText(analysis.targetsMissed, analysis.targetsDecided)}
          testId="enhance-figure-targets"
        />
        <Figure
          label={t('features.agentEvaluation.analysis.dimensionsWithGaps', 'Dimensions with gaps')}
          value={String(analysis.dimensionsWithGaps)}
          testId="enhance-figure-dimensions"
          detail={analysis.gapDimensionNames.length > 0 ? analysis.gapDimensionNames.join(', ') : undefined}
        />
        <Figure
          label={t('features.agentEvaluation.analysis.casesBelowTarget', 'Cases below target')}
          value={String(analysis.casesBelowTarget)}
          testId="enhance-figure-below"
          detail={
            analysis.casesBelowTargetIds.length > 0
              ? t('features.agentEvaluation.analysis.caseIds', 'Cases {{ids}}', { ids: analysis.casesBelowTargetIds.join(', ') })
              : undefined
          }
        />
      </Box>

      {proposal !== undefined && (
        <>
          <Typography variant="labelMedium" component="h3">
            {t('features.agentEvaluation.analysis.diagnosis', 'Diagnosis by the model')}
          </Typography>
          <Typography variant="bodyMedium" data-testid="enhance-summary">
            {proposal.summary}
          </Typography>
          <Typography variant="bodySmall" sx={mutedSx} data-testid="enhance-evidence">
            {t('features.agentEvaluation.enhance.evidence', 'Based on {{analysed}} of {{missed}} missed result(s).', {
              analysed: proposal.analysed_rows,
              missed: proposal.missed_rows,
            })}
          </Typography>
        </>
      )}

      <Typography variant="labelMedium" component="h3">
        {t('features.agentEvaluation.analysis.missedCases', 'Missed cases')}
      </Typography>
      <Typography variant="bodySmall" sx={mutedSx}>
        {t(
          'features.agentEvaluation.analysis.source',
          'The figures and this list come from the stored results of the run, not from the model.',
        )}
      </Typography>
      <Box component="ul" sx={{ listStyle: 'none', m: 0, p: 0 }}>
        {analysis.missed.map((entry) => (
          <MissedRow key={entry.resultId} entry={entry} onOpen={onOpenResult} />
        ))}
      </Box>
    </Box>
  );
}
