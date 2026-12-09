import type { ReactNode } from 'react';

import type { ToolActionDraft } from '@/entities/message/lib/toolActions';

import {
  buildPipelineTimelineItems,
  type PipelineTimelineItem,
} from '../../lib/pipelineTimelineItems';
import { CodeNodeRow } from './CodeNodeRow';
import { PipelineLlmNodeRow } from './PipelineLlmNodeRow';
import { PipelinePrinterRow } from './PipelinePrinterRow';
import { PipelineRouterRow } from './PipelineRouterRow';
import { PipelineTransformGroup } from './PipelineTransformGroup';

interface PipelineTimelineItemViewProps {
  readonly item: PipelineTimelineItem;
  readonly isStreaming?: boolean;
  readonly liveNowMs?: number | undefined;
  readonly renderFallbackAction: (action: ToolActionDraft, key: string) => ReactNode;
}

/**
 * Shared V4 renderer for one grouped pipeline timeline item (`CodeNodeRow`,
 * `PipelineLlmNodeRow`, `PipelineRouterRow`, `PipelineTransformGroup`, or fallback).
 */
function PipelineTimelineItemView({
  item,
  isStreaming = false,
  liveNowMs,
  renderFallbackAction,
}: PipelineTimelineItemViewProps): ReactNode {
  switch (item.kind) {
    case 'code_node':
      return <CodeNodeRow group={item.group} />;
    case 'llm_node':
      return (
        <PipelineLlmNodeRow
          action={item.action}
          summary={item.summary}
          isStreaming={isStreaming}
          liveNowMs={liveNowMs}
        />
      );
    case 'router_node':
      return <PipelineRouterRow summary={item.summary} />;
    case 'transform_node':
      return <PipelineTransformGroup items={[item.item]} />;
    case 'transform_group':
      return <PipelineTransformGroup items={item.items} />;
    case 'printer_terminal':
      return <PipelinePrinterRow action={item.action} summary={item.summary} />;
    case 'action':
      return renderFallbackAction(item.action, item.id);
  }
}

export interface PipelineActionListProps {
  readonly actions: readonly ToolActionDraft[];
  readonly keyPrefix: string;
  readonly isStreaming?: boolean;
  readonly liveNowMs?: number | undefined;
  readonly ownerRunName?: string | undefined;
  readonly renderFallbackAction: (action: ToolActionDraft, key: string) => ReactNode;
}

/**
 * Groups ordered `ToolActionDraft[]` into V4 pipeline nodes and renders them
 * in chronological order while preserving fallback rendering for ordinary steps.
 */
export function PipelineActionList({
  actions,
  keyPrefix,
  isStreaming = false,
  liveNowMs,
  ownerRunName,
  renderFallbackAction,
}: PipelineActionListProps): ReactNode {
  const items = buildPipelineTimelineItems(actions, { ownerRunName });
  return (
    <>
      {items.map((item, idx) => (
        <PipelineTimelineItemView
          key={`${keyPrefix}-${item.id}-${idx}`}
          item={item}
          isStreaming={isStreaming}
          liveNowMs={liveNowMs}
          renderFallbackAction={(action, key) => renderFallbackAction(action, `${keyPrefix}-${key}-${idx}`)}
        />
      ))}
    </>
  );
}
