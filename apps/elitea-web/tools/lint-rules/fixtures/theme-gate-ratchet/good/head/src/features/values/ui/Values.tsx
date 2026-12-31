import { Box, Paper, Typography } from '@mui/material';

import { focusRingSx } from '@/shared/brand/focusRing';
import { monoFontFamily } from '@/shared/brand/typeScale';

export const oldSx = { fontWeight: 600 };

export const Values = () => (
  <Paper elevation={0}>
    <Typography variant="labelStrong">Label</Typography>
    <Box
      sx={(theme) => ({
        lineHeight: 1,
        letterSpacing: 0,
        fontFamily: monoFontFamily(theme),
        transition: `opacity ${theme.vars.brandMotion.fast}`,
        boxShadow: theme.vars.palette.boxShadow.default,
        '&:focus-visible': focusRingSx(theme),
        '&[data-over]': { outline: '2px dashed', boxShadow: 'inset 2px 0 0 0' },
        '& input:-webkit-autofill': { transition: 'background-color 5000s ease-in-out 0s' },
        [theme.breakpoints.down('md')]: { display: 'none' },
      })}
    />
  </Paper>
);
