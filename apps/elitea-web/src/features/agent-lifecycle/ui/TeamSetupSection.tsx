import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

export interface TeamSetupSectionProps {
  readonly title: string;
  readonly hint?: string | undefined;
  readonly testId: string;
  readonly children: ReactNode;
}

/** One block of the team setup step: a heading, a line of what it is for, and its rows. */
export function TeamSetupSection({ title, hint, testId, children }: TeamSetupSectionProps): ReactNode {
  return (
    <Box component="section" aria-label={title} data-testid={testId} sx={sectionSx}>
      <Typography component="h3" variant="headingSmall" sx={titleSx}>
        {title}
      </Typography>
      {hint !== undefined && (
        <Typography variant="bodySmall" sx={mutedSx}>
          {hint}
        </Typography>
      )}
      {children}
    </Box>
  );
}

export const mutedSx: SxProps<Theme> = { color: 'role.textMuted', overflowWrap: 'anywhere' };
const titleSx: SxProps<Theme> = { m: 0, color: 'role.text' };
const sectionSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: theme.spacing(1),
  padding: theme.spacing(1.5),
  minWidth: 0,
  border: `1px solid ${theme.vars.palette.role.border}`,
  borderRadius: theme.vars.shape.radiusMd,
  backgroundColor: theme.vars.palette.role.surface,
});
