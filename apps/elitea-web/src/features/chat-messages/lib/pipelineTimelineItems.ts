import type { ToolActionDraft } from '@/entities/message/lib/toolActions';

import { groupCodeNodeActions, type GroupedCodeNode } from './codeNodeGrouping';
import {
  extractPipelineNodeSummary,
  isCodePipelineAction,
  isFanoutMemberEnvelopeAction,
  isFanoutSummaryContainerAction,
  isLlmPipelineAction,
  isPipelineStateAction,
  isPrinterTerminalAction,
  isRouterPipelineAction,
  resolveTransformKind,
  type PipelineNodeSummary,
  type PipelineTransformKind,
} from './stepNodeCategory';
import { isReasoningAction } from './stepCategory';
import type { ExecutionRunNode } from './transcriptRuns.types';

export interface PipelineTransformItem {
  readonly id: string;
  readonly nodeType: PipelineTransformKind;
  readonly summary: PipelineNodeSummary;
  readonly action: ToolActionDraft;
}

export type PipelineTimelineItem =
  | { readonly kind: 'code_node'; readonly id: string; readonly group: GroupedCodeNode }
  | { readonly kind: 'llm_node'; readonly id: string; readonly action: ToolActionDraft; readonly summary: PipelineNodeSummary }
  | { readonly kind: 'router_node'; readonly id: string; readonly action: ToolActionDraft; readonly summary: PipelineNodeSummary }
  | { readonly kind: 'transform_node'; readonly id: string; readonly item: PipelineTransformItem }
  | { readonly kind: 'transform_group'; readonly id: string; readonly items: readonly PipelineTransformItem[] }
  | { readonly kind: 'printer_terminal'; readonly id: string; readonly action: ToolActionDraft; readonly summary: PipelineNodeSummary }
  | { readonly kind: 'action'; readonly id: string; readonly action: ToolActionDraft };

export interface BuildPipelineTimelineOptions {
  readonly ownerRunName?: string | undefined;
}

function transformItemOf(action: ToolActionDraft, index: number, nodeType: PipelineTransformKind): PipelineTransformItem {
  return {
    id: action.id || `transform-${index}`,
    nodeType,
    summary: extractPipelineNodeSummary(action),
    action,
  };
}

function isHiddenTimelineAction(action: ToolActionDraft): boolean {
  return isPipelineStateAction(action) || isFanoutSummaryContainerAction(action);
}

/**
 * True when an action is a child pipeline/agent self-invocation wrapper row
 * (e.g. `ApplicationNode` envelope named identically to its child run) rather than
 * an inner pipeline step. Preserved when errored or when no inner steps exist yet.
 */
export function isChildSelfWrapperAction(action: ToolActionDraft, ownerRunName: string | undefined): boolean {
  if (!ownerRunName || action.type !== 'tool') return false;
  if (action.isError || action.status === 'error') return false;
  const matchesOwner = action.name === ownerRunName || action.original_name === ownerRunName;
  if (!matchesOwner) return false;
  if (
    isCodePipelineAction(action) ||
    isRouterPipelineAction(action) ||
    isLlmPipelineAction(action) ||
    Boolean(resolveTransformKind(action)) ||
    isPrinterTerminalAction(action)
  ) {
    return false;
  }
  const toolkitType = action.toolMeta?.['toolkit_type'];
  return toolkitType === 'pipeline' || toolkitType === 'application' || !action.parent_agent_name;
}

function isEmptyNonThinkingEnvelope(action: ToolActionDraft): boolean {
  if (!isReasoningAction(action) || isLlmPipelineAction(action)) return false;
  if (action.isError || action.status === 'error') return false;
  const hasThink = typeof action.thinking === 'string' && action.thinking.trim() !== '';
  const hasContent = typeof action.content === 'string' && action.content.trim() !== '';
  return action['hasThinking'] === false && !hasThink && !hasContent;
}

/** True when `actions` contain concrete inner steps beyond envelope/self-wrapper rows. */
export function hasConcreteChildInnerSteps(
  actions: readonly ToolActionDraft[],
  ownerRunName: string | undefined,
  foldedActions?: ReadonlySet<ToolActionDraft>,
): boolean {
  return actions.some(
    (action) =>
      !foldedActions?.has(action) &&
      !isHiddenTimelineAction(action) &&
      !isFanoutMemberEnvelopeAction(action) &&
      !isChildSelfWrapperAction(action, ownerRunName) &&
      !isEmptyNonThinkingEnvelope(action),
  );
}

/**
 * Pure presentation-layer grouping of an ordered `ToolActionDraft[]` into
 * V4 chronological pipeline items: collapsed `CodeNode`, `LLMNode`, `Router`,
 * inline/grouped `StateModifier`/`SplitOut`/`Aggregate` transforms (2+ adjacent
 * collapse in place), terminal `Printer`, and ordinary actions.
 */
export function buildPipelineTimelineItems(
  actions: readonly ToolActionDraft[],
  options?: BuildPipelineTimelineOptions,
): readonly PipelineTimelineItem[] {
  const { groupedByFirstAction, foldedActions } = groupCodeNodeActions(actions);
  const ownerRunName = options?.ownerRunName;
  const skipChildEnvelopes = hasConcreteChildInnerSteps(actions, ownerRunName, foldedActions);
  const isSkipped = (candidate: ToolActionDraft): boolean =>
    foldedActions.has(candidate) ||
    isHiddenTimelineAction(candidate) ||
    (skipChildEnvelopes &&
      (isFanoutMemberEnvelopeAction(candidate) || isChildSelfWrapperAction(candidate, ownerRunName)));
  const items: PipelineTimelineItem[] = [];

  for (let i = 0; i < actions.length;) {
    const action = actions[i]!;
    if (isSkipped(action)) {
      i += 1;
      continue;
    }

    const codeGroup = groupedByFirstAction.get(action);
    if (codeGroup) {
      items.push({ kind: 'code_node', id: codeGroup.id, group: codeGroup });
      i += 1;
      continue;
    }

    const transformKind = resolveTransformKind(action);
    if (transformKind) {
      const batch: PipelineTransformItem[] = [transformItemOf(action, i, transformKind)];
      let next = i + 1;
      while (next < actions.length) {
        const candidate = actions[next]!;
        if (isSkipped(candidate)) {
          next += 1;
          continue;
        }
        const nextKind = resolveTransformKind(candidate);
        if (!nextKind) break;
        batch.push(transformItemOf(candidate, next, nextKind));
        next += 1;
      }
      if (batch.length >= 2) {
        items.push({ kind: 'transform_group', id: `transform-group-${batch[0]!.id}`, items: batch });
      } else {
        items.push({ kind: 'transform_node', id: batch[0]!.id, item: batch[0]! });
      }
      i = next;
      continue;
    }

    const id = action.id || `${action.type}-${i}`;
    if (isRouterPipelineAction(action)) {
      items.push({ kind: 'router_node', id, action, summary: extractPipelineNodeSummary(action) });
    } else if (isLlmPipelineAction(action)) {
      items.push({ kind: 'llm_node', id, action, summary: extractPipelineNodeSummary(action) });
    } else if (isPrinterTerminalAction(action)) {
      items.push({ kind: 'printer_terminal', id, action, summary: extractPipelineNodeSummary(action) });
    } else {
      items.push({ kind: 'action', id, action });
    }
    i += 1;
  }

  return items;
}

/**
 * True only when the run has at least one visible step or grouped pipeline
 * item after filtering `pipeline_state`, `fanout_summary_v1`, and plumbing rows.
 */
export function hasVisibleTranscriptSteps(
  run: Pick<ExecutionRunNode, 'isPipeline' | 'inPipelineSubtree' | 'rawActions' | 'steps'> & {
    readonly parentId?: string | null;
    readonly name?: string;
  },
): boolean {
  const usePipelineList = Boolean((run.isPipeline || run.inPipelineSubtree) && run.rawActions?.length);
  if (!usePipelineList) return run.steps.length > 0;
  if (run.steps.some((step) => step.kind === 'child_call' || step.kind === 'waiting')) return true;
  const nonChildIds = new Set(run.steps.filter((step) => step.kind !== 'child_call').map((step) => step.id));
  const ownerRunName = run.parentId ? run.name : undefined;
  return buildPipelineTimelineItems(run.rawActions!, { ownerRunName }).some((item) =>
    item.kind === 'action'
      ? Boolean(item.action.id && nonChildIds.has(item.action.id))
      : true,
  );
}
