import { lazy, Suspense, useCallback, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import type { ToolActionDraft } from '@/entities/message/lib/toolActions';
import { t } from '@/shared/i18n';
import { convertJsonToString } from '@/shared/lib/json';

import type { PipelineNodeSummary } from '../../lib/stepNodeCategory';
import { ActionView, ToolModalErrorBoundary } from '../ActionView';
import { StepCategoryIcon } from './StepCategoryIcon';
import { ThoughtBurstRow } from './ThoughtBurstRow';

const LazyToolModal = lazy(() => import('../ToolModal').then((module) => ({ default: module.ToolModal })));

export interface PipelineLlmNodeRowProps {
  readonly action: ToolActionDraft;
  readonly summary: PipelineNodeSummary;
  readonly nestedTools?: readonly ToolActionDraft[] | undefined;
  readonly isStreaming?: boolean;
  readonly liveNowMs?: number | undefined;
}

/**
 * V4 `LLM node: <name>` row with model chip, optional `stateDelta`,
 * collapsible `ThoughtBurstRow`, nested tool calls, and `View details`.
 */
export function PipelineLlmNodeRow({
  action,
  summary,
  nestedTools = [],
  isStreaming = false,
  liveNowMs,
}: PipelineLlmNodeRowProps): ReactNode {
  const [modalOpen, setModalOpen] = useState(false);
  const handleClose = useCallback(() => setModalOpen(false), []);
  const hasThinking =
    (typeof action.thinking === 'string' && action.thinking.trim() !== '') ||
    action['hasThinking'] === true;
  const hasBody =
    hasThinking ||
    nestedTools.length > 0 ||
    Boolean(summary.outputText) ||
    action.traceStepId !== undefined;

  return (
    <>
      <Box
        data-testid="chat-pipeline-llm-node"
        sx={(theme: Theme) => ({
          px: 1.5,
          py: 1,
          borderRadius: theme.vars.shape.radiusSm,
          border: `1px solid ${theme.vars.palette.role.border}`,
          backgroundColor: theme.vars.palette.role.surface,
        })}
      >
        <Box
          component="details"
          open
          sx={(theme: Theme) => ({
            '& > summary': { listStyle: 'none', cursor: 'pointer' },
            '& > summary::-webkit-details-marker': { display: 'none' },
            '&::details-content': { contain: 'layout' },
            '&[open] > summary .llm-chevron': { transform: 'rotate(90deg)' },
            '& .llm-chevron': { transition: 'transform 160ms ease', color: theme.vars.palette.role.textMuted },
          })}
        >
          <Box
            component="summary"
            sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 1, minWidth: 0 }}
          >
            <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, minWidth: 0, flexWrap: 'wrap' }}>
              <Box component="span" className="llm-chevron" aria-hidden="true" sx={{ display: 'inline-flex' }}>
                <svg width={13} height={13} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
                  <polyline points="9 18 15 12 9 6" />
                </svg>
              </Box>
              <StepCategoryIcon category="skill" />
              <Typography
                variant="labelSmall"
                component="span"
                sx={(theme: Theme) => ({ fontWeight: 600, color: theme.vars.palette.role.text })}
              >
                {t('features.chatMessages.llmNodeTitle', 'LLM node: {{name}}', { name: summary.nodeId })}
              </Typography>
              {summary.model && (
                <Typography
                  variant="labelSmall"
                  component="span"
                  sx={(theme: Theme) => ({
                    px: 1,
                    py: 0.5,
                    borderRadius: theme.vars.shape.radiusSm,
                    backgroundColor: `color-mix(in srgb, ${theme.vars.palette.role.ai} 16%, transparent)`,
                    border: `1px solid color-mix(in srgb, ${theme.vars.palette.role.ai} 40%, transparent)`,
                    color: theme.vars.palette.role.aiText,
                  })}
                >
                  {summary.model}
                </Typography>
              )}
            </Box>
            <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, flexShrink: 0 }}>
              {summary.stateDelta && (
                <Typography
                  variant="labelSmall"
                  component="span"
                  sx={(theme: Theme) => ({
                    px: 1,
                    py: 0.5,
                    borderRadius: theme.vars.shape.radiusSm,
                    backgroundColor: `color-mix(in srgb, ${theme.vars.palette.role.textMuted} 11%, transparent)`,
                    color: theme.vars.palette.role.textMuted,
                    fontVariantNumeric: 'tabular-nums',
                  })}
                >
                  {summary.stateDelta}
                </Typography>
              )}
              {summary.durationLabel && (
                <Typography
                  variant="labelSmall"
                  component="span"
                  sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted, fontVariantNumeric: 'tabular-nums' })}
                >
                  {summary.durationLabel}
                </Typography>
              )}
            </Box>
          </Box>

          <Box sx={{ mt: 1, ml: 2, display: 'flex', flexDirection: 'column', gap: 1 }}>
            {hasThinking && (
              <ThoughtBurstRow action={action} isStreaming={isStreaming} liveNowMs={liveNowMs} />
            )}
            {nestedTools.length > 0 && (
              <Box
                sx={(theme: Theme) => ({
                  pl: 1.5,
                  borderLeft: `1px solid ${theme.vars.palette.role.border}`,
                  display: 'flex',
                  flexDirection: 'column',
                  gap: 0.5,
                })}
              >
                {nestedTools.map((tool, idx) => (
                  <ActionView
                    key={tool.id || `nested-${idx}`}
                    action={{
                      type: tool.type,
                      status: tool.status,
                      timestamp: tool.timestamp,
                      ...(tool.name !== undefined ? { name: tool.name } : {}),
                      ...(tool.content !== undefined ? { content: tool.content } : {}),
                      ...(tool.toolInputs !== undefined ? { toolInputs: tool.toolInputs } : {}),
                      ...(tool.toolOutputs !== undefined ? { toolOutputs: convertJsonToString(tool.toolOutputs) } : {}),
                      ...(tool.toolMeta !== undefined ? { toolMeta: tool.toolMeta } : {}),
                      ...(tool.isError !== undefined ? { isError: tool.isError } : {}),
                    }}
                  />
                ))}
              </Box>
            )}
            {!hasThinking && summary.outputText && (
              <Typography
                variant="bodySmall"
                sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted, whiteSpace: 'pre-wrap', wordBreak: 'break-word' })}
              >
                {summary.outputText}
              </Typography>
            )}
            {hasBody && (
              <Box sx={{ display: 'flex', justifyContent: 'flex-end' }}>
                <Box
                  component="button"
                  type="button"
                  data-testid="chat-pipeline-llm-view-details"
                  onClick={() => setModalOpen(true)}
                  sx={(theme: Theme) => ({
                    border: 'none',
                    background: 'transparent',
                    p: 0,
                    cursor: 'pointer',
                    color: theme.vars.palette.role.textMuted,
                    fontFamily: theme.typography.fontFamily,
                    fontSize: theme.typography.labelSmall.fontSize,
                    '&:hover': { color: theme.vars.palette.role.signal, textDecoration: 'underline' },
                  })}
                >
                  {t('features.chatMessages.viewDetails', 'View details')}
                </Box>
              </Box>
            )}
          </Box>
        </Box>
      </Box>

      {modalOpen && (
        <ToolModalErrorBoundary onClose={handleClose}>
          <Suspense fallback={null}>
            <LazyToolModal open={modalOpen} onClose={handleClose} toolAction={action} />
          </Suspense>
        </ToolModalErrorBoundary>
      )}
    </>
  );
}
