import { useMutation, useQuery, useQueryClient, type UseMutationResult } from '@tanstack/react-query';

import { EliteaApiError } from '@/shared/api/generated/mutator';
import { getListApplicationSkillsQueryKey, listApplicationSkills } from '@/shared/api/generated/skills/skills';

import {
  attachSkill,
  detachSkill,
  fetchProjectSkills,
  MAX_SKILLS_PER_AGENT,
  selectAttachedSkills,
  switchSkillVersion,
  type AgentSkill,
} from '../api/agentSkillsApi';
import { wireId, type SkillId, type VersionId } from '@elitea/client-core/ids';

/**
 * The agent editor's SKILLS section, as data.
 *
 * The attached list and the picker list are two DIFFERENT queries against two
 * different routes, and they are kept apart on purpose. Reusing one key for
 * both is how the picker ends up showing the attached five and the section
 * ends up showing every skill in the project — which is precisely the defect
 * #367 fixed on the server side, in the other direction.
 *
 * Both mutations invalidate the ATTACHED key only. The project skills list is
 * unchanged by an attachment: attaching does not create or delete a skill.
 */

export const agentSkillKeys = {
  // The generated hook's key, on purpose: the cache holds the raw envelope
  // for both readers and each applies its own `select`.
  attached: (projectId: string, appVersionId: VersionId) => getListApplicationSkillsQueryKey(projectId, wireId(appVersionId)),
  picker: (projectId: string, query: string) => ['agent-skills-picker', projectId, query] as const,
};

interface AttachVariables {
  readonly skillId: SkillId;
  readonly skillVersionId: VersionId;
}

interface SwitchVariables {
  readonly skillId: SkillId;
  readonly fromVersionId: VersionId | undefined;
  readonly toVersionId: VersionId;
}

export interface AgentSkillsState {
  readonly attached: readonly AgentSkill[];
  readonly isLoading: boolean;
  readonly isError: boolean;
  /**
   * True when the deployment serves no skills route at all: the list answers
   * 404 because `ELITEA_APPLICATION_SKILLS_ENABLED` is off and the route is
   * not mounted (UI-DC-2). The editor then hides the section instead of
   * showing "0/5 skills added." and an error under it.
   */
  readonly isUnavailable: boolean;
  readonly max: number;
  readonly isFull: boolean;
  readonly attach: UseMutationResult<unknown, Error, AttachVariables>;
  readonly detach: UseMutationResult<void, Error, number>;
  /** Pin an attached skill to another of its versions. */
  readonly switchVersion: UseMutationResult<void, Error, SwitchVariables>;
  /** A detach or a version switch is in flight: the cards' controls wait. */
  readonly isChanging: boolean;
}

export function useAgentSkills(projectId: string | undefined, appVersionId: VersionId | undefined): AgentSkillsState {
  const queryClient = useQueryClient();
  const enabled = projectId !== undefined && appVersionId !== undefined && Number.isFinite(appVersionId);

  const attachedQuery = useQuery({
    queryKey: agentSkillKeys.attached(projectId ?? '', appVersionId ?? 0),
    queryFn: ({ signal }) => listApplicationSkills(projectId ?? '', wireId(appVersionId ?? 0), { signal }),
    select: selectAttachedSkills,
    enabled,
    // No `retry` override: the app-wide policy (`QUERY_DEFAULT_OPTIONS.retry`)
    // already treats a 404 as final, so a missing route is asked once.
  });

  const invalidate = (): void => {
    void queryClient.invalidateQueries({ queryKey: agentSkillKeys.attached(projectId ?? '', appVersionId ?? 0) });
  };

  const switchVersion = useMutation<void, Error, SwitchVariables>({
    mutationFn: ({ skillId, fromVersionId, toVersionId }) => {
      if (projectId === undefined || appVersionId === undefined) {
        return Promise.reject(new Error('The agent version is not known yet.'));
      }
      return switchSkillVersion(projectId, skillId, appVersionId, fromVersionId, toVersionId);
    },
    // Settled, not success: a refused switch restores the old attachment and the card must show it.
    onSettled: invalidate,
  });

  const attach = useMutation<unknown, Error, AttachVariables>({
    mutationFn: (variables) =>
      attachSkill(projectId ?? '', variables.skillId, appVersionId ?? 0, variables.skillVersionId),
    // A new change clears the notice of an earlier refused switch, but never a switch still running.
    onMutate: () => {
      if (!switchVersion.isPending) switchVersion.reset();
    },
    onSuccess: invalidate,
  });

  const detach = useMutation<void, Error, number>({
    mutationFn: (skillId) => detachSkill(projectId ?? '', skillId, appVersionId ?? 0),
    onMutate: () => {
      if (!switchVersion.isPending) switchVersion.reset();
    },
    onSuccess: invalidate,
  });

  const attached = attachedQuery.data ?? [];
  return {
    attached,
    isLoading: attachedQuery.isLoading,
    isError: attachedQuery.isError,
    isUnavailable: isRouteMissing(attachedQuery.error),
    max: MAX_SKILLS_PER_AGENT,
    isFull: attached.length >= MAX_SKILLS_PER_AGENT,
    attach,
    detach,
    switchVersion,
    isChanging: detach.isPending || switchVersion.isPending,
  };
}

/** A 404 from the attached-skills list: the deployment does not serve skills. */
function isRouteMissing(error: unknown): boolean {
  return error instanceof EliteaApiError && error.failure.kind === 'http' && error.failure.status === 404;
}

export interface SkillPickerState {
  readonly options: readonly AgentSkill[];
  readonly isLoading: boolean;
}

/**
 * The "+ Skill" picker's own list.
 *
 * `enabled` is the menu's open state, so the request runs when the menu opens
 * and not on every editor render — which is what production does (the list
 * request appears in the network log at the moment the menu opens, not before).
 */
export function useSkillPicker(projectId: string | undefined, query: string, enabled: boolean): SkillPickerState {
  const pickerQuery = useQuery({
    queryKey: agentSkillKeys.picker(projectId ?? '', query),
    queryFn: () => fetchProjectSkills(projectId ?? '', query),
    enabled: enabled && projectId !== undefined,
  });
  return { options: pickerQuery.data ?? [], isLoading: pickerQuery.isLoading };
}
