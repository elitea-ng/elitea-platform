/**
 * The dimensions the run form does not offer, with the reason (issue 4128, the
 * interim). A dimension left out of "Score against" with no word reads as a
 * form that lost it.
 */
import type { ReactNode } from 'react';

import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { codeOnlyReason } from '../lib/dimensionScoring';
import type { EvalDimension } from '../model/types';

const noteSx = { color: 'role.textMuted' } as const;

export function UnscoredDimensionsNote(props: { readonly dimensions: readonly EvalDimension[] }): ReactNode {
  if (props.dimensions.length === 0) return null;
  return (
    <Typography variant="bodySmall" sx={noteSx} data-testid="run-unscored-dimensions">
      {t('features.agentEvaluation.runs.notOffered', 'Not offered in Score against: {{names}}.', {
        names: props.dimensions.map((dimension) => dimension.name).join(', '),
      })}{' '}
      {codeOnlyReason()}
    </Typography>
  );
}
