import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import type { ToolActionDraft } from '@/entities/message/lib/toolActions';
import { t } from '@/shared/i18n';

import { formatActionsDuration } from '../../lib/stepCategory';
import type { DecoratedSub, InstanceStatus, SubBlock } from '../../lib/thinkingBlocks.helpers';
import { blockRunning, instanceStatus } from '../../lib/thinkingBlocks.helpers';
import { useTranscriptViewer } from '../../model/transcriptViewerContext';
import { StepCategoryIcon } from './StepCategoryIcon';

export interface MapReduceCardProps {
  readonly blocks: readonly SubBlock[];
  readonly decorated: ReadonlyMap<string, DecoratedSub>;
  readonly isStreaming: boolean;
  readonly pendingInstanceKeys?: ReadonlySet<string> | undefined;
  readonly summaryAction?: ToolActionDraft | undefined;
  readonly renderInlineWorker?: ((block: SubBlock) => ReactNode) | undefined;
}

interface ExtractedMapMeta {
  readonly nodeName: string;
  readonly mode: 'parallel' | 'sequential';
  readonly total: number;
  readonly remaining: number;
  readonly join: string;
  readonly destination: string;
  readonly onError: string;
}

function asRecord(value: unknown): Record<string, unknown> | undefined {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

function readText(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

function readPositiveInt(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0 ? Math.floor(value) : undefined;
}

function extractMapMeta(blocks: readonly SubBlock[], summaryAction: ToolActionDraft | undefined): ExtractedMapMeta {
  let fanout: Record<string, unknown> | undefined;
  let summary = asRecord(summaryAction?.toolMeta?.['fanout_summary_v1']);

  for (const block of blocks) {
    for (const raw of block.actions) {
      const meta = (raw as unknown as ToolActionDraft).toolMeta;
      if (!fanout) fanout = asRecord(meta?.['fanout_v1']);
      if (!summary) summary = asRecord(meta?.['fanout_summary_v1']);
    }
  }

  const reduceSummary = asRecord(summary?.['reduce']);
  const reduceFanout = asRecord(fanout?.['reduce']);
  const nodeName = readText(summary?.['node']) || readText(fanout?.['node']) || blocks[0]?.name || 'Map';
  const rawMode = (readText(summary?.['mode']) || readText(fanout?.['mode'])).toLowerCase();
  const concurrency = readPositiveInt(summary?.['concurrency'] ?? fanout?.['concurrency']);
  const mode: 'parallel' | 'sequential' = rawMode === 'sequential' || concurrency === 1 ? 'sequential' : 'parallel';
  const declaredTotal = readPositiveInt(summary?.['total'] ?? fanout?.['total']);
  const total = Math.max(blocks.length, declaredTotal ?? blocks.length);
  const remaining = Math.max(0, total - blocks.length);

  return {
    nodeName,
    mode,
    total,
    remaining,
    join: readText(summary?.['join'] ?? reduceSummary?.['join'] ?? fanout?.['join'] ?? reduceFanout?.['join']),
    destination: readText(
      summary?.['destination'] ?? reduceSummary?.['destination'] ?? fanout?.['destination'] ?? reduceFanout?.['destination'],
    ),
    onError: readText(summary?.['on_error'] ?? reduceSummary?.['on_error'] ?? fanout?.['on_error'] ?? reduceFanout?.['on_error']),
  };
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
  pendingInstanceKeys,
  summaryAction,
  renderInlineWorker,
}: MapReduceCardProps): ReactNode {
  const viewer = useTranscriptViewer();
  const meta = extractMapMeta(blocks, summaryAction);

  const buckets = new Map<InstanceStatus, SubBlock[]>();
  for (const block of blocks) {
    const paused = block.pausedForResume || Boolean(pendingInstanceKeys?.has(block.instanceKey));
    const status = instanceStatus(block, isStreaming, paused);
    buckets.set(status, [...(buckets.get(status) ?? []), block]);
  }

  const completedCount = buckets.get('completed')?.length ?? 0;
  const findWorkerRunId = (instanceKey: string): string | undefined =>
    viewer?.runs.find((run) => run.id === instanceKey || run.id.endsWith(`::${instanceKey}`))?.id;

  const hasReduceFooter = Boolean(meta.join || meta.destination || meta.onError);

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
        {BUCKET_ORDER.filter((status) => (buckets.get(status)?.length ?? 0) > 0).map((status) => {
          const members = buckets.get(status) ?? [];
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
              {bucketHeading(status, members.length)}
            </Typography>
          );
        })}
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
