import { lazy, Suspense, useCallback, useEffect, useState, type ReactNode, type SyntheticEvent } from 'react';

import Box from '@mui/material/Box';
import Collapse from '@mui/material/Collapse';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import type { ExecutionRunNode, ExecutionRunStep } from '../../lib/transcriptRuns';
import { useTranscriptViewer } from '../../model/transcriptViewerContext';
import { RunMetadataLine, TranscriptStepRow } from './TranscriptViewerRows';

const LazyToolModal = lazy(() => import('../ToolModal').then((module) => ({ default: module.ToolModal })));

function runStatusLabel(status: ExecutionRunNode['status']): string {
  switch (status) {
    case 'running':
      return t('features.chatMessages.statusRunning', 'Running');
    case 'needs_you':
      return t('features.chatMessages.statusNeedsYou', 'Needs you');
    case 'failed':
      return t('features.chatMessages.statusFailed', 'Failed');
    case 'stopped':
      return t('features.chatMessages.statusStopped', 'Stopped');
    case 'completed':
    default:
      return t('features.chatMessages.statusCompleted', 'Done');
  }
}

function runStatusColor(theme: Theme, status: ExecutionRunNode['status']): string {
  switch (status) {
    case 'running':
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
  const [inspectedStep, setInspectedStep] = useState<ExecutionRunStep | undefined>(undefined);
  const [steerDraft, setSteerDraft] = useState('');
  const [steerBusy, setSteerBusy] = useState(false);
  const [steerError, setSteerError] = useState<string | null>(null);

  const activeRun = viewer?.activeRun;
  const activeRunId = activeRun?.id;

  useEffect(() => {
    setBriefOpen(false);
    setInspectedStep(undefined);
    setSteerDraft('');
    setSteerError(null);
  }, [activeRunId]);

  const handleSteerSubmit = useCallback(async (event: SyntheticEvent) => {
    event.preventDefault();
    const trimmed = steerDraft.trim();
    if (!trimmed || !viewer?.onSteerRun || !activeRun) return;
    setSteerBusy(true);
    setSteerError(null);
    try {
      await viewer.onSteerRun(activeRun.id, trimmed);
      setSteerDraft('');
    } catch (err) {
      setSteerError(
        err instanceof Error && err.message
          ? err.message
          : t('features.chatMessages.steerFailed', 'Failed to send steering message.'),
      );
    } finally {
      setSteerBusy(false);
    }
  }, [activeRun, steerDraft, viewer]);

  if (!viewer || viewer.viewerMode === 'closed' || !activeRun) return null;

  const breadcrumbs = viewer.getBreadcrumbChain(activeRun.id);
  const showSteer = Boolean(viewer.onSteerRun && activeRun.steerable);
  const statusText = runStatusLabel(activeRun.status);

  return (
    <Box
      data-testid="chat-transcript-viewer"
      sx={(theme: Theme) => ({
        flex: viewer.viewerMode === 'full' ? 1 : { xs: '1 1 auto', md: '0 0 42%' },
        minWidth: { xs: 0, md: 300 },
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
            {breadcrumbs.map((crumb, idx) => (
              <Box key={crumb.id} sx={{ display: 'inline-flex', alignItems: 'center', gap: 0.5 }}>
                {idx > 0 && (
                  <Typography variant="labelSmall" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textDisabled })}>
                    ›
                  </Typography>
                )}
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
                  })}
                >
                  {crumb.name}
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
              backgroundColor: activeRun.status === 'running' ? theme.vars.palette.role.selected : theme.vars.palette.role.elevated,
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
      </Box>

      <Box sx={{ flex: 1, overflowY: 'auto', p: 2, display: 'flex', flexDirection: 'column', gap: 1 }}>
        {activeRun.guardrailsCount > 0 && (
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

        {activeRun.steps.map((step) => (
          <TranscriptStepRow
            key={step.id}
            step={step}
            onInspect={setInspectedStep}
            onOpenChild={viewer.openRun}
          />
        ))}
      </Box>

      {showSteer && (
        <Box
          sx={(theme: Theme) => ({
            px: 2,
            py: 1.5,
            borderTop: `1px solid ${theme.vars.palette.role.border}`,
            backgroundColor: theme.vars.palette.role.bg,
          })}
        >
          <Box
            component="form"
            data-testid="chat-transcript-steer-form"
            onSubmit={(event) => { void handleSteerSubmit(event); }}
            sx={{ display: 'flex', alignItems: 'center', gap: 1 }}
          >
            <Box
              component="input"
              type="text"
              value={steerDraft}
              onChange={(event) => {
                setSteerDraft(event.target.value);
                if (steerError) setSteerError(null);
              }}
              placeholder={
                activeRun.tier > 0
                  ? t('features.chatMessages.steerInputPlaceholder', 'Message this subagent in place...')
                  : t('features.chatMessages.steerPlaceholder', 'Send guidance to active run...')
              }
              aria-label={
                activeRun.tier > 0
                  ? t('features.chatMessages.steerInputPlaceholder', 'Message this subagent in place...')
                  : t('features.chatMessages.steerPlaceholder', 'Send guidance to active run...')
              }
              disabled={steerBusy}
              sx={(theme: Theme) => ({
                flex: 1,
                minWidth: 0,
                border: `1px solid ${theme.vars.palette.role.border}`,
                borderRadius: theme.vars.shape.radiusSm,
                backgroundColor: theme.vars.palette.role.surface,
                color: theme.vars.palette.role.text,
                px: 1.5,
                py: 1,
                fontFamily: theme.typography.fontFamily,
                fontSize: theme.typography.bodySmall.fontSize,
              })}
            />
            <BaseBtn type="submit" size="small" variant="contained" disabled={steerBusy || steerDraft.trim() === ''}>
              {t('features.chatMessages.steerSend', 'Steer')}
            </BaseBtn>
          </Box>
          {steerError && (
            <Typography
              role="alert"
              variant="labelSmall"
              data-testid="chat-transcript-steer-error"
              sx={(theme: Theme) => ({ display: 'block', mt: 0.5, color: theme.vars.palette.role.danger })}
            >
              {steerError}
            </Typography>
          )}
          <Typography
            variant="labelSmall"
            sx={(theme: Theme) => ({ display: 'block', mt: 0.5, color: theme.vars.palette.role.textMuted })}
          >
            {activeRun.tier > 0
              ? t('features.chatMessages.steerCaptionChild', 'Sends mid-flight guidance to the active parent turn for {{name}}.', { name: activeRun.name })
              : t('features.chatMessages.steerCaptionRoot', 'Bidirectional steering — guides this active run mid-flight without restarting it.')}
          </Typography>
        </Box>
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
