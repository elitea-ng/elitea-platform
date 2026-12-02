/**
 * Port of EliteaUI `features/chat/ui/sub-agent-section/SubAgentAccordion.jsx`.
 *
 * One collapsible group for one sub-agent instance: a pill summary with the
 * header icon and the breadcrumb label, collapsed by default, a
 * left-to-right shimmer plus a spinner while the instance runs, and no
 * shimmer while it is `paused`. Callers opt into `defaultExpanded` (the
 * approval buckets do); after mount the reader owns the state. `transparent`
 * drops the accordion's own surface so only the wrapped card carries styling.
 */
import type { ReactNode, SyntheticEvent } from 'react';
import { useCallback, useState } from 'react';

import Box from '@mui/material/Box';
import CircularProgress from '@mui/material/CircularProgress';
import type { Theme } from '@mui/material/styles';
import { useTheme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { StyledAccordion } from '@/shared/ui/StyledAccordion';
import { StyledAccordionDetails } from '@/shared/ui/StyledAccordionDetails';
import { StyledAccordionSummary } from '@/shared/ui/StyledAccordionSummary';
import { ArrowRightIcon } from '@/shared/ui/icons/arrow-right-icon';

import type { SubAgentTool } from './subAgentIcon.helpers';
import { resolveSubAgentIcon } from './subAgentIcon.helpers';

/** @public Props for `SubAgentAccordion` — the reference's own prop set. */
export interface SubAgentAccordionProps {
  readonly name: string;
  /** Breadcrumb label (`Parent (1) ▸ Sub`); falls back to `name`. */
  readonly label?: string | undefined;
  readonly tools?: readonly SubAgentTool[] | undefined;
  readonly agentType?: string | undefined;
  readonly running?: boolean;
  readonly paused?: boolean;
  readonly defaultExpanded?: boolean;
  readonly transparent?: boolean;
  readonly children?: ReactNode;
}

const styles = {
  accordion: (theme: Theme) => ({
    width: '100%',
    pb: 1,
    borderBottom: `1px solid ${theme.vars.palette.role.border}`,
    '&.Mui-expanded': { margin: 0 },
    '& .MuiAccordion-heading': { display: 'inline-block' },
  }),
  transparent: {
    backgroundColor: 'transparent',
    backgroundImage: 'none',
    border: 'none',
    boxShadow: 'none',
  },
  summary: (theme: Theme) => ({
    width: 'auto',
    borderRadius: theme.vars.shape.radiusPill,
    minHeight: '1.5rem',
    '&.Mui-expanded': { minHeight: '1.5rem' },
    px: 1,
    py: 0.5,
    backgroundColor: theme.vars.palette.role.surface,
    border: `1px solid ${theme.vars.palette.role.border}`,
    transition: 'background-color 120ms ease, border-color 120ms ease',
    '&:hover': {
      backgroundColor: theme.vars.palette.role.hover,
      borderColor: theme.vars.palette.role.borderStrong,
    },
  }),
  summaryContent: { display: 'flex', flexDirection: 'row', alignItems: 'center', gap: 1 },
  label: (theme: Theme) => ({ color: theme.vars.palette.role.text, fontWeight: 600, whiteSpace: 'nowrap' }),
  labelRunning: (theme: Theme) => ({
    fontWeight: 600,
    whiteSpace: 'nowrap',
    // A flat opacity pulse, not a gradient shimmer (brand guide v3: flat UI);
    // removed under prefers-reduced-motion like every brand animation.
    color: theme.vars.palette.role.text,
    animation: 'subAgentNamePulse 1.8s ease-in-out infinite',
    '@keyframes subAgentNamePulse': {
      '0%, 100%': { opacity: 1 },
      '50%': { opacity: 0.55 },
    },
    '@media (prefers-reduced-motion: reduce)': { animation: 'none' },
  }),
  spinner: (theme: Theme) => ({ color: theme.vars.palette.role.primary, flexShrink: 0 }),
  details: (theme: Theme) => ({
    pt: 1,
    pb: 1,
    pl: 2,
    pr: 1,
    ml: 1,
    mt: 1,
    borderLeft: `2px solid ${theme.vars.palette.role.border}`,
    gap: 1.5,
    boxSizing: 'border-box',
    display: 'flex',
    flexDirection: 'column',
  }),
} as const;

export function SubAgentAccordion({
  name,
  label,
  tools,
  agentType,
  running = false,
  paused = false,
  defaultExpanded = false,
  transparent = false,
  children,
}: SubAgentAccordionProps): ReactNode {
  const theme = useTheme();
  const [expanded, setExpanded] = useState(defaultExpanded);
  const onChange = useCallback((_event: SyntheticEvent, value: boolean) => setExpanded(value), []);
  const shimmer = running && !paused;
  const icon = resolveSubAgentIcon(name, tools, theme, agentType);
  const Icon = icon?.component;

  return (
    <StyledAccordion
      expanded={expanded}
      onChange={onChange}
      sx={[styles.accordion, transparent && styles.transparent]}
      slotProps={{ transition: { unmountOnExit: true } }}
    >
      <StyledAccordionSummary
        data-testid={`chat-answer-nested-agent-accordion-summary-${name}`}
        expandIcon={<ArrowRightIcon style={{ width: '1rem', height: '1rem' }} />}
        showMode="left"
        sx={styles.summary}
      >
        <Box sx={styles.summaryContent}>
          {Icon && <Box sx={icon.sx}><Icon /></Box>}
          <Typography variant="bodySmall" sx={shimmer ? styles.labelRunning : styles.label}>
            {label || name}
          </Typography>
          {shimmer && <CircularProgress size={12} thickness={5} sx={styles.spinner} />}
        </Box>
      </StyledAccordionSummary>
      <StyledAccordionDetails data-testid={`chat-answer-nested-agent-accordion-details-${name}`} sx={styles.details}>
        {children}
      </StyledAccordionDetails>
    </StyledAccordion>
  );
}
