/**
 * The "Expected vs actual" of one case (issue 4135): each rule of the case's
 * expected path beside what the run did, held, broken or not judged.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

import type { PathLineState, PathLineView } from '../lib/pathLines';

const listSx: SxProps<Theme> = { margin: 0, paddingLeft: 3, listStyle: 'none' };

function mark(state: PathLineState): string {
  if (state === 'held') return '✓';
  return state === 'broken' ? '✗' : '?';
}

export function TrajectoryPathLines({ caseId, lines }: { readonly caseId: string; readonly lines: readonly PathLineView[] }): ReactNode {
  return (
    <Box data-testid={`trajectory-path-${caseId}`}>
      <Typography variant="labelMedium" component="div" color="role.text">
        {t('features.agentEvaluation.path.expectedVsActual', 'Expected vs actual')}
      </Typography>
      <Box component="ul" sx={listSx}>
        {lines.map((line) => (
          <li key={`${line.rule}:${line.expected}`} data-testid={`trajectory-path-line-${line.state}`}>
            <Typography variant="bodySmall" component="span" sx={line.state === 'broken' ? { color: 'role.danger' } : undefined}>
              {t('features.agentEvaluation.path.line', '{{mark}} {{expected}}: {{actual}}', {
                mark: mark(line.state),
                expected: line.expected,
                actual: line.actual,
              })}
            </Typography>
          </li>
        ))}
      </Box>
    </Box>
  );
}
