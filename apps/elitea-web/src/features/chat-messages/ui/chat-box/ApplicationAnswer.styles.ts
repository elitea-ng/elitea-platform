import type { SxProps, Theme } from '@mui/material/styles';

import { replyActionsRevealSx } from './ReplyActionButton';

/** Outer vertical stack for an assistant answer turn (plus swarm-child indentation). */
export function answerRootSx(isSwarmChild: boolean): SxProps<Theme> {
  return (theme: Theme) => ({
    display: 'flex',
    flexDirection: 'column',
    alignItems: 'flex-start',
    alignSelf: 'stretch',
    width: '100%',
    // The gap between turns is the list's (`ChatMessageList`), not padding here.
    gap: 1,
    ...replyActionsRevealSx,
    ...(isSwarmChild
      ? {
          ml: 6,
          pl: 2,
          pr: 2,
          py: 1,
          borderLeft: '3px solid',
          borderColor: theme.vars.palette.role.primary,
          backgroundColor: theme.vars.palette.role.surface,
          borderTopRightRadius: theme.vars.shape.radiusMd,
          borderBottomRightRadius: theme.vars.shape.radiusMd,
        }
      : {}),
  });
}

/**
 * Custom-styled reply surface matching EliteaUI's elevated answer card while
 * honoring ADR-0062 semantic roles and Paper/Ink surface contrast.
 */
export function answerSurfaceSx(hasTopGap: boolean): SxProps<Theme> {
  return (theme: Theme) => ({
    width: '100%',
    maxWidth: '100%',
    boxSizing: 'border-box',
    position: 'relative',
    display: 'flex',
    flexDirection: 'column',
    gap: 1,
    paddingX: 2,
    paddingY: 1.5,
    marginTop: hasTopGap ? 0.5 : 0,
    borderRadius: theme.vars.shape.radiusMd,
    backgroundColor: theme.vars.palette.role.surface,
    border: `1px solid ${theme.vars.palette.role.border}`,
    boxShadow: theme.vars.palette.boxShadow.aiAnswer,
    color: theme.vars.palette.role.text,
    '& p:first-of-type': { marginTop: 0 },
    '& p:last-child': { marginBottom: 0 },
  });
}

/** Pill badge identifying a swarm sub-agent reply author. */
export const swarmAgentBadgeSx: SxProps<Theme> = (theme) => ({
  display: 'inline-flex',
  alignItems: 'center',
  px: 1,
  py: 0.5,
  borderRadius: theme.vars.shape.radiusPill,
  backgroundColor: theme.vars.palette.role.selected,
  border: `1px solid ${theme.vars.palette.role.border}`,
  color: theme.vars.palette.role.primary,
});

/** Accordion framing for settled swarm-child summaries. */
export const swarmAccordionSlotSx = {
  accordion: (theme: Theme) => ({
    width: '100%',
    backgroundColor: theme.vars.palette.role.surface,
    border: `1px solid ${theme.vars.palette.role.border}`,
    borderRadius: theme.vars.shape.radiusMd,
  }),
  summary: {
    px: 1.5,
    py: 0.5,
  },
  details: {
    px: 1.5,
    pb: 1.5,
  },
} as const;

/** Thinking-steps accordion framing: pill summary + timeline-bordered details rail. */
export const thinkingSlotSx = {
  root: { width: '100%' },
  accordion: (theme: Theme) => ({
    background: 'transparent',
    width: '100%',
    borderBottom: `1px solid ${theme.vars.palette.role.border}`,
    pb: 1,
    '&.Mui-expanded': { margin: 0 },
    '& .MuiAccordion-heading': { display: 'inline-block' },
  }),
  summary: (theme: Theme) => ({
    width: 'auto',
    minHeight: '1.75rem',
    borderRadius: theme.vars.shape.radiusPill,
    px: 1.5,
    py: 0.5,
    backgroundColor: theme.vars.palette.role.surface,
    border: `1px solid ${theme.vars.palette.role.border}`,
    transition: 'background-color 120ms ease, border-color 120ms ease',
    '&:hover': {
      backgroundColor: theme.vars.palette.role.hover,
      borderColor: theme.vars.palette.role.borderStrong,
    },
  }),
  title: (theme: Theme) => ({
    color: theme.vars.palette.role.textMuted,
    fontWeight: 500,
  }),
  details: (theme: Theme) => ({
    pt: 1,
    pb: 1,
    pl: 2,
    pr: 1,
    ml: 1.5,
    mt: 1,
    borderLeft: `2px solid ${theme.vars.palette.role.border}`,
    display: 'flex',
    flexDirection: 'column',
    gap: 1,
    boxSizing: 'border-box',
  }),
} as const;
