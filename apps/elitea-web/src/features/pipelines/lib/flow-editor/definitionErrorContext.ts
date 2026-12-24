import { createContext, useContext } from 'react';

import { getDefinitionTestReason } from './helpers/pipelineReadiness.helpers';

/**
 * What the version validator says about the pipeline on screen: the first
 * refusal a run would answer with (issue 4245). `null` while the definition is
 * valid, not yet checked, or the answer carries none.
 */
export interface PipelineDefinitionErrorState {
  /** The full sentence the server wrote. */
  readonly message: string;
  /** The node's id when the refusal names one. */
  readonly node: string | undefined;
  /** The reason without the place, for the node's own marker. */
  readonly reason: string | undefined;
}

/** Provided by `PipelineDefinitionErrorScope` around the editor panel; read by the alert, the Test button and the node cards. */
export const PipelineDefinitionErrorContext = createContext<PipelineDefinitionErrorState | null>(null);

export function usePipelineDefinitionError(): PipelineDefinitionErrorState | null {
  return useContext(PipelineDefinitionErrorContext);
}

/** The text a node card shows for itself: the definition error's reason when it names this node, else nothing. */
export function definitionIssueForNode(error: PipelineDefinitionErrorState | null, nodeId: string): readonly string[] {
  if (error === null || error.node !== nodeId) return [];
  return [error.reason ?? error.message];
}

/** The Test button's reason: the reason it already had, else the definition error's sentence while a Test button is shown (issue 4245). */
export function useTestReasonWithDefinitionError(baseReason: string, hasTestButton: boolean): string {
  const error = usePipelineDefinitionError();
  if (baseReason !== '' || !hasTestButton || error === null) return baseReason;
  return getDefinitionTestReason(error.message);
}
