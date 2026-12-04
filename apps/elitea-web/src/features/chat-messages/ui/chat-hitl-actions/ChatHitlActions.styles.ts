import type { SxProps, Theme } from '@mui/material/styles';

export const containerSx: SxProps<Theme> = (theme) => ({
  width: '100%',
  boxSizing: 'border-box',
  display: 'flex',
  flexDirection: 'column',
  p: 2,
  gap: 1.5,
  borderRadius: theme.vars.shape.radiusMd,
  backgroundColor: theme.vars.palette.role.elevated,
  border: `1px solid ${theme.vars.palette.role.border}`,
  boxShadow: theme.vars.palette.boxShadow.aiAnswer,
  alignItems: 'flex-start',
});

export const clarifyingContainerSx: SxProps<Theme> = {
  width: '100%',
  display: 'flex',
  flexDirection: 'column',
  gap: 1.5,
  alignItems: 'flex-start',
};

export const sensitiveContainerSx: SxProps<Theme> = (theme) => ({
  width: '100%',
  boxSizing: 'border-box',
  display: 'flex',
  flexDirection: 'column',
  p: 2,
  gap: 1.5,
  borderRadius: theme.vars.shape.radiusMd,
  backgroundColor: theme.vars.palette.role.elevated,
  border: `1px solid ${theme.vars.palette.role.warning}`,
  borderLeft: `3px solid ${theme.vars.palette.role.warning}`,
  boxShadow: theme.vars.palette.boxShadow.aiAnswer,
  alignItems: 'flex-start',
});

export const sensitiveTitleSx: SxProps<Theme> = (theme) => ({
  color: theme.vars.palette.role.warning,
});

export const sensitiveActionBlockSx: SxProps<Theme> = (theme) => ({
  width: '100%',
  boxSizing: 'border-box',
  display: 'flex',
  flexDirection: 'column',
  gap: 0.5,
  px: 1.5,
  py: 1,
  borderRadius: theme.vars.shape.radiusSm,
  backgroundColor: theme.vars.palette.role.surface,
  border: `1px solid ${theme.vars.palette.role.border}`,
});

export const secondaryTextSx: SxProps<Theme> = (theme) => ({ color: theme.vars.palette.role.textMuted });
export const primaryTextSx: SxProps<Theme> = (theme) => ({ color: theme.vars.palette.role.text });
export const sensitivePolicySx: SxProps<Theme> = (theme) => ({
  color: theme.vars.palette.role.textMuted,
  fontStyle: 'italic',
});
export const messageSx: SxProps<Theme> = (theme) => ({
  color: theme.vars.palette.role.text,
  width: '100%',
  '& p:first-of-type': { marginTop: 0 },
  '& p:last-child': { marginBottom: 0 },
});
export const buttonContainerSx: SxProps<Theme> = {
  display: 'flex',
  gap: 1,
  alignItems: 'center',
  flexWrap: 'wrap',
  pt: 0.5,
};

export const paramsWrapperSx: SxProps<Theme> = (theme) => ({
  width: '100%',
  boxSizing: 'border-box',
  borderRadius: theme.vars.shape.radiusSm,
  border: `1px solid ${theme.vars.palette.role.border}`,
  backgroundColor: theme.vars.palette.role.surface,
  overflow: 'hidden',
});

export const paramsHeaderSx: SxProps<Theme> = (theme) => ({
  width: '100%',
  border: 'none',
  textAlign: 'left',
  font: 'inherit',
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'space-between',
  px: 1.5,
  py: 1,
  cursor: 'pointer',
  userSelect: 'none',
  backgroundColor: theme.vars.palette.role.surface,
  transition: 'background-color 120ms ease',
  '&:hover': { backgroundColor: theme.vars.palette.role.hover },
});

export const paramListSx: SxProps<Theme> = (theme) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: 0.5,
  px: 1.5,
  py: 1,
  borderTop: `1px solid ${theme.vars.palette.role.border}`,
});

export const paramRowSx: SxProps<Theme> = { display: 'flex', gap: 1, alignItems: 'flex-start' };
export const paramKeySx: SxProps<Theme> = (theme) => ({
  fontWeight: 600,
  color: theme.vars.palette.role.textMuted,
  flexShrink: 0,
});
export const paramValueSx: SxProps<Theme> = (theme) => ({
  fontWeight: 400,
  fontFamily: theme.typography.fontFamilyMono,
  color: theme.vars.palette.role.text,
  wordBreak: 'break-word',
});
