/**
 * Issue 4245: the pipeline editor shows what the version validator says about
 * the definition, so a user learns it before a run starts.
 *
 * Reads the SAME query the editor's `ApplicationValidator` and the agent page's
 * toolkit card read (same key, one request per version) and takes the first
 * `definition_errors` entry. It is not keyed by toolkit: a definition error
 * belongs to the pipeline, optionally to one node.
 *
 * It refetches when the saved snapshot of the YAML changes (a save, or a load of
 * another version), so a fixed definition clears the alert. It never blocks a
 * save: nothing here is read by the save button.
 */
import { useEffect, useRef } from 'react';

import { useQuery } from '@tanstack/react-query';

import { getValidateApplicationVersionQueryOptions } from '@/shared/api/generated/applications/applications';
import type { VersionDefinitionError } from '@/shared/api/generated/model';

import type { PipelineDefinitionErrorState } from '../flow-editor/definitionErrorContext';
import { usePipelineYamlStore } from '../../model/pipelineYamlStore';
import { wireIdOrNone, type AgentId, type VersionId } from '@elitea/client-core/ids';

interface DefinitionErrorScope {
  readonly projectId: string | undefined;
  readonly applicationId: AgentId | undefined;
  readonly versionId: VersionId | undefined;
}

/** The state for one wire entry; `undefined` when the answer holds none or an empty sentence. */
export function toDefinitionErrorState(entries: readonly VersionDefinitionError[] | undefined): PipelineDefinitionErrorState | null {
  const first = entries?.find((entry) => entry.message !== '');
  if (first === undefined) return null;
  return { message: first.message, node: first.node, reason: first.reason };
}

export function usePipelineDefinitionErrorQuery(scope: DefinitionErrorScope): PipelineDefinitionErrorState | null {
  const { projectId, applicationId, versionId } = scope;
  const enabled = projectId !== undefined && applicationId !== undefined && versionId !== undefined;
  const query = useQuery(
    getValidateApplicationVersionQueryOptions(projectId ?? '', wireIdOrNone(applicationId) ?? 0, wireIdOrNone(versionId) ?? 0, {
      query: { enabled },
    }),
  );
  const { refetch } = query;
  const savedYaml = usePipelineYamlStore((state) => state.initYamlCode);
  const lastSeen = useRef(savedYaml);
  useEffect(() => {
    if (lastSeen.current === savedYaml) return;
    lastSeen.current = savedYaml;
    if (enabled) void refetch();
  }, [savedYaml, enabled, refetch]);

  // A non-200 answer is thrown by the client, so `status` is 200 here in practice.
  const answer = query.data;
  return toDefinitionErrorState(answer?.status === 200 ? answer.data.definition_errors : undefined);
}
