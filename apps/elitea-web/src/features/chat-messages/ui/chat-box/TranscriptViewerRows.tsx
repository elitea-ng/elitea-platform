import { useEffect, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Collapse from '@mui/material/Collapse';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BlockedNotice } from '@/shared/ui/BlockedNotice';
import { Markdown } from '@/shared/ui/Markdown';

import {
  formatActionsDuration,
  isOrchestratorPlumbingAction,
  resolveSemanticStepPresentation,
} from '../../lib/stepCategory';
import type { ExecutionRunNode, ExecutionRunStep } from '../../lib/transcriptRuns';
import { StepCategoryIcon } from './StepCategoryIcon';
import { ThoughtBurstRow } from './ThoughtBurstRow';

const hairlineRowSx = (theme: Theme) => ({
  px: 2,
  py: 1,
  borderBottom: `1px solid ${theme.vars.palette.role.border}`,
  '&:last-child': {
    borderBottom: 'none',
  },
});

const accordionHeaderBtnSx = (theme: Theme) => ({
  width: '100%',
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'space-between',
  gap: 1.5,
  py: 0.5,
  border: 'none',
  background: 'transparent',
  cursor: 'pointer',
  textAlign: 'left' as const,
  minWidth: 0,
  color: theme.vars.palette.role.text,
  fontFamily: theme.typography.fontFamily,
  '&:hover': {
    color: theme.vars.palette.role.primaryHover,
  },
});

function rowRightMeta(step: ExecutionRunStep): string {
  if (step.kind === 'waiting') return t('features.chatMessages.stepMetaInProgress', 'In progress');
  if (step.durationLabel) return step.durationLabel;
  if (step.isError || step.status === 'error') return t('features.chatMessages.stepMetaError', 'Failed');
  if (step.status === 'processing' || step.status === 'running') {
    return t('features.chatMessages.statusRunning', 'Running');
  }
  return t('features.chatMessages.stepMetaComplete', 'Complete');
}

export function TranscriptStepRow({
  step,
  onInspect,
  onOpenChild,
}: {
  readonly step: ExecutionRunStep;
  readonly onInspect: (step: ExecutionRunStep) => void;
  readonly onOpenChild: (childRunId: string) => void;
}): ReactNode {
  const [expanded, setExpanded] = useState(step.kind === 'message_out');

  if (step.kind === 'thought') {
    return (
      <Box sx={hairlineRowSx}>
        <ThoughtBurstRow
          action={{
            id: step.id,
            name: step.name,
            content: step.summaryText,
            thinking: step.summaryText,
            status: step.status,
            isError: step.isError,
            traceStepId: step.traceStepId,
            traceMessageGroupId: step.traceMessageGroupId,
          }}
        />
      </Box>
    );
  }

  if (step.kind === 'tool') {
    if (
      isOrchestratorPlumbingAction({
        name: step.name,
        type: 'tool',
        status: step.status,
        isError: step.isError,
        toolInputs: step.toolInputs,
        toolOutputs: step.toolOutputs,
        toolMeta: step.toolMeta,
      })
    ) {
      return null;
    }
  }

  const isRunning = step.status === 'processing' || step.status === 'running';
  const isError = Boolean(step.isError || step.status === 'error');
  const stepInput = {
    name: step.name,
    status: step.status,
    ...(step.toolMeta !== undefined ? { toolMeta: step.toolMeta } : {}),
    ...(step.toolInputs !== undefined ? { toolInputs: step.toolInputs } : {}),
    ...(step.toolOutputs !== undefined ? { toolOutputs: step.toolOutputs } : {}),
  };
  const presentation = step.kind === 'child_call' || step.kind === 'message_out' || step.kind === 'waiting'
    ? null
    : resolveSemanticStepPresentation(stepInput);
  const categoryLabel = presentation ? t(presentation.labelKey, presentation.labelDefault) : '';
  const rowTitle = step.kind === 'child_call'
    ? `${t('features.chatMessages.delegation.childCallPrefix', 'Called helper:')} ${step.name}`
    : step.kind === 'message_out'
      ? step.name
      : presentation?.target || step.name;
  const hasDetailModal =
    step.kind !== 'message_out' &&
    (step.toolInputs !== undefined || step.toolOutputs !== undefined || step.traceStepId !== undefined);

  return (
    <Box data-testid="chat-transcript-step-row" sx={hairlineRowSx}>
      <Box
        component="button"
        type="button"
        data-testid="chat-transcript-step-toggle"
        aria-expanded={expanded}
        onClick={() => setExpanded((prev) => !prev)}
        sx={accordionHeaderBtnSx}
      >
        <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, minWidth: 0, flex: 1 }}>
          <Box
            component="span"
            aria-hidden="true"
            sx={(theme: Theme) => ({
              display: 'inline-flex',
              alignItems: 'center',
              justifyContent: 'center',
              flexShrink: 0,
              color: theme.vars.palette.role.textMuted,
              transform: expanded ? 'rotate(90deg)' : 'rotate(0deg)',
              transition: 'transform 160ms ease',
            })}
          >
            <svg width={13} height={13} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
              <polyline points="9 18 15 12 9 6" />
            </svg>
          </Box>
          {isRunning && (
            <Box
              component="span"
              aria-hidden="true"
              sx={(theme: Theme) => ({
                width: 7,
                height: 7,
                borderRadius: theme.vars.shape.radiusPill,
                backgroundColor: theme.vars.palette.role.signal,
                flexShrink: 0,
              })}
            />
          )}
          {presentation ? <StepCategoryIcon category={presentation.category} /> : null}
          {categoryLabel && (
            <Typography
              variant="labelSmall"
              component="span"
              sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted, flexShrink: 0 })}
            >
              {categoryLabel}
            </Typography>
          )}
          <Typography
            variant="labelSmall"
            component="span"
            sx={(theme: Theme) => ({
              fontWeight: 500,
              color: isError ? theme.vars.palette.role.danger : theme.vars.palette.role.text,
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
            })}
          >
            {rowTitle}
          </Typography>
        </Box>
        <Typography
          variant="labelSmall"
          component="span"
          sx={(theme: Theme) => ({
            color: isError ? theme.vars.palette.role.danger : theme.vars.palette.role.textMuted,
            fontVariantNumeric: 'tabular-nums',
            flexShrink: 0,
          })}
        >
          {rowRightMeta(step)}
        </Typography>
      </Box>
      {/* A refused call's notice is shown without expanding the row (ADR-0058 E6.3). */}
      {step.blockedNotice !== undefined && (
        <Box sx={{ mt: 1, ml: 2 }}>
          <BlockedNotice notice={step.blockedNotice} />
        </Box>
      )}
      <Collapse in={expanded}>
        <Box sx={{ mt: 1, ml: 2, display: 'flex', flexDirection: 'column', gap: 1 }}>
          {step.kind === 'message_out' ? (
            <Box
              data-testid="chat-transcript-final-report"
              sx={(theme: Theme) => ({
                color: theme.vars.palette.role.text,
                '& > :first-of-type': { mt: 0 },
                '& > :last-child': { mb: 0 },
              })}
            >
              <Markdown renderHtml={false}>{step.summaryText}</Markdown>
            </Box>
          ) : (
            step.summaryText && (
              <Typography
                variant="bodySmall"
                sx={(theme: Theme) => ({
                  color: isError ? theme.vars.palette.role.danger : theme.vars.palette.role.textMuted,
                  whiteSpace: 'pre-wrap',
                  wordBreak: 'break-word',
                  lineHeight: 1.5,
                })}
              >
                {step.summaryText}
              </Typography>
            )
          )}
          {(step.kind === 'child_call' && step.childRunId) || hasDetailModal ? (
            <Box sx={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 1.5 }}>
              {step.kind === 'child_call' && step.childRunId && (
                <Box
                  component="button"
                  type="button"
                  data-testid="chat-transcript-child-link"
                  onClick={() => onOpenChild(step.childRunId!)}
                  sx={(theme: Theme) => ({
                    border: 'none',
                    background: 'transparent',
                    p: 0,
                    cursor: 'pointer',
                    color: theme.vars.palette.role.signal,
                    fontFamily: theme.typography.fontFamily,
                    fontSize: theme.typography.labelSmall.fontSize,
                    fontWeight: 500,
                    '&:hover': { textDecoration: 'underline' },
                  })}
                >
                  {t('features.chatMessages.openChildTranscript', 'Open child transcript →')}
                </Box>
              )}
              {hasDetailModal && (
                <Box
                  component="button"
                  type="button"
                  data-testid="chat-transcript-view-details"
                  onClick={() => onInspect(step)}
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
              )}
            </Box>
          ) : null}
        </Box>
      </Collapse>
    </Box>
  );
}

export function RunMetadataLine({ run }: { readonly run: ExecutionRunNode }): ReactNode {
  const isRunning = (run.status === 'running' || run.status === 'stopping') && run.startedAtMs !== undefined;
  const [liveNowMs, setLiveNowMs] = useState<number | undefined>(() => (isRunning ? Date.now() : undefined));

  useEffect(() => {
    if (!isRunning) {
      setLiveNowMs(undefined);
      return;
    }
    setLiveNowMs(Date.now());
    const timer = window.setInterval(() => setLiveNowMs(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [isRunning]);

  const effectiveDuration =
    isRunning && liveNowMs !== undefined && run.startedAtMs !== undefined
      ? formatActionsDuration([{ created_at: run.startedAtMs }], true, liveNowMs)
      : run.duration;

  const cleanDuration = effectiveDuration && effectiveDuration !== '—' ? effectiveDuration : undefined;
  const stepsLabel =
    run.stepsCount === 1
      ? t('features.chatMessages.metaStepSingle', '1 step')
      : t('features.chatMessages.metaStepsCount', '{{count}} steps', { count: run.stepsCount });
  const items = [
    run.kindLabel,
    run.model,
    cleanDuration,
    stepsLabel,
    run.tokensLabel,
  ].filter(Boolean);

  return (
    <Typography
      variant="labelSmall"
      data-testid="chat-transcript-meta"
      sx={(theme: Theme) => ({
        color: theme.vars.palette.role.textMuted,
        fontVariantNumeric: 'tabular-nums',
      })}
    >
      {items.join(' · ')}
    </Typography>
  );
}
