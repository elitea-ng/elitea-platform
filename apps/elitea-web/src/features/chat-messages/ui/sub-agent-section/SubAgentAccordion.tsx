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
import { t } from '@/shared/i18n';

import { useTranscriptViewer } from '../../model/transcriptViewerContext';
import type { SubAgentTool } from './subAgentIcon.helpers';
import { resolveSubAgentIcon } from './subAgentIcon.helpers';

export type DelegationMode = 'subagent' | 'saved_agent' | 'saved_pipeline' | 'message_from';

/** @public Props for `SubAgentAccordion` — extended with calm v3 delegation props. */
export interface SubAgentAccordionProps {
  readonly name: string;
  /** Breadcrumb label (`Parent (1) ▸ Sub`); falls back to `name`. */
  readonly label?: string | undefined;
  readonly tools?: readonly SubAgentTool[] | undefined;
  readonly agentType?: string | undefined;
  readonly instanceKey?: string | undefined;
  readonly delegationMode?: DelegationMode | undefined;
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
  spinner: (theme: Theme) => ({ color: theme.vars.palette.role.signal, flexShrink: 0 }),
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
  outerRow: (theme: Theme) => ({
    display: 'flex',
    alignItems: 'flex-start',
    gap: 1,
    width: '100%',
    borderBottom: `1px solid ${theme.vars.palette.role.border}`,
    pb: 0.5,
  }),
  outerRowTransparent: {
    borderBottom: 'none',
    pb: 0,
  },
  delegationPrefix: (theme: Theme) => ({
    color: theme.vars.palette.role.textMuted,
    whiteSpace: 'nowrap',
    pt: 0.5,
    flexShrink: 0,
  }),
  transcriptPillButton: (theme: Theme) => ({
    ml: 'auto',
    mt: 0.5,
    px: 1,
    py: 0,
    borderRadius: theme.vars.shape.radiusPill,
    border: `1px solid ${theme.vars.palette.role.border}`,
    backgroundColor: theme.vars.palette.role.surface,
    color: theme.vars.palette.role.primary,
    cursor: 'pointer',
    flexShrink: 0,
    fontFamily: theme.typography.fontFamily,
    fontSize: theme.typography.labelSmall.fontSize,
    fontWeight: 500,
    lineHeight: 1.6,
    '&:hover': {
      backgroundColor: theme.vars.palette.role.hover,
      borderColor: theme.vars.palette.role.borderStrong,
    },
  }),
  openFullTranscriptBtn: (theme: Theme) => ({
    alignSelf: 'flex-start',
    border: 'none',
    background: 'transparent',
    p: 0,
    color: theme.vars.palette.role.primary,
    cursor: 'pointer',
    fontFamily: theme.typography.fontFamily,
    fontSize: theme.typography.labelSmall.fontSize,
    fontWeight: 500,
    '&:hover': {
      textDecoration: 'underline',
    },
  }),
} as const;

function resolveDelegationLabel(mode: DelegationMode | undefined, agentType: string | undefined): string {
  const effective: DelegationMode =
    mode ?? (agentType === 'pipeline' ? 'saved_pipeline' : agentType === 'application' ? 'saved_agent' : 'subagent');
  switch (effective) {
    case 'saved_pipeline':
      return t('features.chatMessages.delegation.savedPipeline', 'Calling saved pipeline:');
    case 'saved_agent':
      return t('features.chatMessages.delegation.savedAgent', 'Calling saved agent:');
    case 'message_from':
      return t('features.chatMessages.delegation.messageFrom', 'Message from:');
    case 'subagent':
    default:
      return t('features.chatMessages.delegation.subagent', 'Spawning subagent:');
  }
}

export function SubAgentAccordion({
  name,
  label,
  tools,
  agentType,
  instanceKey,
  delegationMode,
  running = false,
  paused = false,
  defaultExpanded = false,
  transparent = false,
  children,
}: SubAgentAccordionProps): ReactNode {
  const theme = useTheme();
  const viewer = useTranscriptViewer();
  const [expanded, setExpanded] = useState(defaultExpanded);
  const onChange = useCallback((_event: SyntheticEvent, value: boolean) => setExpanded(value), []);
  const shimmer = running && !paused;
  const icon = resolveSubAgentIcon(name, tools, theme, agentType);
  const Icon = icon?.component;
  const targetRunId = instanceKey ? (viewer?.getRun(instanceKey) ? instanceKey : undefined) : undefined;
  const handleOpenTranscript = useCallback(() => {
    if (targetRunId && viewer) {
      viewer.openRun(targetRunId);
    }
  }, [targetRunId, viewer]);
  const delegationLabel = resolveDelegationLabel(delegationMode, agentType);

  return (
    <Box sx={[styles.outerRow, transparent && styles.outerRowTransparent]}>
      <Typography variant="labelSmall" component="span" sx={styles.delegationPrefix}>
        {delegationLabel}
      </Typography>
      <StyledAccordion
        expanded={expanded}
        onChange={onChange}
        sx={[styles.accordion, { flex: 1, minWidth: 0, borderBottom: 'none', pb: 0 }, transparent && styles.transparent]}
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
          {targetRunId && (
            <Box
              component="button"
              type="button"
              data-testid="chat-subagent-open-transcript"
              onClick={handleOpenTranscript}
              sx={styles.openFullTranscriptBtn}
            >
              {t('features.chatMessages.openFullTranscript', 'Open full transcript →')}
            </Box>
          )}
        </StyledAccordionDetails>
      </StyledAccordion>
      {targetRunId && (
        <Box
          component="button"
          type="button"
          aria-label={t('features.chatMessages.openTranscriptAria', 'Open transcript for {{name}}', { name: label || name })}
          data-testid="chat-subagent-open-transcript-pill"
          onClick={handleOpenTranscript}
          sx={styles.transcriptPillButton}
        >
          ↗
        </Box>
      )}
    </Box>
  );
}
