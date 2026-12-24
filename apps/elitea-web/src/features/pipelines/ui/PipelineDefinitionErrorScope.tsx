import type { ReactNode } from 'react';
import { useContext, useMemo } from 'react';

import { PipelineDefinitionErrorContext } from '../lib/flow-editor/definitionErrorContext';
import { PipelineTriggerScopeContext } from '../lib/flow-editor/flowEditorContext';
import { usePipelineDefinitionErrorQuery } from '../lib/hooks/usePipelineDefinitionErrorQuery';
import type { AgentId } from '@elitea/client-core/ids';

interface PipelineDefinitionErrorScopeProps {
  readonly applicationId: AgentId | undefined;
  readonly children: ReactNode;
}

/** Runs the validator read once for the editor panel and publishes the first definition error to its alert, Test button and node cards (issue 4245). Takes the project and version from the trigger scope the editor already provides. */
export function PipelineDefinitionErrorScope({ applicationId, children }: PipelineDefinitionErrorScopeProps): ReactNode {
  const scope = useContext(PipelineTriggerScopeContext);
  const error = usePipelineDefinitionErrorQuery({
    projectId: scope?.projectId,
    applicationId,
    versionId: scope?.versionId,
  });
  const value = useMemo(() => error, [error]);
  return <PipelineDefinitionErrorContext.Provider value={value}>{children}</PipelineDefinitionErrorContext.Provider>;
}
