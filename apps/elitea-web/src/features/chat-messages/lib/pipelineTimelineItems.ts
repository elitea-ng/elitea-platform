import type { ToolActionDraft } from '@/entities/message/lib/toolActions';

import { groupCodeNodeActions, type GroupedCodeNode } from './codeNodeGrouping';
import {
  extractPipelineNodeSummary,
  isLlmPipelineAction,
  isPipelineStateAction,
  isPrinterTerminalAction,
  isRouterPipelineAction,
  resolveTransformKind,
  type PipelineNodeSummary,
  type PipelineTransformKind,
} from './stepNodeCategory';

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

function transformItemOf(action: ToolActionDraft, index: number, nodeType: PipelineTransformKind): PipelineTransformItem {
  return {
    id: action.id || `transform-${index}`,
    nodeType,
    summary: extractPipelineNodeSummary(action),
    action,
  };
}

/**
 * Pure presentation-layer grouping of an ordered `ToolActionDraft[]` into
 * V4 chronological pipeline items: collapsed `CodeNode`, `LLMNode`, `Router`,
 * inline/grouped `StateModifier`/`SplitOut`/`Aggregate` transforms (2+ adjacent
 * collapse in place), terminal `Printer`, and ordinary actions.
 */
export function buildPipelineTimelineItems(actions: readonly ToolActionDraft[]): readonly PipelineTimelineItem[] {
  const { groupedByFirstAction, foldedActions } = groupCodeNodeActions(actions);
  const items: PipelineTimelineItem[] = [];

  for (let i = 0; i < actions.length;) {
    const action = actions[i]!;
    if (foldedActions.has(action) || isPipelineStateAction(action)) {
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
        if (foldedActions.has(candidate) || isPipelineStateAction(candidate)) {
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
