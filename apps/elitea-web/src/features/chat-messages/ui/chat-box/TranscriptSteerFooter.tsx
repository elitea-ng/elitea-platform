import type { ReactNode, SyntheticEvent } from 'react';
import { useCallback, useEffect, useState } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { STEERING_STATE, type SteeringItem } from '@elitea/client-core/stream';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import type { ExecutionRunNode } from '../../lib/transcriptRuns';
import { useChatSteeringStore } from '../../model/chatSteering.store';

const EMPTY_STEERING: readonly SteeringItem[] = [];

function ChildSteeringHistory({ items }: { readonly items: readonly SteeringItem[] }): ReactNode {
  if (items.length === 0) return null;
  return (
    <Box data-testid="chat-transcript-steer-list" sx={{ display: 'flex', flexDirection: 'column', gap: 1, mb: 1 }}>
      {items.map((item) => (
        <Box
          key={item.id}
          data-testid="chat-transcript-steer-item"
          data-state={item.state}
          sx={(theme: Theme) => ({
            px: 1.5,
            py: 0.5,
            borderRadius: theme.vars.shape.radiusSm,
            border: `1px solid ${theme.vars.palette.role.border}`,
            backgroundColor: theme.vars.palette.role.surface,
          })}
        >
          <Typography variant="bodySmall" sx={(theme: Theme) => ({ color: theme.vars.palette.role.text, whiteSpace: 'pre-wrap' })}>
            {item.content}
          </Typography>
          <Typography variant="labelSmall" sx={(theme: Theme) => ({ display: 'block', mt: 0.5, color: theme.vars.palette.role.textMuted })}>
            {item.state === STEERING_STATE.Injected
              ? t('chatMessages.steering.delivered', 'Delivered')
              : t('chatMessages.steering.pending', 'Waiting for the next step')}
          </Typography>
        </Box>
      ))}
    </Box>
  );
}

export interface TranscriptSteerFooterProps {
  readonly activeRun: ExecutionRunNode;
  readonly onSteerRun: ((runId: string, text: string) => Promise<void> | void) | undefined;
}

/**
 * Anchored bottom steering footer for `TranscriptViewerPane`.
 * Accepts live input when the selected run is active (`onSteerRun && activeRun.steerable`),
 * and remains cleanly disabled for completed/stopped/read-only runs per V3 layout.
 */
export function TranscriptSteerFooter({ activeRun, onSteerRun }: TranscriptSteerFooterProps): ReactNode {
  const [steerDraft, setSteerDraft] = useState('');
  const [steerBusy, setSteerBusy] = useState(false);
  const [steerError, setSteerError] = useState<string | null>(null);

  useEffect(() => {
    setSteerDraft('');
    setSteerError(null);
  }, [activeRun.id]);

  const handleSubmit = useCallback(async (event: SyntheticEvent) => {
    event.preventDefault();
    const trimmed = steerDraft.trim();
    if (!trimmed || !onSteerRun || !activeRun.steerable) return;
    setSteerBusy(true);
    setSteerError(null);
    try {
      await onSteerRun(activeRun.id, trimmed);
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
  }, [activeRun.id, activeRun.steerable, onSteerRun, steerDraft]);

  const allItems = useChatSteeringStore((state) => state.items[activeRun.messageId] ?? EMPTY_STEERING);
  const scopedItems = activeRun.isPipeline || activeRun.inPipelineSubtree
    ? EMPTY_STEERING
    : allItems.filter((item) => {
      if (item.state !== STEERING_STATE.Pending && item.state !== STEERING_STATE.Injected) return false;
      if (activeRun.tier > 0) return Boolean(activeRun.targetCallId && item.targetCallId === activeRun.targetCallId);
      return !item.targetCallId;
    });

  const isSteerable = Boolean(onSteerRun && activeRun.steerable);
  const placeholder = isSteerable
    ? (activeRun.tier > 0
      ? t('features.chatMessages.steerInputPlaceholder', 'Message this subagent in place...')
      : t('features.chatMessages.steerPlaceholder', 'Send guidance to active run...'))
    : t('features.chatMessages.steerCompletedPlaceholder', 'Run finished — steering is closed.');

  if (!isSteerable) {
    return (
      <Box
        data-testid="chat-transcript-steer-footer"
        sx={(theme: Theme) => ({
          px: 2,
          py: 1.5,
          borderTop: `1px solid ${theme.vars.palette.role.border}`,
          backgroundColor: theme.vars.palette.role.bg,
        })}
      >
        <ChildSteeringHistory items={scopedItems} />
        <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
          <Box
            component="input"
            type="text"
            readOnly
            disabled
            placeholder={placeholder}
            aria-label={placeholder}
            sx={(theme: Theme) => ({
              flex: 1,
              minWidth: 0,
              border: `1px solid ${theme.vars.palette.role.border}`,
              borderRadius: theme.vars.shape.radiusSm,
              backgroundColor: theme.vars.palette.role.surface,
              color: theme.vars.palette.role.textDisabled,
              px: 1.5,
              py: 1,
              fontFamily: theme.typography.fontFamily,
              fontSize: theme.typography.bodySmall.fontSize,
            })}
          />
          <BaseBtn type="button" size="small" variant="contained" disabled>
            {t('features.chatMessages.steerSend', 'Steer')}
          </BaseBtn>
        </Box>
        <Typography
          variant="labelSmall"
          sx={(theme: Theme) => ({ display: 'block', mt: 0.5, color: theme.vars.palette.role.textMuted })}
        >
          {t('features.chatMessages.steerCompletedCaption', 'Bidirectional steering — available while a subagent is running.')}
        </Typography>
      </Box>
    );
  }

  return (
    <Box
      data-testid="chat-transcript-steer-footer"
      sx={(theme: Theme) => ({
        px: 2,
        py: 1.5,
        borderTop: `1px solid ${theme.vars.palette.role.border}`,
        backgroundColor: theme.vars.palette.role.bg,
      })}
    >
      <ChildSteeringHistory items={scopedItems} />
      <Box
        component="form"
        data-testid="chat-transcript-steer-form"
        onSubmit={(event) => { void handleSubmit(event); }}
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
          placeholder={placeholder}
          aria-label={placeholder}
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
  );
}
