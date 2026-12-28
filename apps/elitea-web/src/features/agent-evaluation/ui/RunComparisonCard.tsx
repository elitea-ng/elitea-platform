/**
 * "Compared with the previous run" (issues 4152, 4150, 4151, 4153): the cases
 * the two runs share, one row per figure with the value of this run, the
 * reference value, the change and a verdict, a "Slower than reference" badge,
 * and the noise rule that produced the verdicts.
 *
 * A pure function of the comparison it is handed. A row without a verdict says
 * Not comparable and why; it never shows a verdict made from a missing figure.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { StatusChip, type StatusChipProps } from '@/shared/ui/status-chip';
import { ShortIds } from '@/shared/ui/IdText';

import { formatCost, formatCount, formatDelta, formatMs, formatPercent } from '../lib/insightsFormat';
import type { MetricKey, MetricRow, RunComparison } from '../lib/runComparison';
import { requiredCases, type Verdict } from '../lib/runVerdict';

const cardSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'column',
  gap: 0.5,
  padding: 1.5,
  border: (theme) => `1px solid ${theme.vars.palette.divider}`,
  borderRadius: (theme) => theme.vars.shape.radiusMd,
};
const headerSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1, flexWrap: 'wrap' };
const rowSx: SxProps<Theme> = { display: 'flex', alignItems: 'baseline', gap: 2, flexWrap: 'wrap' };

type Tone = StatusChipProps['tone'];

const VERDICT_TONE: Record<Verdict, Tone> = {
  better: 'success',
  worse: 'danger',
  within_noise: 'neutral',
  unchanged: 'neutral',
  not_comparable: 'neutral',
};

function verdictLabel(verdict: Verdict): string {
  switch (verdict) {
    case 'better':
      return t('features.agentEvaluation.insights.verdictBetter', 'Better');
    case 'worse':
      return t('features.agentEvaluation.insights.verdictWorse', 'Worse');
    case 'within_noise':
      return t('features.agentEvaluation.insights.verdictNoise', 'Within noise');
    case 'unchanged':
      return t('features.agentEvaluation.insights.verdictUnchanged', 'Unchanged');
    case 'not_comparable':
      return t('features.agentEvaluation.insights.verdictNotComparable', 'Not comparable');
  }
}

const ROW_LABEL: Record<MetricKey, () => string> = {
  p50: () => t('features.agentEvaluation.insights.p50', 'Latency p50'),
  p95: () => t('features.agentEvaluation.insights.p95', 'Latency p95'),
  finalAnswer: () => t('features.agentEvaluation.insights.finalAnswerP50', 'Final answer p50'),
  tokens: () => t('features.agentEvaluation.insights.agentTokens', 'Agent tokens'),
  cost: () => t('features.agentEvaluation.insights.agentCost', 'Agent cost'),
  toolCalls: () => t('features.agentEvaluation.insights.toolCalls', 'Tool calls'),
};

function formatValue(key: MetricKey, value: number | undefined): string {
  if (key === 'p50' || key === 'p95' || key === 'finalAnswer') return formatMs(value);
  return key === 'cost' ? formatCost(value) : formatCount(value);
}

/** "Against run 7 (agent run, version 3, 2026-11-01)": names the run the deltas are against. */
function againstText(comparison: RunComparison): string {
  const mode =
    comparison.previousMode === 'runtime_plane'
      ? t('features.agentEvaluation.insights.modeAgent', 'agent run')
      : comparison.previousMode === 'predict_blocking'
        ? t('features.agentEvaluation.insights.modeSingle', 'one call per case')
        : comparison.previousMode;
  const parts = [mode];
  if (comparison.previousVersionId !== undefined) {
    parts.push(t('features.agentEvaluation.insights.againstVersion', 'version {{id}}', { id: comparison.previousVersionId }));
  }
  if (comparison.previousStartedAt !== undefined) parts.push(comparison.previousStartedAt.slice(0, 10));
  return t('features.agentEvaluation.insights.against', 'Against run {{id}} ({{details}})', {
    id: comparison.previousRunId,
    details: parts.join(', '),
  });
}

function reasonText(row: MetricRow, comparison: RunComparison): string | undefined {
  switch (row.reason) {
    case 'too_few_cases':
      return comparison.tooFewMatched
        ? undefined
        : t('features.agentEvaluation.insights.reasonFewValues', 'Only {{judged}} of {{total}} cases have a figure in both runs, too few to judge.', {
            judged: row.judged,
            total: comparison.totalCases,
          });
    case 'no_values':
      return t('features.agentEvaluation.insights.reasonNoValues', 'No matched case has this figure in both runs.');
    case 'unknown_cost':
      return t('features.agentEvaluation.insights.reasonUnknownCost', 'The billed cost of a matched case is unknown.');
    case 'settling_cost':
      return t('features.agentEvaluation.insights.reasonSettling', 'The billed cost of one of the runs is still settling.');
    case 'not_recorded':
      return t('features.agentEvaluation.insights.reasonNotRecorded', 'This figure was not recorded for one of the runs.');
    case undefined:
      return row.leftOut > 0
        ? t('features.agentEvaluation.insights.casesLeftOut', '{{judged}} cases, {{left}} left out', { judged: row.judged, left: row.leftOut })
        : undefined;
  }
}

function MetricRowView({ row, comparison }: { readonly row: MetricRow; readonly comparison: RunComparison }): ReactNode {
  const { change, key } = row;
  const detail = reasonText(row, comparison);
  return (
    <Box sx={rowSx} data-testid={`run-comparison-row-${key}`}>
      <Typography variant="bodyMedium" sx={{ minWidth: '7rem' }}>
        {ROW_LABEL[key]()}
      </Typography>
      <Typography variant="bodyMedium" data-testid={`run-comparison-values-${key}`}>
        {change.verdict === 'not_comparable'
          ? ''
          : t('features.agentEvaluation.insights.valuesVersus', '{{current}} against {{previous}}', {
              current: formatValue(key, change.current),
              previous: formatValue(key, change.previous),
            })}
      </Typography>
      {change.verdict !== 'not_comparable' && change.verdict !== 'unchanged' && (
        <Typography variant="bodyMedium" data-testid={`run-comparison-percent-${key}`}>
          {formatPercent(change.percent)}
        </Typography>
      )}
      <span data-testid={`run-comparison-verdict-${key}`}>
        <StatusChip variant="chip" tone={VERDICT_TONE[change.verdict]} label={verdictLabel(change.verdict)} />
      </span>
      {detail !== undefined && (
        <Typography variant="bodySmall" color="role.text" data-testid={`run-comparison-detail-${key}`}>
          {detail}
        </Typography>
      )}
    </Box>
  );
}

function CaseNotes({ comparison }: { readonly comparison: RunComparison }): ReactNode {
  const needed = requiredCases(comparison.totalCases);
  return (
    <>
      {comparison.tooFewMatched && (
        <Typography variant="bodySmall" color="role.text" data-testid="run-comparison-too-few">
          {t(
            'features.agentEvaluation.insights.tooFewMatched',
            'Only {{matched}} of {{total}} cases match the reference, too few to judge (needs at least {{needed}} cases).',
            { matched: comparison.matchedCases, total: comparison.totalCases, needed },
          )}
        </Typography>
      )}
      {comparison.onlyInOne > 0 && (
        <Typography variant="bodySmall" color="role.text" data-testid="run-comparison-only-one">
          {t('features.agentEvaluation.insights.onlyInOne', '{{count}} case(s) ran in only one of the two runs and are left out.', {
            count: comparison.onlyInOne,
          })}
        </Typography>
      )}
      {comparison.newlyTimedOut.length > 0 && (
        <Typography variant="bodySmall" color="role.text" data-testid="run-comparison-newly-timed-out">
          <ShortIds text={t('features.agentEvaluation.insights.newlyTimedOut', 'Newly timed out: {{cases}}. Their latency is left out.', {
            cases: comparison.newlyTimedOut.map((id) => `#${id}`).join(', '),
          })} />
        </Typography>
      )}
    </>
  );
}

/** The rule, in words, so a reader can tell noise from a change. */
function NoiseRuleNote(): ReactNode {
  return (
    <Typography variant="bodySmall" color="role.text" data-testid="run-comparison-rule">
      {t(
        'features.agentEvaluation.insights.noiseRule',
        'Latency and final-answer changes within ±15% or 2 s count as noise. Agent tokens, agent cost and tool calls count as noise within ±15%. A lower value is better. A run is judged only when at least 5 cases and half of its cases match the reference (every case, for a run of fewer than 5). Figures are taken over the matched cases only; a case that timed out in either run is left out of the time figures. Dimension changes are over the matched cases and, like the overall score, have no verdict; the overall score is compared only when both runs ran the same cases.',
      )}
    </Typography>
  );
}

export interface ComparisonCardProps {
  readonly comparison: RunComparison | undefined;
  /** True when no earlier scored run of this dataset exists. */
  readonly noPrevious: boolean;
  /** Dimension names by id, for the rows. */
  readonly dimensionNames: ReadonlyMap<string, string>;
}

function ScoreLines({ comparison, dimensionNames }: { readonly comparison: RunComparison; readonly dimensionNames: ReadonlyMap<string, string> }): ReactNode {
  return (
    <>
      <Typography variant="bodyMedium" data-testid="run-comparison-headline">
        {`${t('features.agentEvaluation.insights.headlineDelta', 'Overall score')}: ${formatDelta(comparison.headline, (n) => n.toFixed(1))}`}
      </Typography>
      {comparison.scoringDiffers && (
        <Typography variant="bodySmall" color="role.text" data-testid="run-comparison-scoring-differs">
          {t(
            'features.agentEvaluation.insights.scoringDiffers',
            'The two runs used different weights, targets or dimensions, so their overall scores are not compared. The score of each dimension is.',
          )}
        </Typography>
      )}
      {comparison.dimensions.map((entry) => (
        <Typography key={entry.dimensionId} variant="bodySmall" data-testid={`run-comparison-dimension-${entry.dimensionId}`}>
          {`${dimensionNames.get(entry.dimensionId) ?? entry.dimensionId}: ${formatDelta(entry.delta, (n) => n.toFixed(1))}`}
        </Typography>
      ))}
    </>
  );
}

export function ComparisonCard({ comparison, noPrevious, dimensionNames }: ComparisonCardProps): ReactNode {
  return (
    <Box sx={cardSx} data-testid="run-comparison">
      <Box sx={headerSx}>
        <Typography variant="labelMedium">{t('features.agentEvaluation.insights.comparison', 'Compared with the previous run')}</Typography>
        {comparison?.slower === true && (
          <span data-testid="run-comparison-slower">
            <StatusChip variant="chip" tone="danger" label={t('features.agentEvaluation.insights.slower', 'Slower than reference')} />
          </span>
        )}
      </Box>
      {noPrevious && (
        <Typography variant="bodySmall" color="role.text" data-testid="run-comparison-none">
          {t('features.agentEvaluation.insights.noPrevious', 'No earlier scored run of this suite in the same mode.')}
        </Typography>
      )}
      {comparison !== undefined && (
        <>
          <Typography variant="bodySmall" color="role.text">
            <ShortIds text={againstText(comparison)} />
          </Typography>
          <Typography variant="bodySmall" color="role.text" data-testid="run-comparison-cases">
            {t('features.agentEvaluation.insights.comparedOn', 'Compared on {{matched}} of {{total}} cases', {
              matched: comparison.matchedCases,
              total: comparison.totalCases,
            })}
          </Typography>
          <ScoreLines comparison={comparison} dimensionNames={dimensionNames} />
          {comparison.rows.map((row) => (
            <MetricRowView key={row.key} row={row} comparison={comparison} />
          ))}
          <CaseNotes comparison={comparison} />
          <NoiseRuleNote />
        </>
      )}
    </Box>
  );
}
