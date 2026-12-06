/**
 * Split out of `ApplicationAnswer.tsx` to stay under the file-length budget
 * (§3.5) — the tool-call/thinking-step view: coordinator-level actions
 * render flat via `ActionView`, sub-agent-grouped actions render in
 * `SubAgentAccordion`. A minimal stand-in for the baseline's
 * `ApplicationThinkView` (full streaming-liveness parity is out of scope,
 * see `ApplicationAnswer.tsx`'s module doc).
 */
import type { ReactNode, SyntheticEvent } from 'react';

import type { BlockedNotice } from '@elitea/client-core/stream';
import { memo, useCallback, useEffect, useMemo, useState } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BasicAccordion } from '@/shared/ui/BasicAccordion';

import { ActionView } from '../ActionView';
import type { ActionViewProps } from '../ActionView';
import { SubAgentAccordion } from '../sub-agent-section/SubAgentAccordion';
import type { SubAgentTool } from '../sub-agent-section/subAgentIcon.helpers';

import { convertJsonToString } from '@/shared/lib/json';
import type { ToolActionDraft } from '@/entities/message/lib/toolActions';

import { actionBlockedNotice } from '../../lib/answerBlockedNotices';
import { formatActionsDuration, isOrchestratorPlumbingAction, isReasoningAction } from '../../lib/stepCategory';
import { partitionActionsIntoBlocks } from '../../lib/subAgentGrouping';
import type { PartitionedBlock, SubAgentGroupable } from '../../lib/subAgentGrouping';
import { subAgentActionOutputText } from '../../lib/subAgentActionOutput';
import type { SubAgentTypeByName } from '../../lib/approvalBuckets';
import {
  blockRunning,
  classifyWrapper,
  decorateSubBlocks,
  deriveActionInstanceKey,
  deriveActionName,
  hasMapFanout,
  instanceStatus,
  MAX_UNGROUPED_INSTANCES,
  resolveDelegationMode,
  STATUS_ORDER,
  statusLabel,
  type DecoratedSub,
  type InstanceStatus,
  type SubBlock,
} from '../../lib/thinkingBlocks.helpers';
import { calmBracketGroupSx, calmGroupHeaderSx, calmOuterAccordionSlotSx, calmTimelineRailSx } from './CalmActivity.styles';
import { StepCategoryIcon } from './StepCategoryIcon';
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
    // A refused call's notice (ADR-0058 E6.3): ActionView shows it at the call.
    ...withBlockedNotice(actionBlockedNotice(draft)),
    ...(draft.created_at ? { created_at: draft.created_at } : {}),
    ...(draft.ended_at ? { ended_at: draft.ended_at } : {}),
    // A restored pin's row identity: this mapper is an explicit WHITELIST, so
    // a field left out here is a field the modal can never see (#951).
    ...(draft.traceStepId !== undefined ? { traceStepId: draft.traceStepId } : {}),
    ...(draft.traceMessageGroupId !== undefined ? { traceMessageGroupId: draft.traceMessageGroupId } : {}),
  };
}

const ActionRow = memo(function ActionRow({ action, inSubAgent = false }: {
  readonly action: SubAgentGroupable;
  readonly inSubAgent?: boolean;
}): ReactNode {
  const draft = asDraft(action);
  // Memoize payload formatting per raw `toolOutputs` reference so completed rows skip `JSON.stringify` while sibling actions stream.
  const toolOutputs = useMemo(() => {
    if (draft.toolOutputs === undefined) return undefined;
    return inSubAgent ? subAgentActionOutputText(draft.toolOutputs) : convertJsonToString(draft.toolOutputs);
  }, [draft.toolOutputs, inSubAgent]);
  const viewAction = useMemo(() => toActionViewAction(draft, toolOutputs), [draft, toolOutputs]);
  return <ActionView action={viewAction} />;
});

export function swarmChildContent(action: SubAgentGroupable): string {
  const draft = asDraft(action);
  if (typeof draft.content === 'string' && draft.content) return draft.content;
  if (typeof draft.toolOutputs === 'string') return draft.toolOutputs;
  return draft.toolOutputs !== undefined ? convertJsonToString(draft.toolOutputs) : '';
}

/** @public Props for `ApplicationAnswerThinking`. */
export interface ApplicationAnswerThinkingProps {
  readonly actions: readonly SubAgentGroupable[];
  /** True only while work is really running; a parked (all-paused) turn is not streaming. */
  readonly isStreaming?: boolean;
  /** The participant's tools — header icons (reference `resolveSubAgentIcon`). */
  readonly tools?: readonly SubAgentTool[] | undefined;
  readonly subAgentTypeByName?: SubAgentTypeByName | undefined;
  /** Instance keys (`getSubAgentInstanceKey` shape) that own a still-pending card. */
  readonly pendingInstanceKeys?: ReadonlySet<string> | undefined;
}

function renderTimelineAction(
  action: SubAgentGroupable,
  key: string,
  inSubAgent: boolean,
  isStreaming: boolean,
  liveNowMs: number | undefined,
): ReactNode {
  const draft = asDraft(action);
  if (isReasoningAction(draft)) {
    return (
      <ThoughtBurstRow
        key={key}
        action={draft}
        isStreaming={isStreaming}
        liveNowMs={liveNowMs}
      />
    );
  }
  return <ActionRow key={key} action={action} inSubAgent={inSubAgent} />;
}

function isNonThinkingStep(draft: ToolActionDraft): boolean {
  if (!isReasoningAction(draft)) return false;
  if (draft.isError || draft.status === 'error') return false;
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

function ThinkBlocks({ blocks, decorated, isStreaming, tools, pendingInstanceKeys, liveNowMs }: {
  readonly blocks: readonly PartitionedBlock[];
  readonly decorated: ReadonlyMap<string, DecoratedSub>;
  readonly isStreaming: boolean;
  readonly tools: readonly SubAgentTool[] | undefined;
  readonly pendingInstanceKeys: ReadonlySet<string> | undefined;
  readonly liveNowMs: number | undefined;
}): ReactNode {
  const isPaused = (block: SubBlock): boolean => block.pausedForResume || Boolean(pendingInstanceKeys?.has(block.instanceKey));
  const instance = (block: SubBlock): ReactNode => {
    const entry = decorated.get(block.instanceKey);
    return (
      <SubAgentAccordion
        key={`sa-${block.instanceKey}`}
        name={block.name}
        label={entry?.label}
        tools={tools}
        agentType={entry?.agentType}
        instanceKey={block.instanceKey}
        delegationMode={resolveDelegationMode(block, entry?.agentType)}
        running={isStreaming && blockRunning(block)}
        paused={isPaused(block)}
      >
        {block.actions.map((action, actionIndex) =>
          renderTimelineAction(action, `${block.instanceKey}-${actionKey(action, actionIndex)}`, true, isStreaming, liveNowMs),
        )}
      </SubAgentAccordion>
    );
  };
  const single = (block: PartitionedBlock, index: number): ReactNode => {
    if (block.kind === 'coord') {
      return block.actions.map((action, actionIndex) =>
        renderTimelineAction(action, `coord-${index}-${actionKey(action, actionIndex)}`, false, isStreaming, liveNowMs),
      );
    }
    return instance(block);
  };
  // A Map's items all run one worker while the Map node runs, so they form
  // one contiguous run of same-name instances. A run of more than 16 is
  // grouped by status in its own place; shorter runs, other fan-outs and
  // calls separated by coordinator steps keep their rows, live and after a
  // reload alike.
  const statusGroups = (run: readonly SubBlock[], key: string): ReactNode => {
    const groups = new Map<InstanceStatus, SubBlock[]>();
    for (const block of run) {
      const status = instanceStatus(block, isStreaming, isPaused(block));
      groups.set(status, [...(groups.get(status) ?? []), block]);
    }
    return (
      <SubAgentAccordion key={`group-${key}`} name={run[0]?.name ?? ''} tools={tools} defaultExpanded
        running={groups.has('running')} paused={groups.has('waiting')}>
        {STATUS_ORDER.filter((status) => groups.has(status)).map((status) => {
          const members = groups.get(status) ?? [];
          return (
            <SubAgentAccordion key={`group-${key}-${status}`} name={statusLabel(status, members.length)}
              running={status === 'running'} paused={status === 'waiting'}>
              {members.map(instance)}
            </SubAgentAccordion>
          );
        })}
      </SubAgentAccordion>
    );
  };
  const rendered: ReactNode[] = [];
  for (let index = 0; index < blocks.length;) {
    const block = blocks[index]!;
    if (block.kind === 'sub') {
      let nextSame = index + 1;
      while (nextSame < blocks.length) {
        const candidate = blocks[nextSame]!;
        if (candidate.kind !== 'sub' || candidate.name !== block.name) break;
        nextSame += 1;
      }
      const sameNameRun = blocks.slice(index, nextSame) as SubBlock[];
      if (sameNameRun.length > MAX_UNGROUPED_INSTANCES) {
        rendered.push(statusGroups(sameNameRun, block.instanceKey));
        index = nextSame;
        continue;
      }
      let nextAnySub = index + 1;
      while (nextAnySub < blocks.length) {
        const candidate = blocks[nextAnySub]!;
        if (candidate.kind !== 'sub') break;
        let lookahead = nextAnySub + 1;
        while (lookahead < blocks.length) {
          const lookBlk = blocks[lookahead]!;
          if (lookBlk.kind !== 'sub' || lookBlk.name !== candidate.name) break;
          lookahead += 1;
        }
        if (lookahead - nextAnySub > MAX_UNGROUPED_INSTANCES) break;
        nextAnySub += 1;
      }
      const parallelRun = blocks.slice(index, nextAnySub) as SubBlock[];
      if (parallelRun.length >= 2) {
        const isMap = hasMapFanout(parallelRun);
        rendered.push(
          <Box
            key={`fanout-${block.instanceKey}`}
            data-testid={isMap ? 'chat-fanout-map-group' : 'chat-fanout-parallel-group'}
            sx={calmBracketGroupSx}
          >
            <Box sx={calmGroupHeaderSx}>
              <StepCategoryIcon category={isMap ? 'map_reduce' : 'parallel'} />
              <Typography
                variant="labelSmall"
                sx={(theme: Theme) => ({
                  fontWeight: 500,
                  color: isMap ? theme.vars.palette.role.aiText : theme.vars.palette.role.signal,
                })}
              >
                {isMap
                  ? t('features.chatMessages.fanoutMapStage', 'Map → Reduce · {{count}} items', { count: parallelRun.length })
                  : t('features.chatMessages.fanoutParallel', 'Parallel · {{count}} concurrent runs', { count: parallelRun.length })}
              </Typography>
            </Box>
            {parallelRun.map(instance)}
          </Box>,
        );
        index = nextAnySub;
        continue;
      }
    }
    rendered.push(single(block, index));
    index += 1;
  }
  return rendered;
}

export function ApplicationAnswerThinking({
  actions,
  isStreaming = false,
  tools,
  subAgentTypeByName,
  pendingInstanceKeys,
}: ApplicationAnswerThinkingProps): ReactNode {
  /*
   * The panel's own open state is always defined, so the accordion stays
   * controlled for its whole life (MUI fixes controlled-vs-uncontrolled on
   * first render). Folded to its one line — while the model is still
   * thinking too — until the reader opens it.
   */
  const [openedByReader, setOpenedByReader] = useState(false);
  const [liveNowMs, setLiveNowMs] = useState<number | undefined>(() => (isStreaming ? Date.now() : undefined));

  useEffect(() => {
    if (!isStreaming) {
      setLiveNowMs(undefined);
      return;
    }
    setLiveNowMs(Date.now());
    const timer = window.setInterval(() => setLiveNowMs(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [isStreaming]);

  const handleToggle = useCallback((_event: SyntheticEvent, value: boolean) => {
    setOpenedByReader(value);
  }, []);

  const visibleActions = useMemo(
    () =>
      actions.filter((action) => {
        const draft = asDraft(action);
        return !isOrchestratorPlumbingAction(draft) && !isNonThinkingStep(draft);
      }),
    [actions],
  );
  const blocks = useMemo(
    () => partitionActionsIntoBlocks(visibleActions, { deriveName: deriveActionName, deriveInstanceKey: deriveActionInstanceKey, classifyWrapper }),
    [visibleActions],
  );
  const decorated = useMemo(() => decorateSubBlocks(blocks, subAgentTypeByName), [blocks, subAgentTypeByName]);
  const duration = useMemo(
    () => formatActionsDuration(actions as readonly ToolActionDraft[], isStreaming, liveNowMs),
    [actions, isStreaming, liveNowMs],
  );

  if (!visibleActions.length) return null;

  return (
    <BasicAccordion
      data-testid="chat-answer-thought-accordion"
      uppercase={false}
      showMode="left"
      defaultExpanded={false}
      expanded={openedByReader}
      onChange={handleToggle}
      slotSx={calmOuterAccordionSlotSx}
      items={[
        {
          title: t('features.chatMessages.workedFor', 'Worked for {{duration}}', { duration }),
          content: (
            <Box sx={calmTimelineRailSx}>
              <ThinkBlocks
                blocks={blocks}
                decorated={decorated}
                isStreaming={isStreaming}
                tools={tools}
                pendingInstanceKeys={pendingInstanceKeys}
                liveNowMs={liveNowMs}
              />
            </Box>
          ),
        },
      ]}
    />
  );
}
