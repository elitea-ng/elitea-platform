import type { Theme } from '@mui/material/styles';

export const calmOuterAccordionSlotSx = {
  accordion: {
    backgroundColor: 'transparent',
    backgroundImage: 'none',
    boxShadow: 'none',
    border: 'none',
    '&:before': { display: 'none' },
  },
  summary: (theme: Theme) => ({
    width: 'fit-content',
    display: 'inline-flex',
    alignItems: 'center',
    gap: 1,
    minHeight: 28,
    '&.Mui-expanded': { minHeight: 28 },
    px: 1.5,
    py: 0.5,
    borderRadius: theme.vars.shape.radiusSm,
    backgroundColor: theme.vars.palette.role.surface,
    border: `1px solid ${theme.vars.palette.role.border}`,
    color: theme.vars.palette.role.text,
    transition: 'background-color 120ms ease, border-color 120ms ease',
    '&:hover': {
      backgroundColor: theme.vars.palette.role.hover,
      borderColor: theme.vars.palette.role.borderStrong,
    },
  }),
  title: (theme: Theme) => ({
    color: theme.vars.palette.role.text,
    fontWeight: 500,
    fontVariantNumeric: 'tabular-nums',
  }),
  details: {
    px: 0,
    pt: 1,
    pb: 1,
  },
};

export const calmTimelineRailSx = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: 0.5,
  pl: 1.5,
  ml: 1,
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
  border: '1px solid transparent',
  backgroundColor: 'transparent',
  cursor: 'pointer',
  minWidth: 0,
  transition: 'background-color 120ms ease, border-color 120ms ease',
  '&:hover': {
    backgroundColor: theme.vars.palette.role.hover,
  },
});

export const calmBracketGroupSx = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: 1,
  my: 0.5,
  pl: 1.5,
  pr: 1.5,
  py: 1,
  borderLeft: `2px solid color-mix(in srgb, ${theme.vars.palette.role.signal} 45%, ${theme.vars.palette.role.border})`,
  backgroundColor: `color-mix(in srgb, ${theme.vars.palette.role.surface} 55%, transparent)`,
  borderTopLeftRadius: 0,
  borderBottomLeftRadius: 0,
  borderTopRightRadius: theme.vars.shape.radiusMd,
  borderBottomRightRadius: theme.vars.shape.radiusMd,
});

export const calmGroupHeaderSx = (theme: Theme) => ({
  display: 'flex',
  alignItems: 'center',
  gap: 1,
  color: theme.vars.palette.role.signal,
});

export const calmPlainThoughtBodySx = (theme: Theme) => ({
  mt: 0.5,
  ml: 2,
  pb: 1,
  color: theme.vars.palette.role.textMuted,
  fontFamily: theme.typography.fontFamily,
  fontSize: theme.typography.bodySmall.fontSize,
  lineHeight: 1.6,
  whiteSpace: 'pre-wrap' as const,
  wordBreak: 'break-word' as const,
  maxHeight: 280,
  overflowY: 'auto' as const,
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
