/** Mutations behind the Enhance with AI wizard. */
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import type { EvalEnhanceProposal } from '@/shared/api/generated/model';

import { applyEnhancement, fetchVersionBase, requestEnhancement, type Acceptance } from '../api/evaluationInsightsApi';
import type { EvalDimension } from './types';

export function useEnhanceRun(projectId: string | undefined) {
  return useMutation({
    mutationFn: (runId: string) => requestEnhancement(projectId ?? '', runId),
  });
}

interface ApplyArgs {
  readonly proposal: EvalEnhanceProposal;
  readonly accepted: Acceptance;
  readonly library: readonly EvalDimension[];
}

export function useApplyEnhancement(projectId: string | undefined) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (args: ApplyArgs) => applyEnhancement(projectId ?? '', args.proposal, args.accepted, args.library),
    // The writes touch dimensions, datasets and the agent's versions, so every
    // namespace the evaluation tab reads is refreshed.
    onSettled: async () => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['evalDimensions', projectId ?? ''] }),
        queryClient.invalidateQueries({ queryKey: ['evalDatasets', projectId ?? ''] }),
      ]);
    },
  });
}

function hasPatch(proposal: EvalEnhanceProposal | undefined): boolean {
  return proposal?.instruction_patch !== null && proposal?.instruction_patch !== undefined;
}

function isId(value: string | null | undefined): value is string {
  return value !== null && value !== undefined;
}

/** The pinned version: its instructions to diff against, and its status for the in-place choice. */
export function useVersionBase(projectId: string | undefined, proposal: EvalEnhanceProposal | undefined) {
  const applicationId = proposal?.application_id;
  const versionId = proposal?.application_version_id;
  return useQuery({
    queryKey: ['evalRuns', projectId ?? '', 'versionInstructions', applicationId, versionId],
    queryFn: () => fetchVersionBase(projectId ?? '', applicationId ?? '', versionId ?? ''),
    enabled: projectId !== undefined && projectId !== '' && isId(applicationId) && isId(versionId) && hasPatch(proposal),
    retry: false,
  });
}
