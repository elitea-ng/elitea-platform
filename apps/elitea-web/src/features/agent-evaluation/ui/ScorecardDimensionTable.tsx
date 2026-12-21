/**
 * The per-dimension summary above a scorecard's cases (issue 4141): each
 * dimension the run scored against, its average, its target and how many of
 * its results met the target.
 *
 * A figure with no input reads "—", never 0: a dimension nobody has scored
 * yet has no average, and one with no target has nothing to meet.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

import type { DimensionSummary } from '../lib/scorecardSummary';

const rowSx: SxProps<Theme> = {
  display: 'grid',
  gridTemplateColumns: 'minmax(0, 2fr) repeat(3, minmax(0, 1fr))',
  columnGap: 2,
  py: 0.5,
};
const headSx: SxProps<Theme> = { ...rowSx, color: 'role.textMuted' };
const NONE = '—';

export function ScorecardDimensionTable(props: { readonly rows: readonly DimensionSummary[] }): ReactNode {
  if (props.rows.length === 0) return null;
  return (
    <Box data-testid="scorecard-dimensions">
      <Box sx={headSx}>
        <Typography variant="bodySmall">{t('features.agentEvaluation.scorecard.colDimension', 'Dimension')}</Typography>
        <Typography variant="bodySmall">{t('features.agentEvaluation.scorecard.colAverage', 'Average')}</Typography>
        <Typography variant="bodySmall">{t('features.agentEvaluation.scorecard.colTarget', 'Target')}</Typography>
        <Typography variant="bodySmall">{t('features.agentEvaluation.scorecard.colMet', 'Met')}</Typography>
      </Box>
      {props.rows.map((row) => (
        <Box key={row.id} sx={rowSx} data-testid={`scorecard-dimension-${row.id}`}>
          <Typography variant="bodyMedium">{row.name}</Typography>
          <Typography variant="bodyMedium">{row.average === undefined ? NONE : row.average}</Typography>
          <Typography variant="bodyMedium">{row.target ?? NONE}</Typography>
          <Typography variant="bodyMedium">
            {row.target === undefined || row.decided === 0 ? NONE : `${row.met}/${row.decided}`}
          </Typography>
        </Box>
      ))}
    </Box>
  );
}
