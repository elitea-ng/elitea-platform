import type { Theme } from '@mui/material/styles';

export const calmOuterAccordionSlotSx = {
  accordion: (theme: Theme) => ({
    backgroundColor: 'transparent',
    backgroundImage: 'none',
    boxShadow: 'none',
    border: 'none',
    '&:before': { display: 'none' },
    '& .MuiAccordionSummary-root': {
      minHeight: 28,
      px: 0,
      py: 0.5,
      color: theme.vars.palette.role.textMuted,
      textTransform: 'none',
    },
    '& .MuiAccordionDetails-root': {
      px: 0,
      pt: 0.5,
      pb: 1,
    },
  }),
};

export const calmTimelineRailSx = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: 0.5,
  pl: 1.5,
  ml: 0.5,
  borderLeft: `1px solid ${theme.vars.palette.role.border}`,
});

export const calmStepRowSx = (theme: Theme) => ({
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'space-between',
  gap: 1,
  px: 1,
  py: 0.5,
  borderRadius: theme.vars.shape.radiusSm,
  border: `1px solid ${theme.vars.palette.role.border}`,
  backgroundColor: theme.vars.palette.role.surface,
  cursor: 'pointer',
  minWidth: 0,
  transition: 'background-color 120ms ease, border-color 120ms ease',
  '&:hover': {
    backgroundColor: theme.vars.palette.role.hover,
    borderColor: theme.vars.palette.role.borderStrong,
  },
});

export const calmBracketGroupSx = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: 0.5,
  p: 1,
  borderRadius: theme.vars.shape.radiusMd,
  border: `1px solid ${theme.vars.palette.role.border}`,
  backgroundColor: theme.vars.palette.role.elevated,
});

export const calmGroupHeaderSx = (theme: Theme) => ({
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'space-between',
  gap: 1,
  color: theme.vars.palette.role.textMuted,
});

export const calmLinkTextSx = (theme: Theme) => ({
  color: theme.vars.palette.role.primary,
  cursor: 'pointer',
  flexShrink: 0,
  fontWeight: 500,
  '&:hover': {
    textDecoration: 'underline',
  },
});

export const calmPlainPreSx = (theme: Theme) => ({
  m: 0,
  px: 1.5,
  py: 1,
  borderRadius: theme.vars.shape.radiusSm,
  border: `1px solid ${theme.vars.palette.role.border}`,
  backgroundColor: theme.vars.palette.role.codeBg,
  color: theme.vars.palette.role.textMuted,
  fontFamily: theme.typography.fontFamily,
  fontSize: theme.typography.bodySmall.fontSize,
  whiteSpace: 'pre-wrap' as const,
  wordBreak: 'break-word' as const,
  maxHeight: 280,
  overflowY: 'auto' as const,
});
