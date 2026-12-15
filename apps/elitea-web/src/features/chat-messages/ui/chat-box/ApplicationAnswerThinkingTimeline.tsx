import { memo, useMemo, type ReactNode } from 'react';

import type { BlockedNotice, CloudSubAgentLane } from '@elitea/client-core/stream';

import type { ToolActionDraft } from '@/entities/message/lib/toolActions';
import { convertJsonToString } from '@/shared/lib/json';

import { actionBlockedNotice } from '../../lib/answerBlockedNotices';
import { isReasoningAction } from '../../lib/stepCategory';
import { isLlmPipelineAction } from '../../lib/stepNodeCategory';
import { isCloseAgentAction } from '../../lib/subAgentAnchors';
import { subAgentActionOutputText } from '../../lib/subAgentActionOutput';
import type { SubAgentGroupable } from '../../lib/subAgentGrouping';
import { ActionView, type ActionViewProps } from '../ActionView';
import { CloseAgentMessageRow } from './CloseAgentMessageRow';
import { CloudSubAgentGroup } from './CloudSubAgents';
import { PipelineActionList } from './PipelineTimelineItemView';
import { ThoughtBurstRow } from './ThoughtBurstRow';

/** Loosely-typed defensive read of a `SubAgentGroupable`'s richer runtime fields (id/content/status/toolOutputs/...). */
export function asDraft(action: SubAgentGroupable): ToolActionDraft {
  return action as unknown as ToolActionDraft;
}

export function actionKey(action: SubAgentGroupable, index: number): string {
  const draft = asDraft(action);
  return draft.id || `${draft.type}-${index}`;
}

function withBlockedNotice(notice: BlockedNotice | undefined): { blockedNotice?: BlockedNotice } {
  return notice === undefined ? {} : { blockedNotice: notice };
}

function toActionViewAction(draft: ToolActionDraft, toolOutputs: string | undefined): ActionViewProps['action'] {
  return {
    type: draft.type,
    status: draft.status,
    timestamp: draft.timestamp,
    ...(draft.name !== undefined ? { name: draft.name } : {}),
    ...(draft.content !== undefined ? { content: draft.content } : {}),
    ...(draft.toolInputs !== undefined ? { toolInputs: draft.toolInputs } : {}),
    ...(toolOutputs !== undefined ? { toolOutputs } : {}),
    ...(draft.toolMeta !== undefined ? { toolMeta: draft.toolMeta } : {}),
    ...(draft.isError !== undefined ? { isError: draft.isError } : {}),
    ...withBlockedNotice(actionBlockedNotice(draft)),
    ...(draft.created_at ? { created_at: draft.created_at } : {}),
    ...(draft.ended_at ? { ended_at: draft.ended_at } : {}),
    ...(draft.traceStepId !== undefined ? { traceStepId: draft.traceStepId } : {}),
    ...(draft.traceMessageGroupId !== undefined ? { traceMessageGroupId: draft.traceMessageGroupId } : {}),
  };
}

const ActionRow = memo(function ActionRow({
  action,
  inSubAgent = false,
}: {
  readonly action: SubAgentGroupable;
  readonly inSubAgent?: boolean;
}): ReactNode {
  const draft = asDraft(action);
  const toolOutputs = useMemo(() => {
    if (draft.toolOutputs === undefined) return undefined;
    return inSubAgent ? subAgentActionOutputText(draft.toolOutputs) : convertJsonToString(draft.toolOutputs);
  }, [draft.toolOutputs, inSubAgent]);
  const viewAction = useMemo(() => toActionViewAction(draft, toolOutputs), [draft, toolOutputs]);
  return <ActionView action={viewAction} />;
});

function renderTimelineAction(
  action: SubAgentGroupable,
  key: string,
  inSubAgent: boolean,
  isStreaming: boolean,
  liveNowMs: number | undefined,
): ReactNode {
  const draft = asDraft(action);
  if (isReasoningAction(draft)) {
    return <ThoughtBurstRow key={key} action={draft} isStreaming={isStreaming} liveNowMs={liveNowMs} />;
  }
  return <ActionRow key={key} action={action} inSubAgent={inSubAgent} />;
}

export function isNonThinkingStep(draft: ToolActionDraft, hasFollowingWork = false): boolean {
  if (!isReasoningAction(draft) || isLlmPipelineAction(draft)) return false;
  if (draft.isError || draft.status === 'error') return false;
  const hasText = typeof draft.content === 'string' && draft.content.trim() !== '';
  const hasThink = typeof draft.thinking === 'string' && draft.thinking.trim() !== '';
  if (hasThink) return false;
  if (hasFollowingWork) {
    if (hasText || (draft.traceStepId !== undefined && draft['hasThinking'] !== false)) return false;
  }
  if (draft['hasThinking'] === false) return true;
  if (draft.parent_agent_name || draft.parent_agent_call_id) return false;
  return (
    draft.traceStepId === undefined &&
    typeof draft.thinking === 'string' &&
    draft.thinking.trim() === '' &&
    typeof draft.content === 'string' &&
    draft.content.trim() !== ''
  );
}

export function renderActionSlice(
  actions: readonly SubAgentGroupable[],
  keyPrefix: string,
  inSubAgent: boolean,
  isStreaming: boolean,
  liveNowMs: number | undefined,
  ownerRunName?: string,
): ReactNode {
  const drafts = actions.map((action) => asDraft(action));
  return (
    <PipelineActionList
      actions={drafts}
      keyPrefix={keyPrefix}
      isStreaming={isStreaming}
      liveNowMs={liveNowMs}
      ownerRunName={ownerRunName}
      renderFallbackAction={(draft, key) =>
        renderTimelineAction(draft as unknown as SubAgentGroupable, key, inSubAgent, isStreaming, liveNowMs)
      }
    />
  );
}

export function renderCoordActions(
  actions: readonly SubAgentGroupable[],
  blockIndex: number,
  isStreaming: boolean,
  liveNowMs: number | undefined,
  matchedByAction: ReadonlyMap<SubAgentGroupable, CloudSubAgentLane>,
  subAgents: readonly CloudSubAgentLane[] | undefined,
): ReactNode[] {
  const nodes: ReactNode[] = [];
  for (let i = 0; i < actions.length; ) {
    const action = actions[i]!;
    const matchedLane = matchedByAction.get(action);
    if (matchedLane) {
      const lanes: CloudSubAgentLane[] = [matchedLane];
      let next = i + 1;
      while (next < actions.length) {
        const nextLane = matchedByAction.get(actions[next]!);
        if (!nextLane) break;
        lanes.push(nextLane);
        next += 1;
      }
      nodes.push(<CloudSubAgentGroup key={`coord-${blockIndex}-spawn-${lanes[0]!.agentId}`} lanes={lanes} />);
      i = next;
      continue;
    }
    if (isCloseAgentAction(action)) {
      nodes.push(
        <CloseAgentMessageRow
          key={`coord-${blockIndex}-close-${actionKey(action, i)}`}
          action={asDraft(action)}
          subAgents={subAgents}
        />,
      );
      i += 1;
      continue;
    }
    let sliceEnd = i + 1;
    while (sliceEnd < actions.length) {
      const candidate = actions[sliceEnd]!;
      if (matchedByAction.has(candidate) || isCloseAgentAction(candidate)) break;
      sliceEnd += 1;
    }
    const slice = actions.slice(i, sliceEnd);
    nodes.push(
      <PipelineActionList
        key={`coord-${blockIndex}-pipe-${i}`}
        actions={slice.map((item) => asDraft(item))}
        keyPrefix={`coord-${blockIndex}-${i}`}
        isStreaming={isStreaming}
        liveNowMs={liveNowMs}
        renderFallbackAction={(draft, key) =>
          renderTimelineAction(draft as unknown as SubAgentGroupable, key, false, isStreaming, liveNowMs)
        }
      />,
    );
    i = sliceEnd;
  }
  return nodes;
}
