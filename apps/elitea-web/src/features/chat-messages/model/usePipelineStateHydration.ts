import { useMemo } from 'react';

import {
  parseBoundedJsonRecord,
  type PipelineStateMeta,
} from '../lib/pipelineStateView';
import { useTraceStepDetail } from './traceStepDetail';

/**
 * Lazily hydrates persisted `pipeline_state` `tool_output` JSON via
 * `useTraceStepDetail` on F5 reload when the user opens the `State` tab or
 * `Final state` disclosure.
 */
export function usePipelineStateHydration(
  state: Readonly<Record<string, unknown>> | undefined,
  meta: PipelineStateMeta | undefined,
  active: boolean,
): {
  readonly state: Readonly<Record<string, unknown>> | undefined;
  readonly writers: Readonly<Record<string, string>> | undefined;
  readonly isHydrating: boolean;
} {
  const hasStateKeys = Boolean(state && Object.keys(state).length > 0);
  const stepIdentity =
    meta?.traceStepId !== undefined && meta?.traceMessageGroupId !== undefined
      ? { traceStepId: meta.traceStepId, traceMessageGroupId: meta.traceMessageGroupId }
      : undefined;
  const needsFetch = active && !hasStateKeys && stepIdentity !== undefined;
  const detail = useTraceStepDetail(stepIdentity, needsFetch);

  const hydratedState = useMemo(
    () => (hasStateKeys ? state : parseBoundedJsonRecord(detail?.output)),
    [detail?.output, hasStateKeys, state],
  );

  return {
    state: hydratedState,
    writers: meta?.writers,
    isHydrating: needsFetch && detail === undefined,
  };
}
