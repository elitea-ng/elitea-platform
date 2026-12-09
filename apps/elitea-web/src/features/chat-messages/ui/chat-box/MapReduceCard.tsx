import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import type { ToolActionDraft } from '@/entities/message/lib/toolActions';
import { t } from '@/shared/i18n';

import { extractMapMeta } from '../../lib/mapReduceMeta';
import { formatActionsDuration } from '../../lib/stepCategory';
import type { DecoratedSub, InstanceStatus, SubBlock } from '../../lib/thinkingBlocks.helpers';
import { blockRunning, instanceStatus } from '../../lib/thinkingBlocks.helpers';
import { useTranscriptViewer } from '../../model/transcriptViewerContext';
import { StepCategoryIcon } from './StepCategoryIcon';

export interface MapReduceCardProps {
  readonly blocks: readonly SubBlock[];
  readonly decorated: ReadonlyMap<string, DecoratedSub>;
  readonly isStreaming: boolean;
  readonly messageId?: string | undefined;
  readonly pendingInstanceKeys?: ReadonlySet<string> | undefined;
  readonly summaryAction?: ToolActionDraft | undefined;
  readonly renderInlineWorker?: ((block: SubBlock) => ReactNode) | undefined;
}

const BUCKET_ORDER: readonly InstanceStatus[] = ['waiting', 'running', 'failed', 'completed'];

function bucketHeading(status: InstanceStatus, count: number): string {
  switch (status) {
    case 'waiting':
      return t('features.chatMessages.mapNeedsYouBucket', 'Needs you ({{count}})', { count });
    case 'running':
      return t('features.chatMessages.fanoutRunning', 'Running ({{count}})', { count });
    case 'failed':
      return t('features.chatMessages.fanoutFailed', 'Failed ({{count}})', { count });
    case 'completed':
      return t('features.chatMessages.fanoutCompleted', 'Completed ({{count}})', { count });
  }
}

function bucketToneColor(theme: Theme, status: InstanceStatus): string {
  if (status === 'waiting') return theme.vars.palette.role.warning;
  if (status === 'running') return theme.vars.palette.role.signal;
  if (status === 'failed') return theme.vars.palette.role.danger;
  return theme.vars.palette.role.success;
}

/**
 * Unified V4 `Map -> Reduce` card for both Parallel and Sequential Map batches:
 * displays live bucket counters (`Needs you`, `Running`, `Failed`, `Completed`,
 * `Remaining`), expandable worker rows that open scoped transcripts, and the
 * built-in `Reduce` summary footer (`join` / `destination` / `on_error`).
 */
export function MapReduceCard({
  blocks,
  decorated,
  isStreaming,
  messageId,
  pendingInstanceKeys,
  summaryAction,
  renderInlineWorker,
}: MapReduceCardProps): ReactNode {
  const viewer = useTranscriptViewer();

  const buckets = new Map<InstanceStatus, SubBlock[]>();
  for (const block of blocks) {
    const paused = block.pausedForResume || Boolean(pendingInstanceKeys?.has(block.instanceKey));
    const status = instanceStatus(block, isStreaming, paused);
    buckets.set(status, [...(buckets.get(status) ?? []), block]);
  }
  const meta = extractMapMeta(blocks, summaryAction, buckets);

  const completedCount = meta.counts.completed;
  const findWorkerRunId = (instanceKey: string): string | undefined =>
    viewer?.runs.find(
      (run) =>
        (messageId === undefined || run.messageId === messageId) &&
        (run.id === instanceKey || run.id === `${run.messageId}::${instanceKey}`),
    )?.id;

  const hasReduceFooter = Boolean(meta.join || meta.destination || meta.onError || meta.workerName);

  return (
    <Box
      data-testid="chat-fanout-map-group"
      sx={(theme: Theme) => ({
        my: 1,
        p: 1.5,
        borderRadius: theme.vars.shape.radiusMd,
        border: `1px solid ${theme.vars.palette.role.border}`,
        backgroundColor: theme.vars.palette.role.surface,
        display: 'flex',
        flexDirection: 'column',
        gap: 1,
      })}
    >
      <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 1, flexWrap: 'wrap' }}>
        <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, minWidth: 0 }}>
          <StepCategoryIcon category="map_reduce" />
          <Typography variant="labelMedium" component="span" sx={(theme: Theme) => ({ fontWeight: 600, color: theme.vars.palette.role.aiText })}>
            {t('features.chatMessages.mapReduceTitle', 'Map → Reduce')}
          </Typography>
          <Typography variant="labelSmall" component="span" sx={(theme: Theme) => ({ color: theme.vars.palette.role.text })}>
            {meta.nodeName}
          </Typography>
          <Typography
            variant="labelSmall"
            component="span"
            sx={(theme: Theme) => ({
              px: 1,
              py: 0.5,
              borderRadius: theme.vars.shape.radiusSm,
              backgroundColor: theme.vars.palette.role.bg,
              color: theme.vars.palette.role.textMuted,
              border: `1px solid ${theme.vars.palette.role.border}`,
            })}
          >
            {meta.mode === 'sequential'
              ? t('features.chatMessages.mapModeSequential', 'Sequential')
              : t('features.chatMessages.mapModeParallel', 'Parallel')}
          </Typography>
        </Box>

        <Typography
          variant="labelSmall"
          component="span"
          sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted, fontVariantNumeric: 'tabular-nums' })}
        >
          {t('features.chatMessages.mapProgress', '{{done}} / {{total}} items', { done: completedCount, total: meta.total })}
        </Typography>
      </Box>

      <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1, alignItems: 'center' }}>
        {BUCKET_ORDER.filter((status) => meta.counts[status] > 0).map((status) => {
          const count = meta.counts[status];
          return (
            <Typography
              key={`pill-${status}`}
              data-testid={`chat-fanout-map-counter-${status}`}
              variant="labelSmall"
              component="span"
              sx={(theme: Theme) => ({
                px: 1,
                py: 0.5,
                borderRadius: theme.vars.shape.radiusSm,
                fontWeight: 600,
                color: bucketToneColor(theme, status),
                backgroundColor: `color-mix(in srgb, ${bucketToneColor(theme, status)} 12%, transparent)`,
                fontVariantNumeric: 'tabular-nums',
              })}
            >
              {bucketHeading(status, count)}
            </Typography>
          );
        })}
        {meta.cancelledCount > 0 && (
          <Typography
            data-testid="chat-fanout-map-counter-cancelled"
            variant="labelSmall"
            component="span"
            sx={(theme: Theme) => ({
              px: 1,
              py: 0.5,
              borderRadius: theme.vars.shape.radiusSm,
              color: theme.vars.palette.role.textMuted,
              backgroundColor: theme.vars.palette.role.bg,
              border: `1px solid ${theme.vars.palette.role.border}`,
              fontVariantNumeric: 'tabular-nums',
            })}
          >
            {t('features.chatMessages.fanoutCancelled', 'Cancelled ({{count}})', { count: meta.cancelledCount })}
          </Typography>
        )}
        {meta.remaining > 0 && (
          <Typography
            data-testid="chat-fanout-map-counter-remaining"
            variant="labelSmall"
            component="span"
            sx={(theme: Theme) => ({
              px: 1,
              py: 0.5,
              borderRadius: theme.vars.shape.radiusSm,
              color: theme.vars.palette.role.textMuted,
              backgroundColor: theme.vars.palette.role.bg,
              border: `1px solid ${theme.vars.palette.role.border}`,
              fontVariantNumeric: 'tabular-nums',
            })}
          >
            {t('features.chatMessages.mapRemainingBucket', 'Remaining ({{count}})', { count: meta.remaining })}
          </Typography>
        )}
      </Box>

      <Box sx={{ display: 'flex', flexDirection: 'column', gap: 0.5 }}>
        {BUCKET_ORDER.filter((status) => (buckets.get(status)?.length ?? 0) > 0).map((status) => {
          const members = buckets.get(status) ?? [];
          const openByDefault = status === 'waiting' || status === 'running' || status === 'failed' || blocks.length <= 4;
          return (
            <Box
              key={`bucket-${status}`}
              component="details"
              open={openByDefault}
              data-testid={`chat-fanout-map-bucket-${status}`}
              sx={(theme: Theme) => ({
                px: 1,
                py: 0.5,
                borderRadius: theme.vars.shape.radiusSm,
                border: `1px solid ${theme.vars.palette.role.border}`,
                backgroundColor: theme.vars.palette.role.bg,
                '& > summary': { listStyle: 'none', cursor: 'pointer' },
                '& > summary::-webkit-details-marker': { display: 'none' },
                '&::details-content': { contain: 'layout' },
              })}
            >
              <Box
                component="summary"
                data-testid={`chat-fanout-map-bucket-summary-${status}`}
                sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 1 }}
              >
                <Typography
                  variant="labelSmall"
                  component="span"
                  sx={(theme: Theme) => ({ fontWeight: 600, color: bucketToneColor(theme, status) })}
                >
                  {bucketHeading(status, members.length)}
                </Typography>
              </Box>
              <Box sx={{ mt: 0.5, display: 'flex', flexDirection: 'column', gap: 0.5 }}>
                {members.map((block) => {
                  const entry = decorated.get(block.instanceKey);
                  const runId = findWorkerRunId(block.instanceKey);
                  const drafts = block.actions.map((action) => action as unknown as ToolActionDraft);
                  const duration = formatActionsDuration(drafts, isStreaming && blockRunning(block));
                  if (runId && viewer) {
                    return (
                      <Box
                        key={block.instanceKey}
                        component="button"
                        type="button"
                        data-testid="chat-fanout-map-worker-row"
                        onClick={() => viewer.openRun(runId)}
                        sx={(theme: Theme) => ({
                          width: '100%',
                          textAlign: 'left',
                          px: 1,
                          py: 0.5,
                          borderRadius: theme.vars.shape.radiusSm,
                          border: `1px solid ${theme.vars.palette.role.border}`,
                          backgroundColor: theme.vars.palette.role.surface,
                          display: 'flex',
                          alignItems: 'center',
                          justifyContent: 'space-between',
                          gap: 1,
                          cursor: 'pointer',
                          '&:hover': { borderColor: theme.vars.palette.role.signal },
                        })}
                      >
                        <Typography variant="labelSmall" component="span" sx={(theme: Theme) => ({ fontWeight: 500, color: theme.vars.palette.role.text })}>
                          {entry?.label ?? block.name}
                        </Typography>
                        <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
                          {duration && (
                            <Typography variant="labelSmall" component="span" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}>
                              {duration}
                            </Typography>
                          )}
                          <Typography variant="labelSmall" component="span" sx={(theme: Theme) => ({ color: theme.vars.palette.role.signal })}>
                            {t('features.chatMessages.openTranscript', 'Open transcript')}
                          </Typography>
                        </Box>
                      </Box>
                    );
                  }
                  if (renderInlineWorker) {
                    return <Box key={block.instanceKey}>{renderInlineWorker(block)}</Box>;
                  }
                  return (
                    <Typography key={block.instanceKey} variant="labelSmall" component="div" sx={(theme: Theme) => ({ color: theme.vars.palette.role.text })}>
                      {entry?.label ?? block.name}
                    </Typography>
                  );
                })}
              </Box>
            </Box>
          );
        })}
      </Box>

      {hasReduceFooter && (
        <Box
          data-testid="chat-fanout-reduce-footer"
          sx={(theme: Theme) => ({
            pt: 1,
            borderTop: `1px solid ${theme.vars.palette.role.border}`,
            display: 'flex',
            alignItems: 'center',
            flexWrap: 'wrap',
            gap: 1.5,
          })}
        >
          <Typography variant="labelSmall" component="span" sx={(theme: Theme) => ({ fontWeight: 600, color: theme.vars.palette.role.textMuted })}>
            {t('features.chatMessages.mapReduceFooterLabel', 'Reduce')}
          </Typography>
          {meta.workerName && (
            <Typography variant="labelSmall" component="span" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}>
              {t('features.chatMessages.mapReduceWorker', 'worker: {{value}}', { value: meta.workerName })}
            </Typography>
          )}
          {meta.join && (
            <Typography variant="labelSmall" component="span" sx={(theme: Theme) => ({ color: theme.vars.palette.role.text })}>
              {t('features.chatMessages.mapReduceJoin', 'join: {{value}}', { value: meta.join })}
            </Typography>
          )}
          {meta.destination && (
            <Typography variant="labelSmall" component="span" sx={(theme: Theme) => ({ color: theme.vars.palette.role.text })}>
              {t('features.chatMessages.mapReduceDestination', 'destination: {{value}}', { value: meta.destination })}
            </Typography>
          )}
          {meta.onError && (
            <Typography variant="labelSmall" component="span" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}>
              {t('features.chatMessages.mapReduceOnError', 'on_error: {{value}}', { value: meta.onError })}
            </Typography>
          )}
        </Box>
      )}
    </Box>
  );
}
