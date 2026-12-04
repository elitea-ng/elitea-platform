import { useEffect, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { classifyStepCategory, extractSemanticTarget, formatActionsDuration, isOrchestratorPlumbingAction } from '../../lib/stepCategory';
import type { ExecutionRunNode, ExecutionRunStep } from '../../lib/transcriptRuns';
import { calmPlainPreSx, calmStepRowSx } from './CalmActivity.styles';
import { StepCategoryIcon } from './StepCategoryIcon';
import { ThoughtBurstRow } from './ThoughtBurstRow';

function stepCategoryLabel(category: ReturnType<typeof classifyStepCategory>): string {
  switch (category) {
    case 'context':
      return t('features.chatMessages.stepCategory.context', 'Loaded project context:');
    case 'skill':
      return t('features.chatMessages.stepCategory.skill', 'Loaded skill:');
    case 'mcp':
      return t('features.chatMessages.stepCategory.mcp', 'MCP call:');
    case 'toolkit':
    default:
      return t('features.chatMessages.stepCategory.toolkit', 'Toolkit call:');
  }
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
  if (step.kind === 'thought') {
    return (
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
    );
  }

  if (step.kind === 'child_call' && step.childRunId) {
    return (
      <Box
        component="button"
        type="button"
        data-testid="chat-transcript-child-link"
        onClick={() => onOpenChild(step.childRunId!)}
        sx={(theme: Theme) => ({
          display: 'inline-flex',
          alignItems: 'center',
          gap: 1,
          alignSelf: 'flex-start',
          px: 1,
          py: 0.5,
          borderRadius: theme.vars.shape.radiusSm,
          border: `1px solid ${theme.vars.palette.role.border}`,
          backgroundColor: theme.vars.palette.role.selected,
          color: theme.vars.palette.role.signal,
          cursor: 'pointer',
          fontFamily: theme.typography.fontFamily,
          fontSize: theme.typography.labelSmall.fontSize,
          fontWeight: 500,
          '&:hover': {
            backgroundColor: theme.vars.palette.role.hover,
            borderColor: theme.vars.palette.role.primary,
          },
        })}
      >
        <Box
          component="span"
          aria-hidden="true"
          sx={(theme: Theme) => ({
            width: 6,
            height: 6,
            borderRadius: theme.vars.shape.radiusPill,
            backgroundColor: step.isError ? theme.vars.palette.role.danger : theme.vars.palette.role.success,
            flexShrink: 0,
          })}
        />
        <span>{step.name}</span>
        <span>↗</span>
      </Box>
    );
  }

  if (step.kind === 'message_out') {
    return (
      <Box sx={calmPlainPreSx}>
        {step.summaryText}
      </Box>
    );
  }

  if (isOrchestratorPlumbingAction({ name: step.name, type: 'tool', status: step.status, isError: step.isError })) {
    return null;
  }

  const stepInput = {
    name: step.name,
    ...(step.toolMeta !== undefined ? { toolMeta: step.toolMeta } : {}),
    ...(step.toolInputs !== undefined ? { toolInputs: step.toolInputs } : {}),
  };
  const category = classifyStepCategory(stepInput);
  const categoryLabel = stepCategoryLabel(category);
  const stepTitle = extractSemanticTarget(stepInput);
  const isError = Boolean(step.isError || step.status === 'error');
  return (
    <Box
      data-testid="chat-transcript-step-row"
      sx={calmStepRowSx}
      onClick={() => onInspect(step)}
    >
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 0.5, minWidth: 0, flex: 1 }}>
        <Box
          component="span"
          aria-hidden="true"
          sx={(theme: Theme) => ({
            display: 'inline-flex',
            alignItems: 'center',
            justifyContent: 'center',
            flexShrink: 0,
            color: theme.vars.palette.role.textMuted,
          })}
        >
          <svg width={13} height={13} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
            <polyline points="9 18 15 12 9 6" />
          </svg>
        </Box>
        <Typography variant="labelSmall" component="span" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted, flexShrink: 0 })}>
          {categoryLabel}
        </Typography>
        <StepCategoryIcon category={category} />
        <Typography
          variant="labelSmall"
          sx={(theme: Theme) => ({
            fontWeight: 600,
            color: isError ? theme.vars.palette.role.danger : theme.vars.palette.role.text,
            overflow: 'hidden',
            textOverflow: 'ellipsis',
            whiteSpace: 'nowrap',
          })}
        >
          {stepTitle}
        </Typography>
      </Box>
    </Box>
  );
}

export function RunMetadataLine({ run }: { readonly run: ExecutionRunNode }): ReactNode {
  const isRunning = run.status === 'running' && run.startedAtMs !== undefined;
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

  const tierLabel = run.tier === 0 ? t('features.chatMessages.tierRoot', 'Root') : `T${run.tier}`;
  const items = [
    run.kindLabel,
    tierLabel,
    run.model,
    effectiveDuration,
    t('features.chatMessages.metaStepsCount', '{{count}} steps', { count: run.stepsCount }),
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
