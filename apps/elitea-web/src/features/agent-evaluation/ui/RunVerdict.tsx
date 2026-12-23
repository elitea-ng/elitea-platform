/**
 * The verdict of a run, its reason in words and its case counts (issue 4145).
 * The run row and the scorecard both draw this one component.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { EvalRun } from '@/shared/api/generated/model';
import { StatusChip } from '@/shared/ui/status-chip';

import { summaryCounts, verdictText } from '../lib/runSummary';

const rootSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', alignItems: 'center', columnGap: 1.5, rowGap: 0.5 };
const textSx: SxProps<Theme> = { color: 'role.text' };
const mutedSx: SxProps<Theme> = { color: 'role.textMuted' };

export interface RunVerdictProps {
  readonly run: EvalRun;
  /** Prefix of the test ids: the row and the scorecard can be on screen together. */
  readonly testId: string;
}

export function RunVerdict({ run, testId }: RunVerdictProps): ReactNode {
  const verdict = verdictText(run);
  if (verdict === undefined || run.summary === undefined) return null;
  return (
    <Box sx={rootSx} data-testid={testId}>
      <StatusChip variant="chip" tone={verdict.tone} label={verdict.label} data-testid={`${testId}-label`} />
      {verdict.reasons.length > 0 && (
        <Typography variant="bodySmall" sx={textSx} data-testid={`${testId}-reason`}>
          {verdict.reasons.join(' · ')}
        </Typography>
      )}
      {summaryCounts(run.summary).map((count) => (
        <Typography key={count.key} variant="bodySmall" sx={mutedSx} data-testid={`${testId}-${count.key}`}>
          {`${count.label} ${String(count.value)}`}
        </Typography>
      ))}
    </Box>
  );
}
