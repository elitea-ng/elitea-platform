import { useCallback, useState } from 'react';

import { useSelectedProjectId } from '../../api/useSelectedProjectId';
import { resolveToolkitId, setToolkitRelation } from '../toolRelation';
import type { AgentToolAssociation } from '../types';
import type { AgentId, VersionId } from '@elitea/client-core/ids';

/**
 * Persists "Keep ready" of ONE attached toolkit (ADR-0073), the way
 * `useSaveSelectedTools` persists its tool list: an immediate write on the
 * relation, the local mirror changed first and rolled back when the write
 * fails, so the switch never shows a value the server did not store. The
 * request carries only `keep_ready`: it does not touch the selection.
 */
export interface UseSaveKeepReadyParams {
  readonly tool: AgentToolAssociation;
  readonly index: number;
  readonly applicationId: AgentId | undefined;
  readonly versionId: VersionId | undefined;
  readonly tools: readonly AgentToolAssociation[];
  readonly onToolsChange: (tools: readonly AgentToolAssociation[]) => void;
}

export function useSaveKeepReady({ tool, index, applicationId, versionId, tools, onToolsChange }: UseSaveKeepReadyParams): {
  readonly onKeepReadyChange: (keepReady: boolean) => void;
  readonly saveError: unknown;
} {
  const projectId = useSelectedProjectId();
  const [saveError, setSaveError] = useState<unknown>(undefined);

  const onKeepReadyChange = useCallback(
    (keepReady: boolean) => {
      const previous = tools;
      onToolsChange(tools.map((entry, entryIndex) => (entryIndex === index ? { ...entry, keep_ready: keepReady } : entry)));
      const toolkitId = resolveToolkitId(tool);
      if (!projectId || applicationId === undefined || versionId === undefined || toolkitId === undefined) {
        onToolsChange(previous);
        setSaveError(new Error('keep ready cannot be saved without a project, application and version'));
        return;
      }
      setSaveError(undefined);
      void setToolkitRelation({ projectId, applicationId, versionId, toolkitId, hasRelation: true, keepReady }).catch((error: unknown) => {
        onToolsChange(previous);
        setSaveError(error);
      });
    },
    [applicationId, index, onToolsChange, projectId, tool, tools, versionId],
  );

  return { onKeepReadyChange, saveError };
}
