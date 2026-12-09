import type { ToolActionDraft } from '@/entities/message/lib/toolActions';
import { t } from '@/shared/i18n';

import type { SubAgentTypeByName } from './approvalBuckets';
import { getActionOwnerPath, getSubAgentInstanceKey, getSubAgentName } from './executionHierarchy';
import { computeBreadcrumbs, selectRichestAgentPath } from './subAgentBreadcrumbs';
import type { PartitionedBlock, SubAgentGroupable } from './subAgentGrouping';
import type { DelegationMode } from '../ui/sub-agent-section/SubAgentAccordion';

export type SubBlock = Extract<PartitionedBlock, { kind: 'sub' }>;

export interface DecoratedSub {
  readonly block: SubBlock;
  readonly label: string;
  readonly agentType: string;
}

export const MAX_UNGROUPED_INSTANCES = 16;
export type InstanceStatus = 'waiting' | 'running' | 'failed' | 'completed';
export const STATUS_ORDER: readonly InstanceStatus[] = ['waiting', 'running', 'failed', 'completed'];
const TERMINAL_STATUSES = new Set(['complete', 'error', 'cancelled']);

function asToolDraft(action: SubAgentGroupable): ToolActionDraft {
  return action as unknown as ToolActionDraft;
}

export function deriveActionName(action: SubAgentGroupable): string {
  return getSubAgentName(asToolDraft(action));
}

export function deriveActionInstanceKey(action: SubAgentGroupable): string {
  return getSubAgentInstanceKey(asToolDraft(action));
}

export function classifyWrapper(action: SubAgentGroupable, name: string): 'paused' | 'active' | null {
  const draft = asToolDraft(action);
  const isInner = Boolean(draft.parent_agent_name || draft.toolMeta?.['parent_agent_name']);
  const isWrapper = draft.type === 'tool' && !isInner && (draft.name === name || draft.original_name === name);
  if (!isWrapper) return null;
  const deferred = Boolean(draft['hitlDeferred'] || draft.toolMeta?.['hitl_deferred']);
  return draft.status === 'error' && !deferred ? 'paused' : 'active';
}

function blockAgentType(block: SubBlock, byName: SubAgentTypeByName | undefined): string {
  const participant = byName && Object.hasOwn(byName, block.name) ? byName[block.name] : undefined;
  if (participant) return participant === 'pipeline' ? 'pipeline' : 'application';
  let best = '';
  for (const action of block.actions) {
    const draft = asToolDraft(action);
    const isInner = Boolean(draft.parent_agent_name || draft.toolMeta?.['parent_agent_name']);
    const type = isInner ? draft.toolMeta?.['agent_type'] : (draft.toolMeta?.['toolkit_type'] ?? draft.toolMeta?.['agent_type']);
    if (type === 'pipeline') return 'pipeline';
    if (type === 'application' || (typeof draft.toolMeta?.['agent_type'] === 'string' && draft.toolMeta['agent_type'])) {
      best = 'application';
    }
  }
  return best;
}

export function decorateSubBlocks(
  blocks: readonly PartitionedBlock[],
  byName: SubAgentTypeByName | undefined,
): Map<string, DecoratedSub> {
  const subs = blocks.filter((block): block is SubBlock => block.kind === 'sub');
  const totals = new Map<string, number>();
  for (const block of subs) totals.set(block.name, (totals.get(block.name) ?? 0) + 1);
  const paths = new Map(
    subs.map((block) => [
      block.instanceKey,
      selectRichestAgentPath(block.actions.map((action) => getActionOwnerPath(asToolDraft(action)))),
    ]),
  );
  const crumbs = computeBreadcrumbs(
    subs.map((block) => ({ instanceKey: block.instanceKey, agentPath: paths.get(block.instanceKey) ?? [] })),
  );
  const seen = new Map<string, number>();
  const result = new Map<string, DecoratedSub>();
  for (const block of subs) {
    const seq = (seen.get(block.name) ?? 0) + 1;
    seen.set(block.name, seq);
    const fallback = (totals.get(block.name) ?? 0) > 1 ? `${block.name} (${seq})` : block.name;
    result.set(block.instanceKey, { block, label: crumbs.get(block.instanceKey) ?? fallback, agentType: blockAgentType(block, byName) });
  }
  return result;
}

export function blockRunning(block: SubBlock): boolean {
  return block.actions.some((action) => !TERMINAL_STATUSES.has(asToolDraft(action).status));
}

export function instanceStatus(block: SubBlock, isStreaming: boolean, paused: boolean): InstanceStatus {
  if (paused) return 'waiting';
  if (isStreaming && blockRunning(block)) return 'running';
  if (block.actions.some((action) => asToolDraft(action).status === 'error')) return 'failed';
  return 'completed';
}

export function statusLabel(status: InstanceStatus, count: number): string {
  switch (status) {
    case 'waiting':
      return t('features.chatMessages.fanoutWaiting', 'Waiting ({{count}})', { count });
    case 'running':
      return t('features.chatMessages.fanoutRunning', 'Running ({{count}})', { count });
    case 'failed':
      return t('features.chatMessages.fanoutFailed', 'Failed ({{count}})', { count });
    case 'completed':
      return t('features.chatMessages.fanoutCompleted', 'Completed ({{count}})', { count });
  }
}

export function resolveDelegationMode(block: SubBlock, agentType: string | undefined): DelegationMode {
  if (agentType === 'pipeline') return 'saved_pipeline';
  if (agentType === 'application') return 'saved_agent';
  for (const action of block.actions) {
    const draft = asToolDraft(action);
    const isInner = Boolean(draft.parent_agent_name || draft.toolMeta?.['parent_agent_name']);
    const kind = isInner ? draft.toolMeta?.['agent_type'] : (draft.toolMeta?.['toolkit_type'] ?? draft.toolMeta?.['agent_type']);
    if (kind === 'pipeline') return 'saved_pipeline';
    if (kind === 'application') return 'saved_agent';
  }
  return 'subagent';
}

export function hasMapFanout(run: readonly SubBlock[]): boolean {
  for (const block of run) {
    for (const action of block.actions) {
      const fanout = asToolDraft(action).toolMeta?.['fanout_v1'] as Record<string, unknown> | undefined;
      if (fanout?.['kind'] === 'map') return true;
    }
  }
  return false;
}

export function mapGroupKeyOf(block: SubBlock): string | undefined {
  for (const raw of block.actions) {
    const fanout = asToolDraft(raw).toolMeta?.['fanout_v1'] as Record<string, unknown> | undefined;
    if (fanout?.['kind'] !== 'map') continue;
    const node = typeof fanout['node'] === 'string' && fanout['node'].trim() ? fanout['node'].trim() : block.name;
    const activation = typeof fanout['activation'] === 'string' && fanout['activation'].trim() ? fanout['activation'].trim() : '';
    return activation ? `${node}:${activation}` : node || undefined;
  }
  return undefined;
}

export function matchSummaryActionForRun(
  run: readonly SubBlock[],
  summaryByKey: ReadonlyMap<string, ToolActionDraft>,
): ToolActionDraft | undefined {
  for (const block of run) {
    for (const raw of block.actions) {
      const fanout = asToolDraft(raw).toolMeta?.['fanout_v1'] as Record<string, unknown> | undefined;
      if (fanout?.['kind'] !== 'map') continue;
      const node = typeof fanout['node'] === 'string' ? fanout['node'].trim() : '';
      const activation = typeof fanout['activation'] === 'string' ? fanout['activation'].trim() : '';
      if (node && activation && summaryByKey.has(`${node}:${activation}`)) return summaryByKey.get(`${node}:${activation}`);
      if (node && summaryByKey.has(node)) return summaryByKey.get(node);
    }
  }
  return summaryByKey.size === 1 ? summaryByKey.values().next().value : undefined;
}
