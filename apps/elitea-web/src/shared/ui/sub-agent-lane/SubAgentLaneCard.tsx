/**
 * One sub-agent lane (issue 1924): the row a `spawn_agent` child gets, with
 * its avatar, name, "Subagent" badge, steps and tokens, status, and, opened,
 * its own items and its report. Open while the child runs; once it settled,
 * the person's choice.
 *
 * The ONE lane both hosts draw: the desktop workspace transcript
 * (`features/workspace`'s `SubAgentLanes`, a local or cloud child under its
 * tool row) and the cloud chat answer (`features/chat-messages`'
 * `CloudSubAgents`). The host renders the lane's items (its tool row
 * differs) and its avatar (`AgentAvatar` lives in a feature); the header,
 * the strings and the report are this file's, under one set of keys.
 *
 * Every text here is untrusted model or tool output: React renders it as text.
 */
import { useState, type ReactNode } from 'react';

import ChevronRightIcon from '@mui/icons-material/ChevronRight';
import ExpandMoreIcon from '@mui/icons-material/ExpandMore';
import Box from '@mui/material/Box';
import ButtonBase from '@mui/material/ButtonBase';
import CircularProgress from '@mui/material/CircularProgress';
import Collapse from '@mui/material/Collapse';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

/** A lane's status (`ChildStatus` of the runtime). */
type SubAgentLaneStatus = 'running' | 'completed' | 'failed' | 'budget_exhausted' | 'cancelled';

/** What the lane's header and report show; both hosts' lanes have this shape. */
interface SubAgentLaneSummary {
  readonly agentId: string;
  readonly ordinal: number;
  readonly label?: string | undefined;
  /** The spawn profile's name; absent when it named none. */
  readonly displayName?: string | undefined;
  /** A cloud child (ADR-0050 decision 4): the lane says it is a temporary participant. */
  readonly temporary?: boolean | undefined;
  readonly status: SubAgentLaneStatus;
  readonly steps?: number | undefined;
  readonly inputTokens?: number | undefined;
  readonly outputTokens?: number | undefined;
  /** Its final report (or the text it had when it stopped). */
  readonly result?: string | undefined;
}

/**
 * Where the lane sits: `transcript` under a tool row of the workspace
 * transcript (indented, a solid rule), `answer` under a cloud chat answer's
 * thinking (a dashed rule). Each keeps its own test ids.
 */
type SubAgentLaneVariant = 'transcript' | 'answer';

export interface SubAgentLaneCardProps {
  readonly lane: SubAgentLaneSummary;
  readonly variant: SubAgentLaneVariant;
  /** The host's avatar for the lane; absent draws none. */
  readonly avatar?: ReactNode;
  /** Optional handler to open the subagent's full transcript in the viewer pane. */
  readonly onOpenTranscript?: (() => void) | undefined;
  /** Optional override test id for the open-transcript pill button. */
  readonly openTranscriptTestId?: string | undefined;
  /** The lane's own tool rows and text, in order, as the host renders them. */
  readonly children?: ReactNode;
}

function statusLabel(status: SubAgentLaneStatus): string {
  switch (status) {
    case 'running':
      return t('shared.ui.subAgentLane.running', 'Running');
    case 'completed':
      return t('shared.ui.subAgentLane.completed', 'Done');
    case 'failed':
      return t('shared.ui.subAgentLane.failed', 'Failed');
    case 'budget_exhausted':
      return t('shared.ui.subAgentLane.budgetExhausted', 'Out of budget');
    case 'cancelled':
      return t('shared.ui.subAgentLane.cancelled', 'Stopped');
  }
}

/** The profile's name (else "Sub-agent n"), and the spawn's label when it says something else. */
function subAgentLaneTitle(lane: SubAgentLaneSummary): string {
  const name = lane.displayName ?? t('shared.ui.subAgentLane.title', 'Sub-agent {{n}}', { n: lane.ordinal });
  return lane.label === undefined || lane.label === lane.displayName ? name : `${name} · ${lane.label}`;
}

function usage(lane: SubAgentLaneSummary): string | null {
  if (lane.steps === undefined) return null;
  const tokens = ((lane.inputTokens ?? 0) + (lane.outputTokens ?? 0)).toLocaleString();
  if (lane.steps === 1) {
    return t('shared.ui.subAgentLane.usageSingle', '1 step · {{tokens}} tokens', { tokens });
  }
  return t('shared.ui.subAgentLane.usage', '{{steps}} steps · {{tokens}} tokens', {
    steps: lane.steps,
    tokens,
  });
}

const TEST_IDS: Readonly<Record<SubAgentLaneVariant, { readonly prefix: string; readonly root: string }>> = {
  transcript: { prefix: 'subagent', root: 'subagent-lane' },
  answer: { prefix: 'cloud-subagent', root: 'cloud-subagent' },
};

const rootSx = (variant: SubAgentLaneVariant) => (theme: Theme) =>
  variant === 'transcript'
    ? { marginLeft: 3, paddingLeft: 1, borderLeft: `2px solid ${theme.vars.palette.divider}`, minWidth: 0, maxWidth: '100%' }
    : { py: 0.5, minWidth: 0, maxWidth: '100%' };

const headerSx = (theme: Theme) => ({
  display: 'flex',
  alignItems: 'center',
  gap: 1,
  width: '100%',
  paddingX: 0.5,
  paddingY: 0.25,
  borderRadius: theme.vars.shape.radiusSm,
  '&:hover': { background: theme.vars.palette.background.button.drawerMenu.hover },
});

const answerRowSx = {
  display: 'flex',
  alignItems: 'center',
  flexWrap: 'wrap' as const,
  gap: 1,
  width: '100%',
  minWidth: 0,
};

const answerPrefixSx = (theme: Theme) => ({
  color: theme.vars.palette.role.textMuted,
  whiteSpace: 'nowrap',
  flexShrink: 0,
});

const answerPillGroupSx = (theme: Theme) => ({
  display: 'inline-flex',
  alignItems: 'center',
  gap: 0.5,
  minHeight: '1.5rem',
  maxWidth: '100%',
  minWidth: 0,
  px: 1,
  py: 0.5,
  borderRadius: theme.vars.shape.radiusSm,
  border: `1px solid ${theme.vars.palette.role.border}`,
  backgroundColor: theme.vars.palette.role.selected,
  color: theme.vars.palette.role.signal,
  transition: 'background-color 120ms ease, border-color 120ms ease',
  '&:hover': {
    backgroundColor: theme.vars.palette.role.hover,
    borderColor: theme.vars.palette.role.primary,
  },
});

const answerChipSx = {
  display: 'inline-flex',
  alignItems: 'center',
  gap: 1,
  minWidth: 0,
  maxWidth: '100%',
  p: 0,
  color: 'inherit',
};

const answerDotSx = (status: SubAgentLaneStatus) => (theme: Theme) => ({
  width: '0.375rem',
  height: '0.375rem',
  borderRadius: theme.vars.shape.radiusPill,
  flexShrink: 0,
  backgroundColor:
    status === 'running'
      ? theme.vars.palette.role.signal
      : status === 'failed' || status === 'budget_exhausted' || status === 'cancelled'
        ? theme.vars.palette.role.danger
        : theme.vars.palette.role.success,
});

const openTranscriptPillSx = (theme: Theme) => ({
  border: 'none',
  backgroundColor: 'transparent',
  px: 0.5,
  py: 0,
  color: theme.vars.palette.role.signal,
  cursor: 'pointer',
  flexShrink: 0,
  fontFamily: theme.typography.fontFamily,
  fontSize: theme.typography.labelSmall.fontSize,
  fontWeight: 600,
  lineHeight: 1,
  '&:hover': {
    color: theme.vars.palette.role.primaryText,
  },
});

const badgeSx = (theme: Theme) => ({
  flexShrink: 0,
  paddingX: 0.5,
  borderRadius: theme.vars.shape.radiusSm,
  border: `1px dashed ${theme.vars.palette.divider}`,
  color: theme.vars.palette.text.secondary,
});

const answerBodySx = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: 0.5,
  mt: 1,
  ml: 1,
  pl: 1.5,
  borderLeft: `1px solid ${theme.vars.palette.role.border}`,
});

const resultSx = (theme: Theme) => ({
  whiteSpace: 'pre-wrap' as const,
  overflowWrap: 'anywhere' as const,
  margin: 0,
  padding: 1,
  fontFamily: theme.typography.fontFamilyMono,
  color: theme.vars.palette.text.secondary,
});

const nameSx = { flex: 1, minWidth: 0, textAlign: 'left', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' } as const;

interface LaneHeaderProps {
  readonly lane: SubAgentLaneSummary;
  readonly prefix: string;
  readonly bodyId: string;
  readonly open: boolean;
  readonly running: boolean;
  readonly spent: string | null;
  readonly title: string;
  readonly avatar?: ReactNode;
  readonly onToggle: () => void;
  readonly onOpenTranscript?: (() => void) | undefined;
  readonly openTranscriptTestId?: string | undefined;
}

function AnswerLaneHeader({
  lane,
  prefix,
  bodyId,
  open,
  running,
  spent,
  title,
  avatar,
  onToggle,
  onOpenTranscript,
  openTranscriptTestId,
}: LaneHeaderProps): ReactNode {
  return (
    <Box sx={answerRowSx}>
      <Typography variant="labelSmall" component="span" sx={answerPrefixSx}>
        {t('shared.ui.subAgentLane.spawned', 'Spawned')}
      </Typography>
      <Box sx={answerPillGroupSx}>
        <ButtonBase aria-expanded={open} aria-controls={bodyId} onClick={onToggle} sx={answerChipSx}>
          <Box aria-hidden sx={{ display: 'flex', flexShrink: 0, '& svg': { width: '0.875rem', height: '0.875rem' } }}>
            {open ? <ExpandMoreIcon /> : <ChevronRightIcon />}
          </Box>
          <Box component="span" aria-hidden sx={answerDotSx(lane.status)} />
          {avatar}
          <Typography variant="bodySmall" component="span" sx={{ fontWeight: 500, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
            {title}
          </Typography>
        </ButtonBase>
        {onOpenTranscript && (
          <Box
            component="button"
            type="button"
            data-testid={openTranscriptTestId ?? `${prefix}-open-transcript`}
            aria-label={t('shared.ui.subAgentLane.openTranscript', 'Open transcript for {{name}}', { name: title })}
            onClick={onOpenTranscript}
            sx={openTranscriptPillSx}
          >
            ↗
          </Box>
        )}
      </Box>
      {lane.temporary === true && (
        <Typography variant="labelSmall" component="span" data-testid={`${prefix}-temporary`} sx={answerPrefixSx}>
          {t('shared.ui.subAgentLane.temporary', 'Subagent')}
        </Typography>
      )}
      {spent !== null && (
        <Typography variant="labelSmall" component="span" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted, flexShrink: 0 })}>
          {spent}
        </Typography>
      )}
      <Box component="output" sx={(theme: Theme) => ({ display: 'flex', alignItems: 'center', gap: 0.5, flexShrink: 0, color: theme.vars.palette.role.textMuted })} data-testid={`${prefix}-status`}>
        {running && <CircularProgress size="0.75rem" aria-label={t('shared.ui.subAgentLane.runningAria', 'Sub-agent is running')} />}
        <Typography variant="labelSmall" component="span">
          {statusLabel(lane.status)}
        </Typography>
      </Box>
    </Box>
  );
}

function TranscriptLaneHeader({ lane, prefix, bodyId, open, running, spent, title, avatar, onToggle }: LaneHeaderProps): ReactNode {
  return (
    <ButtonBase aria-expanded={open} aria-controls={bodyId} onClick={onToggle} sx={headerSx}>
      <Box aria-hidden sx={{ display: 'flex', '& svg': { width: '1rem', height: '1rem' } }}>
        {open ? <ExpandMoreIcon /> : <ChevronRightIcon />}
      </Box>
      {avatar}
      <Typography variant="labelSmall" component="span" sx={nameSx}>
        {title}
      </Typography>
      {lane.temporary === true && (
        <Typography variant="bodySmall" component="span" data-testid={`${prefix}-temporary`} sx={badgeSx}>
          {t('shared.ui.subAgentLane.temporary', 'Subagent')}
        </Typography>
      )}
      {spent !== null && (
        <Typography variant="bodySmall" component="span" sx={(theme: Theme) => ({ color: theme.vars.palette.text.metrics, flexShrink: 0 })}>
          {spent}
        </Typography>
      )}
      <Box component="output" sx={{ display: 'flex', alignItems: 'center', gap: 0.5, flexShrink: 0 }} data-testid={`${prefix}-status`}>
        {running && <CircularProgress size="0.75rem" aria-label={t('shared.ui.subAgentLane.runningAria', 'Sub-agent is running')} />}
        <Typography variant="bodySmall" component="span">
          {statusLabel(lane.status)}
        </Typography>
      </Box>
    </ButtonBase>
  );
}

export function SubAgentLaneCard({ lane, variant, avatar, onOpenTranscript, openTranscriptTestId, children }: SubAgentLaneCardProps): ReactNode {
  const running = lane.status === 'running';
  const [chosen, setChosen] = useState<boolean | null>(null);
  const open = chosen ?? running;
  const ids = TEST_IDS[variant];
  const bodyId = `${ids.prefix}-${lane.agentId}`;
  const headerProps: LaneHeaderProps = {
    lane,
    prefix: ids.prefix,
    bodyId,
    open,
    running,
    spent: usage(lane),
    title: subAgentLaneTitle(lane),
    avatar,
    onToggle: () => setChosen(!open),
    onOpenTranscript,
    openTranscriptTestId,
  };

  return (
    <Box data-testid={ids.root} sx={rootSx(variant)}>
      {variant === 'answer' ? <AnswerLaneHeader {...headerProps} /> : <TranscriptLaneHeader {...headerProps} />}
      <Collapse in={open} unmountOnExit>
        <Box
          id={bodyId}
          sx={
            variant === 'answer'
              ? answerBodySx
              : { display: 'flex', flexDirection: 'column', gap: 0.5, marginTop: 0.5 }
          }
        >
          {children}
          {lane.result !== undefined && (
            <Typography variant="bodySmall" component="pre" data-testid={`${ids.prefix}-result`} sx={resultSx}>
              {lane.result}
            </Typography>
          )}
        </Box>
      </Collapse>
    </Box>
  );
}
