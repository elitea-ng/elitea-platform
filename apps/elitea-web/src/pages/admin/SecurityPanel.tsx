/**
 * One block of the Security signals overview (E5.3, issue 2405): a titled
 * section on the surface role, the frame the counts, the chart, the top
 * lists and the posture card share.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

export interface SecurityPanelProps {
  readonly title: string;
  readonly testId: string;
  readonly children: ReactNode;
}

const panelSx = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: 1,
  p: 2,
  minWidth: 0,
  borderRadius: theme.vars.shape.radiusMd,
  border: 1,
  borderColor: 'role.border',
  bgcolor: 'role.surface',
});

export function SecurityPanel({ title, testId, children }: SecurityPanelProps): ReactNode {
  return (
    <Box component="section" sx={panelSx} data-testid={testId} aria-label={title}>
      <Typography variant="headingSmall" component="h2">
        {title}
      </Typography>
      {children}
    </Box>
  );
}
