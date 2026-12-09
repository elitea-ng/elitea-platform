import { lazy, Suspense, useEffect, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Collapse from '@mui/material/Collapse';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import type { ExecutionRunNode, ExecutionRunStep } from '../../lib/transcriptRuns';
import { hasVisibleTranscriptSteps } from '../../lib/pipelineTimelineItems';
import { useTranscriptViewer } from '../../model/transcriptViewerContext';
import { usePipelineStateHydration } from '../../model/usePipelineStateHydration';
import { PipelineControlStrip } from './PipelineControlStrip';
import { PipelineStateTree } from './PipelineStateTree';
import { PipelineActionList } from './PipelineTimelineItemView';
import {
  PipelineViewerInlineGuardrails,
  PipelineViewerTabs,
  resolveInlineStaticPauseCards,
  type PipelineViewerTab,
} from './PipelineViewerTabs';
import { TranscriptSteerFooter } from './TranscriptSteerFooter';
import { RunMetadataLine, TranscriptStepRow } from './TranscriptViewerRows';

const LazyToolModal = lazy(() => import('../ToolModal').then((module) => ({ default: module.ToolModal })));

function runStatusLabel(status: ExecutionRunNode['status']): string {
  switch (status) {
    case 'running':
      return t('features.chatMessages.statusRunning', 'Running');
    case 'stopping':
      return t('features.chatMessages.statusStopping', 'Stopping...');
    case 'needs_you':
      return t('features.chatMessages.statusNeedsYou', 'Needs you');
    case 'failed':
      return t('features.chatMessages.statusFailed', 'Failed');
    case 'stopped':
      return t('features.chatMessages.statusStopped', 'Stopped');
    case 'completed':
    default:
      return t('features.chatMessages.statusCompleted', 'Completed');
  }
}

function runStatusSoftBg(theme: Theme, status: ExecutionRunNode['status']): string {
  switch (status) {
    case 'running':
    case 'stopping':
      return `color-mix(in srgb, ${theme.vars.palette.role.signal} 12%, transparent)`;
    case 'needs_you':
      return `color-mix(in srgb, ${theme.vars.palette.role.warning} 14%, transparent)`;
    case 'failed':
      return `color-mix(in srgb, ${theme.vars.palette.role.danger} 13%, transparent)`;
    case 'completed':
      return `color-mix(in srgb, ${theme.vars.palette.role.success} 13%, transparent)`;
    case 'stopped':
    default:
      return theme.vars.palette.role.elevated;
  }
}

function runStatusColor(theme: Theme, status: ExecutionRunNode['status']): string {
  switch (status) {
    case 'running':
    case 'stopping':
      return theme.vars.palette.role.signal;
    case 'needs_you':
      return theme.vars.palette.role.warning;
    case 'failed':
      return theme.vars.palette.role.danger;
    case 'completed':
      return theme.vars.palette.role.success;
    case 'stopped':
    default:
      return theme.vars.palette.role.textMuted;
  }
}

export function TranscriptViewerPane(): ReactNode {
  const viewer = useTranscriptViewer();
  const [briefOpen, setBriefOpen] = useState(false);
  const [activeTab, setActiveTab] = useState<PipelineViewerTab>('execution');
  const [inspectedStep, setInspectedStep] = useState<ExecutionRunStep | undefined>(undefined);

  const activeRun = viewer?.activeRun;
  const activeRunId = activeRun?.id;

  useEffect(() => {
    setBriefOpen(false);
    setActiveTab('execution');
    setInspectedStep(undefined);
  }, [activeRunId]);

  const hydratedState = usePipelineStateHydration(
    activeRun?.pipelineState,
    activeRun?.pipelineStateMeta,
    Boolean(viewer && viewer.viewerMode !== 'closed' && activeRun?.isPipeline && activeTab === 'state'),
  );

  if (!viewer || viewer.viewerMode === 'closed' || !activeRun) return null;

  const breadcrumbs = viewer.getBreadcrumbChain(activeRun.id);
  const statusText = runStatusLabel(activeRun.status);
  const hasInlineGuardrails = !viewer.hideHitlActions && (
    (activeRun.pendingInterrupts?.length ?? 0) > 0 ||
    resolveInlineStaticPauseCards(activeRun, viewer.staticPause, viewer.staticPauseMessageId).length > 0
  );

  return (
    <Box
      data-testid="chat-transcript-viewer"
      sx={(theme: Theme) => ({
        flex: viewer.viewerMode === 'full' ? 1 : (viewer.railOpen ? { xs: '1 1 auto', lg: '0 0 38%' } : { xs: '1 1 auto', md: '1 1 48%' }),
        minWidth: { xs: 0, md: 280 },
        display: 'flex',
        flexDirection: 'column',
        borderLeft: `1px solid ${theme.vars.palette.role.border}`,
        backgroundColor: theme.vars.palette.role.surface,
        overflow: 'hidden',
      })}
    >
      <Box
        sx={(theme: Theme) => ({
          display: 'flex',
          flexDirection: 'column',
          gap: 1,
          px: 2,
          py: 1.5,
          borderBottom: `1px solid ${theme.vars.palette.role.border}`,
          backgroundColor: theme.vars.palette.role.bg,
        })}
      >
        <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 1 }}>
          <Box data-testid="chat-transcript-breadcrumb" sx={{ display: 'flex', alignItems: 'center', gap: 0.5, minWidth: 0, flexWrap: 'wrap' }}>
            <Typography variant="labelSmall" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}>
              {t('features.chatMessages.tierRoot', 'Root')}
            </Typography>
            {breadcrumbs.map((crumb, idx) => (
              <Box key={crumb.id} sx={{ display: 'inline-flex', alignItems: 'center', gap: 0.5 }}>
                <Typography variant="labelSmall" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textDisabled })}>
                  ›
                </Typography>
                <Box
                  component="button"
                  type="button"
                  onClick={() => viewer.openRun(crumb.id)}
                  sx={(theme: Theme) => ({
                    border: 'none',
                    background: 'transparent',
                    p: 0,
                    cursor: 'pointer',
                    fontFamily: theme.typography.fontFamily,
                    fontSize: theme.typography.labelSmall.fontSize,
                    fontWeight: idx === breadcrumbs.length - 1 ? 600 : 400,
                    color: idx === breadcrumbs.length - 1 ? theme.vars.palette.role.text : theme.vars.palette.role.signal,
                    fontVariantNumeric: 'tabular-nums',
                  })}
                >
                  {crumb.tier > 0 ? `T${crumb.tier} ${crumb.name}` : crumb.name}
                </Box>
              </Box>
            ))}
          </Box>
          <Box sx={{ display: 'flex', alignItems: 'center', gap: 0.5, flexShrink: 0 }}>
            <BaseBtn size="small" variant="text" data-testid="chat-transcript-toggle-full" onClick={viewer.toggleFullView}>
              {viewer.viewerMode === 'full'
                ? t('features.chatMessages.splitView', 'Split view')
                : t('features.chatMessages.fullView', 'Full view')}
            </BaseBtn>
            <BaseBtn size="small" variant="text" data-testid="chat-transcript-close" onClick={viewer.closeViewer}>
              {t('features.chatMessages.closeTranscriptViewer', 'Close')}
            </BaseBtn>
          </Box>
        </Box>

        <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 1.5 }}>
          <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, minWidth: 0 }}>
            <Box
              component="span"
              aria-hidden="true"
              sx={(theme: Theme) => ({
                width: 10,
                height: 10,
                borderRadius: theme.vars.shape.radiusPill,
                backgroundColor: runStatusColor(theme, activeRun.status),
                flexShrink: 0,
              })}
            />
            <Typography
              variant="bodyMedium"
              sx={(theme: Theme) => ({
                fontWeight: 600,
                color: theme.vars.palette.role.text,
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
              })}
            >
              {activeRun.name}
            </Typography>
          </Box>
          <Typography
            variant="labelSmall"
            component="span"
            sx={(theme: Theme) => ({
              px: 1,
              py: 0.5,
              borderRadius: theme.vars.shape.radiusSm,
              backgroundColor: runStatusSoftBg(theme, activeRun.status),
              color: runStatusColor(theme, activeRun.status),
              fontWeight: 500,
              flexShrink: 0,
            })}
          >
            {statusText}
          </Typography>
        </Box>

        <RunMetadataLine run={activeRun} />

        {activeRun.brief && (
          <Box>
            <Box
              component="button"
              type="button"
              data-testid="chat-transcript-task-brief-toggle"
              aria-expanded={briefOpen}
              onClick={() => setBriefOpen((prev) => !prev)}
              sx={(theme: Theme) => ({
                display: 'inline-flex',
                alignItems: 'center',
                gap: 0.5,
                border: 'none',
                background: 'transparent',
                cursor: 'pointer',
                p: 0,
                color: theme.vars.palette.role.textMuted,
                '&:hover': { color: theme.vars.palette.role.text },
              })}
            >
              <Typography variant="labelSmall" sx={{ fontWeight: 500 }}>
                {briefOpen ? '▾' : '▸'} {t('features.chatMessages.taskBrief', 'Task brief')}
              </Typography>
            </Box>
            <Collapse in={briefOpen}>
              <Typography
                variant="bodySmall"
                data-testid="chat-transcript-task-brief-body"
                sx={(theme: Theme) => ({ mt: 0.5, ml: 2, color: theme.vars.palette.role.textMuted, whiteSpace: 'pre-wrap' })}
              >
                {activeRun.brief}
              </Typography>
            </Collapse>
          </Box>
        )}

        {activeRun.isPipeline && (
          <PipelineViewerTabs
            activeTab={activeTab}
            onChangeTab={setActiveTab}
            pipelineState={hydratedState.state ?? activeRun.pipelineState}
            pipelineStateMeta={activeRun.pipelineStateMeta}
          />
        )}
      </Box>

      <Box sx={{ flex: 1, overflowY: 'auto', px: 2, py: 2, display: 'flex', flexDirection: 'column', gap: 2 }}>
        {activeRun.isPipeline && activeTab === 'state' ? (
          <PipelineStateTree
            state={hydratedState.state ?? {}}
            writers={hydratedState.writers ?? activeRun.pipelineStateWriters}
            stateMeta={activeRun.pipelineStateMeta}
            isHydrating={hydratedState.isHydrating}
          />
        ) : (
          <>
            <PipelineViewerInlineGuardrails
              activeRun={activeRun}
              staticPause={viewer.staticPause}
              staticPauseMessageId={viewer.staticPauseMessageId}
              hideHitlActions={viewer.hideHitlActions}
              onHitlResume={viewer.onHitlResume}
            />

            {activeRun.guardrailsCount > 0 && !hasInlineGuardrails && (
              <Typography
                variant="labelSmall"
                sx={(theme: Theme) => ({
                  px: 1,
                  py: 0.5,
                  borderRadius: theme.vars.shape.radiusSm,
                  backgroundColor: theme.vars.palette.role.elevated,
                  border: `1px solid ${theme.vars.palette.role.border}`,
                  color: theme.vars.palette.role.textMuted,
                })}
              >
                {t('features.chatMessages.guardrailsActive', 'Guardrails narrowed {{count}} tool grants for this run.', {
                  count: activeRun.guardrailsCount,
                })}
              </Typography>
            )}

            {hasVisibleTranscriptSteps(activeRun) && (
              <Box
                data-testid="chat-transcript-steps-card"
                sx={(theme: Theme) => ({
                  borderRadius: theme.vars.shape.radiusMd,
                  backgroundColor: theme.vars.palette.role.bg,
                  border: `1px solid ${theme.vars.palette.role.border}`,
                  overflow: 'hidden',
                })}
              >
                {(activeRun.isPipeline || activeRun.inPipelineSubtree) && activeRun.rawActions && activeRun.rawActions.length > 0 ? (
                  <>
                    <PipelineActionList
                      actions={activeRun.rawActions}
                      keyPrefix={`viewer-${activeRun.id}`}
                      isStreaming={activeRun.status === 'running' || activeRun.status === 'stopping'}
                      ownerRunName={activeRun.parentId ? activeRun.name : undefined}
                      renderFallbackAction={(draft) => {
                        const matched = draft.id
                          ? activeRun.steps.find((s) => s.kind !== 'child_call' && s.id === draft.id)
                          : undefined;
                        return matched ? (
                          <TranscriptStepRow
                            key={matched.id}
                            step={matched}
                            onInspect={setInspectedStep}
                            onOpenChild={viewer.openRun}
                          />
                        ) : null;
                      }}
                    />
                    {activeRun.steps
                      .filter((step) => step.kind === 'child_call')
                      .map((step) => (
                        <TranscriptStepRow
                          key={step.id}
                          step={step}
                          onInspect={setInspectedStep}
                          onOpenChild={viewer.openRun}
                        />
                      ))}
                  </>
                ) : (
                  activeRun.steps.map((step) => (
                    <TranscriptStepRow
                      key={step.id}
                      step={step}
                      onInspect={setInspectedStep}
                      onOpenChild={viewer.openRun}
                    />
                  ))
                )}
              </Box>
            )}
          </>
        )}
      </Box>

      {activeRun.isPipeline || activeRun.inPipelineSubtree ? (
        <PipelineControlStrip
          activeRun={activeRun}
          isStopping={viewer.isStopping}
          onStopRun={viewer.hideHitlActions ? undefined : viewer.onStopRun}
        />
      ) : (
        <TranscriptSteerFooter activeRun={activeRun} onSteerRun={viewer.onSteerRun} />
      )}

      {inspectedStep && (
        <Suspense fallback={null}>
          <LazyToolModal
            open
            onClose={() => setInspectedStep(undefined)}
            toolAction={{
              name: inspectedStep.name,
              type: inspectedStep.kind,
              status: inspectedStep.status,
              ...(inspectedStep.isError !== undefined ? { isError: inspectedStep.isError } : {}),
              ...(inspectedStep.toolInputs !== undefined ? { toolInputs: inspectedStep.toolInputs } : {}),
              ...(inspectedStep.toolOutputs !== undefined ? { toolOutputs: inspectedStep.toolOutputs } : {}),
              ...(inspectedStep.toolMeta !== undefined ? { toolMeta: inspectedStep.toolMeta } : {}),
              ...(inspectedStep.traceStepId !== undefined ? { traceStepId: inspectedStep.traceStepId } : {}),
              ...(inspectedStep.traceMessageGroupId !== undefined ? { traceMessageGroupId: inspectedStep.traceMessageGroupId } : {}),
            }}
          />
        </Suspense>
      )}
    </Box>
  );
}
