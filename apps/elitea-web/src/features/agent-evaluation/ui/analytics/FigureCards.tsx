/** The cards at the top of the Costs and the Tokens tab: one figure each. */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

export interface FigureCard {
  readonly key: string;
  readonly label: string;
  readonly value: string;
}

const listSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', gap: 1.5, margin: 0 };
const cardSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: 0.5,
  flex: '1 1 10rem',
  minWidth: 0,
  padding: 2,
  border: `0.0625rem solid ${theme.vars.palette.role.border}`,
  borderRadius: theme.vars.shape.radiusMd,
});
const labelSx: SxProps<Theme> = { color: 'role.textMuted' };
const valueSx: SxProps<Theme> = { color: 'role.text', margin: 0 };

export function FigureCards({ cards, testId }: { readonly cards: readonly FigureCard[]; readonly testId: string }): ReactNode {
  return (
    <Box component="dl" sx={listSx} data-testid={testId}>
      {cards.map((card) => (
        <Box key={card.key} sx={cardSx} data-testid={`${testId}-${card.key}`}>
          <Typography component="dt" variant="bodySmall" sx={labelSx}>
            {card.label}
          </Typography>
          <Typography component="dd" variant="labelMedium" sx={valueSx}>
            {card.value}
          </Typography>
        </Box>
      ))}
    </Box>
  );
}
