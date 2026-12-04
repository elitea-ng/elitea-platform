import { useEffect, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { classifyStepCategory, formatActionsDuration } from '../../lib/stepCategory';
import type { ExecutionRunNode, ExecutionRunStep } from '../../lib/transcriptRuns';
import { calmLinkTextSx, calmPlainPreSx, calmStepRowSx } from './CalmActivity.styles';
import { StepCategoryIcon } from './StepCategoryIcon';
import { ThoughtBurstRow } from './ThoughtBurstRow';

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
      <Box sx={calmStepRowSx} onClick={() => onOpenChild(step.childRunId!)}>
        <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, minWidth: 0, flex: 1 }}>
          <StepCategoryIcon category="delegation" />
          <Typography variant="bodySmall" sx={{ fontWeight: 500, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
            {step.name}
          </Typography>
        </Box>
        <Typography variant="labelSmall" sx={calmLinkTextSx}>
          {t('features.chatMessages.openChildTranscript', 'Open child transcript →')}
        </Typography>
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

  const category = classifyStepCategory({
    name: step.name,
    ...(step.toolMeta !== undefined ? { toolMeta: step.toolMeta } : {}),
  });
  const isError = Boolean(step.isError || step.status === 'error');
  return (
    <Box
      data-testid="chat-transcript-step-row"
      sx={calmStepRowSx}
      onClick={() => onInspect(step)}
    >
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, minWidth: 0, flex: 1 }}>
        <StepCategoryIcon category={category} />
        <Typography
          variant="labelSmall"
          sx={(theme: Theme) => ({
            fontWeight: 600,
            color: isError ? theme.vars.palette.role.danger : theme.vars.palette.role.text,
            flexShrink: 0,
          })}
        >
          {step.name}
        </Typography>
        {step.summaryText && (
          <Typography
            variant="bodySmall"
            sx={(theme: Theme) => ({
              color: theme.vars.palette.role.textMuted,
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
            })}
          >
            {step.summaryText}
          </Typography>
        )}
      </Box>
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, flexShrink: 0 }}>
        <Typography
          variant="labelSmall"
          sx={(theme: Theme) => ({
            color: isError ? theme.vars.palette.role.danger : theme.vars.palette.role.textDisabled,
          })}
        >
          {step.status}
        </Typography>
        <Typography variant="labelSmall" sx={calmLinkTextSx}>
          {t('features.chatMessages.viewDetails', 'View details')}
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
    `${t('features.chatMessages.metaTier', 'Tier')}: ${tierLabel}`,
    `${t('features.chatMessages.metaKind', 'Kind')}: ${run.kindLabel}`,
    run.model ? `${t('features.chatMessages.metaModel', 'Model')}: ${run.model}` : undefined,
    `${t('features.chatMessages.metaDuration', 'Duration')}: ${effectiveDuration}`,
    `${t('features.chatMessages.metaSteps', 'Steps')}: ${run.stepsCount}`,
    run.tokensLabel ? `${t('features.chatMessages.metaUsage', 'Usage')}: ${run.tokensLabel}` : undefined,
  ].filter(Boolean);

  return (
    <Box
      data-testid="chat-transcript-meta"
      sx={(theme: Theme) => ({
        display: 'flex',
        flexWrap: 'wrap',
        alignItems: 'center',
        gap: 1.5,
        px: 1.5,
        py: 1,
        borderBottom: `1px solid ${theme.vars.palette.role.border}`,
        color: theme.vars.palette.role.textMuted,
      })}
    >
      {items.map((entry) => (
        <Typography key={entry} variant="labelSmall" component="span">
          {entry}
        </Typography>
      ))}
    </Box>
  );
}
