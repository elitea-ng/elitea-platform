/**
 * A cloud answer's temporary sub-agents (client contract 1.48, ADR-0050
 * decision 4), under the answer's thinking: one row per child with its
 * dashed-ring avatar (the image of its profile's avatar key, else the brand mark), its profile name, a "Subagent" badge, its steps and
 * tokens and its status; opened, its own tool calls and its final answer.
 * Open while the child runs. The lane is the shared `SubAgentLaneCard`
 * (issue 1924), the one the workspace transcript draws too.
 *
 * Every text here is untrusted model or tool output and renders as plain
 * text (no Markdown, no HTML).
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import type { CloudSubAgentLane, DelegationNotice } from '@elitea/client-core/stream';

import { DelegationNotices } from '@/shared/ui/delegation-notices';
import { SubAgentLaneCard } from '@/shared/ui/sub-agent-lane';
import { t } from '@/shared/i18n';

import { useTranscriptViewer } from '../../model/transcriptViewerContext';
import { resolveSemanticStepPresentation } from '../../lib/stepCategory';
import { AgentAvatar } from './AgentAvatar';
import { calmBracketGroupSx, calmGroupHeaderSx } from './CalmActivity.styles';
import { StepCategoryIcon } from './StepCategoryIcon';

function toolLine(item: Extract<CloudSubAgentLane['items'][number], { type: 'tool' }>): string {
  const state = item.ok === undefined ? '…' : item.ok ? '✓' : '✗';
  const presentation = resolveSemanticStepPresentation({
    name: item.tool,
    status: item.ok === undefined ? 'processing' : item.ok ? 'complete' : 'error',
    toolInputs: item.argsSummary,
    toolOutputs: item.summary,
  });
  const isSemanticSkillOrContext = presentation.category === 'skill' || presentation.category === 'context';
  if (isSemanticSkillOrContext) {
    const label = t(presentation.labelKey, presentation.labelDefault);
    const result = item.summary === undefined ? '' : ` → ${item.summary}`;
    return `${state} ${label} ${presentation.target}${result}`;
  }
  const args = item.argsSummary === undefined ? '' : ` ${item.argsSummary}`;
  const result = item.summary === undefined ? '' : ` → ${item.summary}`;
  return `${state} ${item.tool}${args}${result}`;
}

const mutedSx = (theme: Theme) => ({
  margin: 0,
  whiteSpace: 'pre-wrap' as const,
  overflowWrap: 'anywhere' as const,
  color: theme.vars.palette.role.textMuted,
});

const toolLineSx = (theme: Theme) => ({
  margin: 0,
  whiteSpace: 'pre-wrap' as const,
  overflowWrap: 'anywhere' as const,
  fontFamily: theme.typography.fontFamilyMono,
  color: theme.vars.palette.role.textMuted,
});

function Lane({ lane }: { readonly lane: CloudSubAgentLane }): ReactNode {
  // Every cloud child is a temporary participant (decision 7e).
  const viewer = useTranscriptViewer();
  const runId = `subagent:${lane.agentId}`;
  const hasRun = Boolean(viewer?.getRun(runId));
  return (
    <SubAgentLaneCard
      lane={{ ...lane, temporary: true }}
      variant="answer"
      avatar={<AgentAvatar ephemeral avatarKey={lane.avatar} size="1rem" />}
      onOpenTranscript={hasRun && viewer ? () => viewer.openRun(runId) : undefined}
    >
      {lane.items.map((item, index) => (
        <Typography
          key={item.type === 'tool' ? `c${item.callId}` : `t${String(index)}`}
          variant="bodySmall"
          component="p"
          sx={item.type === 'tool' ? toolLineSx : mutedSx}
        >
          {item.type === 'tool' ? toolLine(item) : item.text}
        </Typography>
      ))}
      {/* #1872: a grandchild (depth 2) nests under its parent's own body, one level in. */}
      {lane.children !== undefined && lane.children.length > 0 && (
        <Box
          data-testid="cloud-subagent-children"
          sx={(theme: Theme) => ({
            display: 'flex',
            flexDirection: 'column',
            gap: 0.5,
            pl: 1.5,
            mt: 0.5,
            borderLeft: `1px solid ${theme.vars.palette.role.border}`,
          })}
        >
          {lane.children.map((child) => (
            <Lane key={child.agentId} lane={child} />
          ))}
        </Box>
      )}
    </SubAgentLaneCard>
  );
}

/** Renders a contiguous batch of subagent lanes (with `Parallel · N` bracket when N >= 2). */
export function CloudSubAgentGroup({ lanes }: { readonly lanes: readonly CloudSubAgentLane[] }): ReactNode {
  if (lanes.length === 0) return null;
  return (
    <Box
      data-testid="cloud-subagents"
      sx={
        lanes.length >= 2
          ? calmBracketGroupSx
          : { width: '100%', minWidth: 0, maxWidth: '100%', boxSizing: 'border-box', display: 'flex', flexDirection: 'column', gap: 1, mb: 1 }
      }
    >
      {lanes.length >= 2 && (
        <Box sx={calmGroupHeaderSx}>
          <StepCategoryIcon category="parallel" />
          <Typography variant="labelSmall" sx={(theme: Theme) => ({ fontWeight: 500, color: theme.vars.palette.role.signal })}>
            {t('features.chatMessages.fanoutParallel', 'Parallel · {{count}} concurrent runs', { count: lanes.length })}
          </Typography>
        </Box>
      )}
      {lanes.map((lane) => (
        <Lane key={lane.agentId} lane={lane} />
      ))}
    </Box>
  );
}

/** The answer's temporary sub-agents and, beside them, the delegations the run refused or narrowed (client contract 1.60). */
export function CloudSubAgents({ lanes, notices }: { readonly lanes: readonly CloudSubAgentLane[] | undefined; readonly notices?: readonly DelegationNotice[] | undefined }): ReactNode {
  return (
    <>
      <DelegationNotices notices={notices} />
      {lanes === undefined || lanes.length === 0 ? null : <CloudSubAgentGroup lanes={lanes} />}
    </>
  );
}
