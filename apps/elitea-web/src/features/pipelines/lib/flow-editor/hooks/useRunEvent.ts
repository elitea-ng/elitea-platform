/**
 * Ported from `apps/elitea-ui/src/[fsd]/features/pipelines/flow-editor/lib/
 * hooks/useRunEvent.hooks.js` (159 lines, unit A2d) — accumulates streamed
 * socket run events into the "Run N details" timeline node shown on the
 * canvas while a pipeline executes.
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';

import { isRootNodeRecoveryOwner, nodeRecoveryFromEvent } from '@/shared/lib/nodeRecovery';
import { PipelineStatus } from '../constants/flowEditor.constants';
import { parseRunEvent } from '../helpers/parseRunsByEvent.helpers';
import type { RunPipelineStatus, RunSocketEvent } from '../helpers/parseRunsByEvent.support';
import type { YamlPipelineDocument } from '../helpers/pipelineFlow.types';
import type { FlowNode, SetFlowNodes } from '../reactFlowTypes';

/**
 * Updates `data.isPerforming` only on the 0–2 nodes whose performing status
 * actually transitions, returning the exact `prev` array reference when no
 * node changed so unaffected canvas nodes and edges never re-render.
 */
function applyPerformingNodeId(prev: FlowNode[], activeNodeId: string | undefined): FlowNode[] {
  const matchedActiveId = activeNodeId
    ? prev.find(node => node.id === activeNodeId || node.id.replaceAll(' ', '') === activeNodeId)?.id
    : undefined;
  let changed = false;
  const next = prev.map(node => {
    const nextPerforming = node.id === matchedActiveId ? true : undefined;
    if (node.data.isPerforming === nextPerforming) return node;
    changed = true;
    return {
      ...node,
      data: { ...node.data, isPerforming: nextPerforming },
    } as unknown as FlowNode;
  });
  return changed ? next : prev;
}

function upsertPipelineRunNode(
  prev: readonly RunPipelineStatus[],
  status: RunPipelineStatus | null,
): readonly RunPipelineStatus[] {
  if (!status) return prev;
  const snapshot = { ...status, data: { ...status.data, timeline: [...status.data.timeline] } };
  return prev.some(node => node.id === status.id)
    ? prev.map(node => (node.id !== status.id ? node : { ...node, ...snapshot }))
    : [...prev, snapshot];
}

function resolveRunIdentity(event: RunSocketEvent): { responseId: string; generation: string } | undefined {
  return event.message_id && event.execution_generation
    ? { responseId: event.message_id, generation: event.execution_generation }
    : undefined;
}

export interface UseRunEventResult {
  readonly deleteRunNode: (id: string) => void;
  readonly deleteAllRunNodes: () => void;
  readonly onStopRun: (id: string) => void;
  readonly onRcvAgentEvent: (event: RunSocketEvent) => void;
  readonly onResetRunParseStatus: () => void;
  readonly isRunningPipeline: boolean;
  readonly pipelineRunNodes: readonly RunPipelineStatus[];
}

export function useRunEvent(setFlowNodes: SetFlowNodes, yamlJsonObject: YamlPipelineDocument): UseRunEventResult {
  const [pipelineRunNodes, setPipelineRunNodes] = useState<readonly RunPipelineStatus[]>([]);
  const [isRunningPipeline, setIsRunningPipeline] = useState(false);
  const runPipelineStatusNodeIdRef = useRef<string | undefined>('');
  const activeNodeIdRef = useRef<string | undefined>('');
  const runIdentity = useRef<{ responseId: string; generation: string } | undefined>(undefined);
  const runPipelineStatus = useRef<RunPipelineStatus | null>(null);

  const nextRunName = useMemo(() => {
    for (let index = 0; index < pipelineRunNodes.length + 1; index++) {
      const newName = `Run ${index + 1} details`;
      if (!pipelineRunNodes.find(node => node.data.label === newName)) {
        return newName;
      }
    }
    return 'Run 1 details';
  }, [pipelineRunNodes]);

  const deleteRunNode = useCallback((id: string) => {
    setPipelineRunNodes(prevNodes => prevNodes.filter(node => node.id !== id));
  }, []);

  const clearRunParseStatus = useCallback(() => {
    runIdentity.current = undefined;
    activeNodeIdRef.current = '';
    runPipelineStatusNodeIdRef.current = '';
    runPipelineStatus.current = null;
  }, []);

  const onResetRunParseStatus = useCallback(() => {
    setIsRunningPipeline(false);
    clearRunParseStatus();
  }, [clearRunParseStatus]);

  const onStopRun = useCallback(
    (id: string) => {
      onResetRunParseStatus();
      setPipelineRunNodes(prev =>
        prev.map(node =>
          id !== node.id ? node : { ...node, data: { ...node.data, status: PipelineStatus.Stopped } },
        ),
      );
      setFlowNodes(prev => applyPerformingNodeId(prev, undefined));
    },
    [onResetRunParseStatus, setFlowNodes],
  );

  const deleteAllRunNodes = useCallback(() => {
    setPipelineRunNodes([]);
    onResetRunParseStatus();
    setFlowNodes(prev => applyPerformingNodeId(prev, undefined));
  }, [onResetRunParseStatus, setFlowNodes]);

  const applyRecoveryPause = useCallback((event: RunSocketEvent) => {
    const binding = nodeRecoveryFromEvent(event), identity = runIdentity.current;
    if (!binding || !identity || identity.responseId !== binding.responseMessageId
      || identity.generation !== binding.executionGeneration || !runPipelineStatus.current) return;
    const suspended = runPipelineStatus.current;
    activeNodeIdRef.current = '';
    suspended.data.status = PipelineStatus.Interrupt;
    suspended.data.recoveryPaused = true;
    suspended.data.timeline = suspended.data.timeline.map(step =>
      step.id === binding.receipt.node_id && step.status === PipelineStatus.InProgress
        ? { ...step, status: PipelineStatus.Interrupt } : step);
    setFlowNodes(prev => applyPerformingNodeId(prev, undefined));
    setPipelineRunNodes(prev => prev.map(node => node.id !== suspended.id ? node
      : { ...node, data: { ...suspended.data, timeline: [...suspended.data.timeline] } }));
  }, [setFlowNodes]);

  const applyExecutionFailure = useCallback((event: RunSocketEvent) => {
    const identity = runIdentity.current, terminal = runPipelineStatus.current;
    if (!identity || !terminal || identity.responseId !== event.message_id || identity.generation !== event.execution_generation) return;
    const status = event.code === 'CANCELLED' ? PipelineStatus.Stopped : PipelineStatus.Error;
    terminal.data.status = status;
    terminal.data.recoveryPaused = false;
    if (status === PipelineStatus.Error && typeof event.content === 'string') terminal.data.error = event.content;
    if (status === PipelineStatus.Error && typeof event.code === 'string' && event.code !== '') terminal.data.failureCode = event.code;
    terminal.data.timeline = terminal.data.timeline.map(step =>
      step.status === PipelineStatus.InProgress || step.status === PipelineStatus.Interrupt ? { ...step, status } : step);
    setPipelineRunNodes(prev => prev.map(node => node.id !== terminal.id ? node
      : { ...node, data: { ...terminal.data, timeline: [...terminal.data.timeline] } }));
    setFlowNodes(prev => applyPerformingNodeId(prev, undefined));
    setIsRunningPipeline(false);
    clearRunParseStatus();
  }, [clearRunParseStatus, setFlowNodes]);

  const onRcvAgentEvent = useCallback(
    (event: RunSocketEvent) => {
      if ((event.type === 'agent_start' || event.type === 'start_task') && isRootNodeRecoveryOwner(event.response_metadata)) {
        runIdentity.current = resolveRunIdentity(event);
      }
      if (event.type === 'agent_node_recovery_required') {
        applyRecoveryPause(event);
        return;
      }
      if (event.type === 'execution.failed') {
        applyExecutionFailure(event);
        return;
      }
      const didUpdateRun = parseRunEvent(
        event,
        yamlJsonObject.nodes ?? [],
        yamlJsonObject.interrupt_before ?? [],
        yamlJsonObject.interrupt_after ?? [],
        isRunningPipeline,
        setIsRunningPipeline,
        runPipelineStatusNodeIdRef,
        activeNodeIdRef,
        runPipelineStatus as { current: RunPipelineStatus },
        nextRunName,
      );
      if (didUpdateRun && runPipelineStatus.current) {
        const nextActiveNodeId = activeNodeIdRef.current;
        setFlowNodes(prev => applyPerformingNodeId(prev, nextActiveNodeId));
        setPipelineRunNodes(prev => upsertPipelineRunNode(prev, runPipelineStatus.current));
      }
    },
    [applyExecutionFailure, applyRecoveryPause, isRunningPipeline, nextRunName, setFlowNodes, yamlJsonObject.interrupt_after, yamlJsonObject.interrupt_before, yamlJsonObject.nodes],
  );

  useEffect(() => {
    if (!isRunningPipeline) {
      const timer = setTimeout(() => {
        runPipelineStatus.current = null;
      }, 300);
      return () => clearTimeout(timer);
    }
    return undefined;
  }, [isRunningPipeline]);

  return {
    deleteRunNode,
    deleteAllRunNodes,
    onStopRun,
    onRcvAgentEvent,
    onResetRunParseStatus,
    isRunningPipeline,
    pipelineRunNodes,
  };
}
