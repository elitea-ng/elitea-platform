import { lazy, Suspense, useCallback, useMemo, useState, type MouseEvent, type ReactNode } from 'react';

import type { CloudSubAgentLane, SubAgentLaneStatus } from '@elitea/client-core/stream';
import Box from '@mui/material/Box';
import Collapse from '@mui/material/Collapse';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import type { ToolActionDraft } from '@/entities/message/lib/toolActions';
import { t } from '@/shared/i18n';
import { convertJsonToString } from '@/shared/lib/json';
import { Markdown } from '@/shared/ui/Markdown';

import { resolveCloseAgentInfo } from '../../lib/subAgentAnchors';
import { useTraceStepDetail } from '../../model/traceStepDetail';
import { useTranscriptViewer } from '../../model/transcriptViewerContext';

const LazyToolModal = lazy(() => import('../ToolModal').then((module) => ({ default: module.ToolModal })));

const MAX_EXCERPT_CHARS = 1200;

function formatExcerpt(text: string): string {
  const trimmed = text.trim();
  if (trimmed.length <= MAX_EXCERPT_CHARS) return trimmed;
  return `${trimmed.slice(0, MAX_EXCERPT_CHARS).trimEnd()}…`;
}

function statusDotColor(theme: Theme, status: SubAgentLaneStatus): string {
  if (status === 'running') return theme.vars.palette.role.signal;
  if (status === 'failed' || status === 'budget_exhausted' || status === 'cancelled') {
    return theme.vars.palette.role.danger;
  }
  return theme.vars.palette.role.success;
}

const pillContainerSx = (theme: Theme) => ({
  display: 'inline-flex',
  alignItems: 'center',
  gap: 0.75,
  minHeight: '1.5rem',
  maxWidth: '100%',
  px: 1,
  py: 0.25,
  borderRadius: theme.vars.shape.radiusSm,
  border: `1px solid ${theme.vars.palette.role.border}`,
  backgroundColor: theme.vars.palette.role.selected,
  color: theme.vars.palette.role.signal,
});

const inlineActionBtnSx = (theme: Theme) => ({
  border: 'none',
  background: 'transparent',
  p: 0,
  cursor: 'pointer',
  fontFamily: theme.typography.fontFamily,
  fontSize: theme.typography.labelSmall.fontSize,
  fontWeight: 500,
});

export interface CloseAgentMessageRowProps {
  readonly action: ToolActionDraft;
  readonly subAgents?: readonly CloudSubAgentLane[] | undefined;
}

/**
 * Collapsible V3 `Message from: <Agent Name> ↗ Subagent` row for `close_agent`
 * tool calls, rendering a clean Markdown summary excerpt instead of raw JSON.
 */
export function CloseAgentMessageRow({ action, subAgents }: CloseAgentMessageRowProps): ReactNode {
  const viewer = useTranscriptViewer();
  const [expanded, setExpanded] = useState(false);
  const [isModalOpen, setIsModalOpen] = useState(false);

  const hasOwnPayload = Boolean(action.toolInputs || action.toolOutputs || action.content || action.toolMeta?.['display_target']);
  const detail = useTraceStepDetail(
    action,
    (expanded || !hasOwnPayload) && !isModalOpen && action.traceStepId !== undefined,
  );
  const info = useMemo(() => resolveCloseAgentInfo(action, subAgents, detail), [action, subAgents, detail]);
  const targetRunId = info.runId && viewer?.getRun(info.runId) ? info.runId : undefined;
  const excerpt = useMemo(() => formatExcerpt(info.resultText), [info.resultText]);
  const isError = info.status === 'failed';

  const handleToggle = useCallback(() => {
    setExpanded((prev) => !prev);
  }, []);
  const handleOpenTranscript = useCallback(
    (event: MouseEvent<HTMLButtonElement>) => {
      event.stopPropagation();
      if (targetRunId && viewer) viewer.openRun(targetRunId);
    },
    [targetRunId, viewer],
  );
  const handleOpenModal = useCallback((event: MouseEvent<HTMLButtonElement>) => {
    event.stopPropagation();
    setIsModalOpen(true);
  }, []);

  const toolOutputsText = useMemo(
    () => (action.toolOutputs === undefined ? detail?.output : convertJsonToString(action.toolOutputs)),
    [action.toolOutputs, detail?.output],
  );

  return (
    <>
      <Box data-testid="chat-close-agent-row" sx={{ py: 0.5, minWidth: 0, maxWidth: '100%' }}>
        <Box sx={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 1, minWidth: 0 }}>
          <Box
            component="button"
            type="button"
            aria-expanded={expanded}
            data-testid="chat-close-agent-toggle"
            onClick={handleToggle}
            sx={(theme: Theme) => ({
              display: 'inline-flex',
              alignItems: 'center',
              gap: 0.5,
              border: 'none',
              background: 'transparent',
              p: 0,
              cursor: 'pointer',
              color: theme.vars.palette.role.textMuted,
              fontFamily: theme.typography.fontFamily,
              '&:hover': { color: theme.vars.palette.role.text },
            })}
          >
            <Box
              component="span"
              aria-hidden="true"
              sx={{
                display: 'inline-flex',
                alignItems: 'center',
                justifyContent: 'center',
                transform: expanded ? 'rotate(90deg)' : 'rotate(0deg)',
                transition: 'transform 160ms ease',
              }}
            >
              <svg width={13} height={13} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
                <polyline points="9 18 15 12 9 6" />
              </svg>
            </Box>
            <Typography variant="labelSmall" component="span" sx={{ color: 'inherit', whiteSpace: 'nowrap' }}>
              {t('features.chatMessages.delegation.messageFrom', 'Message from:')}
            </Typography>
          </Box>

          <Box sx={pillContainerSx}>
            <Box
              component="span"
              aria-hidden="true"
              sx={(theme: Theme) => ({
                width: '0.375rem',
                height: '0.375rem',
                borderRadius: theme.vars.shape.radiusPill,
                flexShrink: 0,
                backgroundColor: statusDotColor(theme, info.status),
              })}
            />
            <Box
              component="button"
              type="button"
              onClick={handleToggle}
              sx={(theme: Theme) => ({
                border: 'none',
                background: 'transparent',
                p: 0,
                cursor: 'pointer',
                color: 'inherit',
                fontFamily: theme.typography.fontFamily,
                fontSize: theme.typography.bodySmall.fontSize,
                fontWeight: 500,
                minWidth: 0,
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
              })}
            >
              {info.agentName}
            </Box>
            {targetRunId && (
              <Box
                component="button"
                type="button"
                data-testid="chat-close-agent-open-transcript"
                aria-label={t('features.chatMessages.openTranscriptAria', 'Open transcript for {{name}}', { name: info.agentName })}
                onClick={handleOpenTranscript}
                sx={(theme: Theme) => ({
                  border: 'none',
                  background: 'transparent',
                  px: 0.25,
                  py: 0,
                  cursor: 'pointer',
                  color: theme.vars.palette.role.signal,
                  fontFamily: theme.typography.fontFamily,
                  fontSize: theme.typography.labelSmall.fontSize,
                  fontWeight: 600,
                  lineHeight: 1,
                  '&:hover': { color: theme.vars.palette.role.primary },
                })}
              >
                ↗
              </Box>
            )}
          </Box>

          <Typography variant="labelSmall" component="span" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}>
            {t('shared.ui.subAgentLane.temporary', 'Subagent')}
          </Typography>
        </Box>

        <Collapse in={expanded} unmountOnExit>
          <Box
            data-testid="chat-close-agent-body"
            sx={(theme: Theme) => ({
              mt: 0.75,
              ml: 1,
              pl: 1.5,
              py: 0.5,
              borderLeft: `1px solid ${isError ? theme.vars.palette.role.danger : theme.vars.palette.role.border}`,
              display: 'flex',
              flexDirection: 'column',
              gap: 0.75,
            })}
          >
            {excerpt && (
              <Box
                data-testid="chat-close-agent-excerpt"
                sx={(theme: Theme) => ({
                  color: isError ? theme.vars.palette.role.danger : theme.vars.palette.role.text,
                  '& > :first-of-type': { mt: 0 },
                  '& > :last-child': { mb: 0 },
                })}
              >
                <Markdown renderHtml={false}>{excerpt}</Markdown>
              </Box>
            )}
            <Box sx={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 1.5 }}>
              {targetRunId && (
                <Box
                  component="button"
                  type="button"
                  data-testid="chat-close-agent-open-full-transcript"
                  onClick={handleOpenTranscript}
                  sx={(theme: Theme) => ({
                    ...inlineActionBtnSx(theme),
                    color: theme.vars.palette.role.signal,
                    '&:hover': { textDecoration: 'underline' },
                  })}
                >
                  {t('features.chatMessages.openFullTranscript', 'Open full transcript →')}
                </Box>
              )}
              <Box
                component="button"
                type="button"
                data-testid="chat-tool-action-view-details"
                onClick={handleOpenModal}
                sx={(theme: Theme) => ({
                  ...inlineActionBtnSx(theme),
                  color: theme.vars.palette.role.textMuted,
                  '&:hover': { color: theme.vars.palette.role.primary, textDecoration: 'underline' },
                })}
              >
                {t('features.chatMessages.viewDetails', 'View details')}
              </Box>
            </Box>
          </Box>
        </Collapse>
      </Box>

      {isModalOpen && (
        <Suspense fallback={null}>
          <LazyToolModal
            open={isModalOpen}
            onClose={() => setIsModalOpen(false)}
            toolAction={{
              ...(action.name !== undefined ? { name: action.name } : {}),
              type: action.type,
              status: action.status,
              ...(action.isError !== undefined ? { isError: action.isError } : {}),
              ...(action.toolInputs !== undefined ? { toolInputs: action.toolInputs } : {}),
              ...(toolOutputsText !== undefined ? { toolOutputs: toolOutputsText } : {}),
              ...(action.toolMeta !== undefined ? { toolMeta: action.toolMeta } : {}),
              ...(action.content !== undefined ? { content: action.content } : {}),
              ...(action.traceStepId !== undefined ? { traceStepId: action.traceStepId } : {}),
              ...(action.traceMessageGroupId !== undefined ? { traceMessageGroupId: action.traceMessageGroupId } : {}),
            }}
          />
        </Suspense>
      )}
    </>
  );
}
