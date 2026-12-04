import { lazy, Suspense, useCallback, useEffect, useState, type ReactNode, type SyntheticEvent } from 'react';

import Box from '@mui/material/Box';
import Collapse from '@mui/material/Collapse';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import type { ExecutionRunStep } from '../../lib/transcriptRuns';
import { useTranscriptViewer } from '../../model/transcriptViewerContext';
import { RunMetadataLine, TranscriptStepRow } from './TranscriptViewerRows';

const LazyToolModal = lazy(() => import('../ToolModal').then((module) => ({ default: module.ToolModal })));

export function TranscriptViewerPane(): ReactNode {
  const viewer = useTranscriptViewer();
  const [briefOpen, setBriefOpen] = useState(false);
  const [inspectedStep, setInspectedStep] = useState<ExecutionRunStep | undefined>(undefined);
  const [steerDraft, setSteerDraft] = useState('');
  const [steerBusy, setSteerBusy] = useState(false);

  const activeRun = viewer?.activeRun;
  const activeRunId = activeRun?.id;

  useEffect(() => {
    setBriefOpen(false);
    setInspectedStep(undefined);
    setSteerDraft('');
  }, [activeRunId]);

  const handleSteerSubmit = useCallback(async (event: SyntheticEvent) => {
    event.preventDefault();
    const trimmed = steerDraft.trim();
    if (!trimmed || !viewer?.onSteerRun || !activeRun) return;
    setSteerBusy(true);
    try {
      await viewer.onSteerRun(activeRun.id, trimmed);
      setSteerDraft('');
    } finally {
      setSteerBusy(false);
    }
  }, [activeRun, steerDraft, viewer]);

  if (!viewer || viewer.viewerMode === 'closed' || !activeRun) return null;

  const breadcrumbs = viewer.getBreadcrumbChain(activeRun.id);
  const showSteer = Boolean(viewer.onSteerRun && activeRun.steerable);

  return (
    <Box
      data-testid="chat-transcript-viewer"
      sx={(theme: Theme) => ({
        flex: viewer.viewerMode === 'full' ? 1 : '0 0 46%',
        minWidth: 320,
        display: 'flex',
        flexDirection: 'column',
        borderLeft: `1px solid ${theme.vars.palette.role.border}`,
        backgroundColor: theme.vars.palette.role.bg,
        overflow: 'hidden',
      })}
    >
      <Box
        sx={(theme: Theme) => ({
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 1,
          px: 1.5,
          py: 1,
          borderBottom: `1px solid ${theme.vars.palette.role.border}`,
          backgroundColor: theme.vars.palette.role.surface,
        })}
      >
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
                  color: idx === breadcrumbs.length - 1 ? theme.vars.palette.role.text : theme.vars.palette.role.primary,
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

      <RunMetadataLine run={activeRun} />

      <Box sx={{ flex: 1, overflowY: 'auto', p: 1.5, display: 'flex', flexDirection: 'column', gap: 1 }}>
        {activeRun.brief && (
          <Box
            sx={(theme: Theme) => ({
              borderRadius: theme.vars.shape.radiusSm,
              border: `1px solid ${theme.vars.palette.role.border}`,
              backgroundColor: theme.vars.palette.role.surface,
              px: 1,
              py: 0.5,
            })}
          >
            <Box
              component="button"
              type="button"
              data-testid="chat-transcript-task-brief-toggle"
              aria-expanded={briefOpen}
              onClick={() => setBriefOpen((prev) => !prev)}
              sx={(theme: Theme) => ({
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                width: '100%',
                border: 'none',
                background: 'transparent',
                cursor: 'pointer',
                py: 0.5,
                color: theme.vars.palette.role.textMuted,
              })}
            >
              <Typography variant="labelSmall" sx={{ fontWeight: 600 }}>
                {t('features.chatMessages.taskBrief', 'Task brief')}
              </Typography>
              <Typography variant="labelSmall">{briefOpen ? '▾' : '▸'}</Typography>
            </Box>
            <Collapse in={briefOpen}>
              <Typography
                variant="bodySmall"
                data-testid="chat-transcript-task-brief-body"
                sx={(theme: Theme) => ({ pb: 1, color: theme.vars.palette.role.textMuted, whiteSpace: 'pre-wrap' })}
              >
                {activeRun.brief}
              </Typography>
            </Collapse>
          </Box>
        )}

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
          component="form"
          data-testid="chat-transcript-steer-form"
          onSubmit={(event) => { void handleSteerSubmit(event); }}
          sx={(theme: Theme) => ({
            display: 'flex',
            alignItems: 'center',
            gap: 1,
            p: 1,
            borderTop: `1px solid ${theme.vars.palette.role.border}`,
            backgroundColor: theme.vars.palette.role.surface,
          })}
        >
          <Box
            component="input"
            type="text"
            value={steerDraft}
            onChange={(event) => setSteerDraft(event.target.value)}
            placeholder={t('features.chatMessages.steerPlaceholder', 'Send guidance to active run...')}
            aria-label={t('features.chatMessages.steerPlaceholder', 'Send guidance to active run...')}
            disabled={steerBusy}
            sx={(theme: Theme) => ({
              flex: 1,
              border: `1px solid ${theme.vars.palette.role.border}`,
              borderRadius: theme.vars.shape.radiusSm,
              backgroundColor: theme.vars.palette.role.bg,
              color: theme.vars.palette.role.text,
              px: 1,
              py: 0.5,
              fontFamily: theme.typography.fontFamily,
              fontSize: theme.typography.bodySmall.fontSize,
            })}
          />
          <BaseBtn type="submit" size="small" variant="contained" disabled={steerBusy || steerDraft.trim() === ''}>
            {t('features.chatMessages.steerSend', 'Steer')}
          </BaseBtn>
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
