import type { ToolActionDraft } from '@/entities/message/lib/toolActions';

import type { InstanceStatus, SubBlock } from './thinkingBlocks.helpers';

export interface ExtractedMapMeta {
  readonly nodeName: string;
  readonly workerName: string;
  readonly mode: 'parallel' | 'sequential';
  readonly total: number;
  readonly remaining: number;
  readonly counts: Readonly<Record<InstanceStatus, number>>;
  readonly cancelledCount: number;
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

function collectFanoutRecords(
  blocks: readonly SubBlock[],
  summaryAction: ToolActionDraft | undefined,
): { readonly fanout: Record<string, unknown> | undefined; readonly summary: Record<string, unknown> | undefined } {
  let fanout: Record<string, unknown> | undefined;
  let summary = asRecord(summaryAction?.toolMeta?.['fanout_summary_v1']);
  for (const block of blocks) {
    for (const raw of block.actions) {
      const meta = (raw as unknown as ToolActionDraft).toolMeta;
      if (!fanout) fanout = asRecord(meta?.['fanout_v1']);
      if (!summary) summary = asRecord(meta?.['fanout_summary_v1']);
    }
  }
  return { fanout, summary };
}

function firstNonEmptyText(values: readonly unknown[]): string {
  for (const v of values) {
    const t = readText(v);
    if (t) return t;
  }
  return '';
}

export function extractMapMeta(
  blocks: readonly SubBlock[],
  summaryAction: ToolActionDraft | undefined,
  buckets: ReadonlyMap<InstanceStatus, SubBlock[]>,
): ExtractedMapMeta {
  const { fanout, summary } = collectFanoutRecords(blocks, summaryAction);
  const reduceSummary = asRecord(summary?.['reduce']);
  const reduceFanout = asRecord(fanout?.['reduce']);
  const nodeName = firstNonEmptyText([summary?.['node'], fanout?.['node'], blocks[0]?.name]) || 'Map';
  const workerName = firstNonEmptyText([summary?.['worker'], fanout?.['worker']]);
  const rawMode = firstNonEmptyText([summary?.['mode'], fanout?.['mode']]).toLowerCase();
  const maxConcurrency = readPositiveInt(
    summary?.['max_concurrency'] ?? summary?.['concurrency'] ?? fanout?.['max_concurrency'] ?? fanout?.['concurrency'],
  );
  const mode: 'parallel' | 'sequential' = rawMode === 'sequential' || maxConcurrency === 1 ? 'sequential' : 'parallel';

  const completed = Math.max(buckets.get('completed')?.length ?? 0, readPositiveInt(summary?.['completed']) ?? 0);
  const running = Math.max(buckets.get('running')?.length ?? 0, readPositiveInt(summary?.['running']) ?? 0);
  const waiting = Math.max(buckets.get('waiting')?.length ?? 0, readPositiveInt(summary?.['paused']) ?? 0);
  const failed = Math.max(buckets.get('failed')?.length ?? 0, readPositiveInt(summary?.['failed']) ?? 0);
  const cancelledCount = readPositiveInt(summary?.['cancelled']) ?? 0;

  const declaredTotal = readPositiveInt(summary?.['total'] ?? fanout?.['total']);
  const accounted = completed + running + waiting + failed + cancelledCount;
  const total = Math.max(blocks.length, accounted, declaredTotal ?? blocks.length);
  const serverRemaining = readPositiveInt(summary?.['remaining']);
  const remaining = serverRemaining !== undefined ? serverRemaining : Math.max(0, total - Math.max(blocks.length, accounted));

  return {
    nodeName,
    workerName,
    mode,
    total,
    remaining,
    counts: { waiting, running, failed, completed },
    cancelledCount,
    join: firstNonEmptyText([summary?.['join'], reduceSummary?.['join'], fanout?.['join'], reduceFanout?.['join']]),
    destination: firstNonEmptyText([summary?.['destination'], reduceSummary?.['destination'], fanout?.['destination'], reduceFanout?.['destination']]),
    onError: firstNonEmptyText([summary?.['on_error'], reduceSummary?.['on_error'], fanout?.['on_error'], reduceFanout?.['on_error']]),
  };
}
