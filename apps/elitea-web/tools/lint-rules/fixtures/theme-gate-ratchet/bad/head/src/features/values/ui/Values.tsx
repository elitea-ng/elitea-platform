import { Box, Paper } from '@mui/material';

export const Values = () => (
  <Paper elevation={8}>
    <Box
      sx={{
        fontWeight: 600,
        lineHeight: 1.5,
        letterSpacing: '0.04em',
        textTransform: 'uppercase',
        fontFamily: 'monospace',
        transition: 'opacity 120ms',
        '&:focus-visible': { outline: '2px solid' },
        '@media (max-width: 900px)': { display: 'none' },
      }}
    />
  </Paper>
);
