/**
 * Split out of `ApplicationAnswer.tsx` to stay under the file-length budget
 * (§3.5) — the tool-call/thinking-step view: coordinator-level actions
 * render flat via `ActionView`, sub-agent-grouped actions render in
 * `SubAgentAccordion`. A minimal stand-in for the baseline's
 * `ApplicationThinkView` (full streaming-liveness parity is out of scope,
 * see `ApplicationAnswer.tsx`'s module doc).
 */
import type { ReactNode, SyntheticEvent } from 'react';

import type { CloudSubAgentLane } from '@elitea/client-core/stream';
import { useCallback, useEffect, useMemo, useState } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BasicAccordion } from '@/shared/ui/BasicAccordion';

import { SubAgentAccordion } from '../sub-agent-section/SubAgentAccordion';
import type { SubAgentTool } from '../sub-agent-section/subAgentIcon.helpers';

import type { ToolActionDraft } from '@/entities/message/lib/toolActions';
import { convertJsonToString } from '@/shared/lib/json';

import { formatActionsDuration, isOrchestratorPlumbingAction, isReasoningAction } from '../../lib/stepCategory';
import { matchSubAgentLanesToActions } from '../../lib/subAgentAnchors';
import { partitionActionsIntoBlocks } from '../../lib/subAgentGrouping';
import type { PartitionedBlock, SubAgentGroupable } from '../../lib/subAgentGrouping';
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
import {
  asDraft,
  isNonThinkingStep,
  renderActionSlice,
  renderCoordActions,
} from './ApplicationAnswerThinkingTimeline';
import { calmBracketGroupSx, calmGroupHeaderSx, calmOuterAccordionSlotSx, calmTimelineRailSx } from './CalmActivity.styles';
import { MapReduceCard } from './MapReduceCard';
import { StepCategoryIcon } from './StepCategoryIcon';

export { actionKey, asDraft } from './ApplicationAnswerThinkingTimeline';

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
  /** Cloud sub-agent lanes (`answer.subAgents`) anchored chronologically to `spawn_agent` calls. */
  readonly subAgents?: readonly CloudSubAgentLane[] | undefined;
}

function ThinkBlocks({ blocks, decorated, isStreaming, tools, pendingInstanceKeys, liveNowMs, matchedByAction, subAgents }: {
  readonly blocks: readonly PartitionedBlock[];
  readonly decorated: ReadonlyMap<string, DecoratedSub>;
  readonly isStreaming: boolean;
  readonly tools: readonly SubAgentTool[] | undefined;
  readonly pendingInstanceKeys: ReadonlySet<string> | undefined;
  readonly liveNowMs: number | undefined;
  readonly matchedByAction: ReadonlyMap<SubAgentGroupable, CloudSubAgentLane>;
  readonly subAgents: readonly CloudSubAgentLane[] | undefined;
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
        {renderActionSlice(block.actions, block.instanceKey, true, isStreaming, liveNowMs)}
      </SubAgentAccordion>
    );
  };
  const single = (block: PartitionedBlock, index: number): ReactNode => {
    if (block.kind === 'coord') {
      return renderCoordActions(block.actions, index, isStreaming, liveNowMs, matchedByAction, subAgents);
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
      if (hasMapFanout(sameNameRun)) {
        rendered.push(
          <MapReduceCard
            key={`map-${block.instanceKey}`}
            blocks={sameNameRun}
            decorated={decorated}
            isStreaming={isStreaming}
            pendingInstanceKeys={pendingInstanceKeys}
            renderInlineWorker={instance}
          />,
        );
        index = nextSame;
        continue;
      }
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
        if (isMap) {
          rendered.push(
            <MapReduceCard
              key={`fanout-${block.instanceKey}`}
              blocks={parallelRun}
              decorated={decorated}
              isStreaming={isStreaming}
              pendingInstanceKeys={pendingInstanceKeys}
              renderInlineWorker={instance}
            />,
          );
        } else {
          rendered.push(
            <Box
              key={`fanout-${block.instanceKey}`}
              data-testid="chat-fanout-parallel-group"
              sx={calmBracketGroupSx}
            >
              <Box sx={calmGroupHeaderSx}>
                <StepCategoryIcon category="parallel" />
                <Typography
                  variant="labelSmall"
                  sx={(theme: Theme) => ({
                    fontWeight: 500,
                    color: theme.vars.palette.role.signal,
                  })}
                >
                  {t('features.chatMessages.fanoutParallel', 'Parallel · {{count}} concurrent runs', { count: parallelRun.length })}
                </Typography>
              </Box>
              {parallelRun.map(instance)}
            </Box>,
          );
        }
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
  subAgents,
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

  const { matchedByAction } = useMemo(
    () => matchSubAgentLanesToActions(actions, subAgents),
    [actions, subAgents],
  );
  const { visibleActions, durationActions } = useMemo(() => {
    const lastWorkIndex = actions.reduce(
      (last, action, index) => (matchedByAction.has(action) || !isReasoningAction(asDraft(action)) ? index : last),
      -1,
    );
    const hasFollowingWorkAt = (index: number): boolean => index < lastWorkIndex;
    const visible = actions.filter((action, index) => {
      if (matchedByAction.has(action)) return true;
      const draft = asDraft(action);
      return !isOrchestratorPlumbingAction(draft) && !isNonThinkingStep(draft, hasFollowingWorkAt(index));
    });
    const dur = (actions as readonly ToolActionDraft[]).filter(
      (action, index) => !isNonThinkingStep(action, hasFollowingWorkAt(index)),
    );
    return { visibleActions: visible, durationActions: dur };
  }, [actions, matchedByAction]);
  const blocks = useMemo(
    () => partitionActionsIntoBlocks(visibleActions, { deriveName: deriveActionName, deriveInstanceKey: deriveActionInstanceKey, classifyWrapper }),
    [visibleActions],
  );
  const decorated = useMemo(() => decorateSubBlocks(blocks, subAgentTypeByName), [blocks, subAgentTypeByName]);
  const duration = useMemo(
    () => formatActionsDuration(durationActions, isStreaming, liveNowMs),
    [durationActions, isStreaming, liveNowMs],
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
                matchedByAction={matchedByAction}
                subAgents={subAgents}
              />
            </Box>
          ),
        },
      ]}
    />
  );
}
