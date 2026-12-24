/** React-query bindings for the authoring calls (issues 4137, 4138 and 4139). */
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import type { EvalDatasetCaseFromTurnRequest } from '@/shared/api/generated/model';

import {
  addCaseFromTurn,
  draftDimensions,
  fetchCaseSources,
  importCases,
  type CaseSourceQuery,
} from '../api/evaluationAuthoringApi';
import { evalRunQueryKeys } from './useEvalRuns';
import type { AgentId, VersionId } from '@elitea/client-core/ids';

export function useCaseSources(projectId: string | undefined, applicationId: AgentId, query: CaseSourceQuery) {
  return useQuery({
    // Outside the dataset namespace: a stored case does not change the chats.
    queryKey: ['evalCaseSources', projectId ?? '', applicationId, query],
    queryFn: () => fetchCaseSources(projectId ?? '', applicationId, query),
    enabled: projectId !== undefined && projectId !== '',
    placeholderData: keepPreviousData,
  });
}

export function useCaseSourceMutations(projectId: string | undefined, datasetId: string) {
  const queryClient = useQueryClient();
  const onSuccess = (): Promise<void> =>
    queryClient.invalidateQueries({ queryKey: evalRunQueryKeys.datasets(projectId ?? '') });
  return {
    importFile: useMutation({
      mutationFn: (file: File) => importCases(projectId ?? '', datasetId, file),
      onSuccess,
    }),
    addFromTurn: useMutation({
      mutationFn: (request: EvalDatasetCaseFromTurnRequest) => addCaseFromTurn(projectId ?? '', datasetId, request),
      onSuccess,
    }),
  };
}

interface DraftArgs {
  readonly applicationVersionId: VersionId;
  readonly description: string;
}

export function useDraftDimensions(projectId: string | undefined) {
  return useMutation({
    mutationFn: (args: DraftArgs) => draftDimensions(projectId ?? '', args.applicationVersionId, args.description),
  });
}
