import { useEffect, useMemo, useRef, useState } from 'react';

import { getSkill } from '@/shared/api/generated/skills/skills';
import { unwrapBody } from '@/shared/api/unwrap';

import type { AgentSkillsState } from './useAgentSkills';
import { wireId, type SkillId, type VersionId, parseObjectId } from '@elitea/client-core/ids';

export interface ReturnedSkillInput {
  readonly projectId: string | undefined;
  readonly versionId: VersionId | undefined;
  readonly skills: Pick<AgentSkillsState, 'attached' | 'isLoading' | 'isError' | 'isFull' | 'attach'>;
  /** The skill New Skill created and came back with (`?newSkillId=`), if any. */
  readonly skillId: SkillId | undefined;
  /** A read-only view attaches nothing; the param is still dropped. */
  readonly readOnly: boolean;
  /** Called once the returned skill is attached, already there, refused or skipped. */
  readonly onHandled: (() => void) | undefined;
}

/** Why the returned skill is not on the agent, for the panel to say so. */
export type ReturnedSkillProblem = 'full' | 'failed';

class NoVersionError extends Error {}

/** The version an attachment carries: the skill's `base`, which the server lists first. */
async function baseVersionId(projectId: string, skillId: SkillId): Promise<VersionId> {
  const skill = unwrapBody(await getSkill(projectId, wireId(skillId))) as { readonly versions?: readonly { readonly id?: string | number }[] } | undefined;
  const id = parseObjectId(skill?.versions?.[0]?.id);
  if (id === null) throw new NoVersionError();
  return id;
}

/**
 * The inbound half of the picker's "Create new" round trip (issue 3480).
 *
 * New Skill returns to the agent editor with `?newSkillId=<id>`; the page
 * reads it and hands it here. Once the version and its attached list are
 * loaded, the skill is attached with the same call a manual pick makes (its
 * `base` version), unless it is already there. When it cannot be attached
 * (the agent is at the skill cap, the list could not be read, the attach was
 * refused) the hook returns why, so the panel tells the person instead of
 * dropping the skill silently. `onHandled` then lets the page remove the
 * param, so a reload or Back does not try again. Each id is handled once per
 * mount. Before the version id is known nothing happens: that is the page
 * still loading, not a refusal.
 */
export function useReturnedSkill({ projectId, versionId, skills, skillId, readOnly, onHandled }: ReturnedSkillInput): ReturnedSkillProblem | undefined {
  const handled = useRef<Set<number>>(new Set());
  const [problem, setProblem] = useState<ReturnedSkillProblem>();
  const { attached, isLoading, isError, isFull } = skills;
  // One dependency for the attach state: the list, its read state and the cap move together.
  const listState = useMemo(() => ({ attached, isError, isFull }), [attached, isError, isFull]);
  const { mutateAsync } = skills.attach;
  const onHandledRef = useRef(onHandled);
  onHandledRef.current = onHandled;

  useEffect(() => {
    if (skillId === undefined || handled.current.has(wireId(skillId))) return;
    if (readOnly) {
      handled.current.add(wireId(skillId));
      onHandledRef.current?.();
      return;
    }
    if (projectId === undefined || versionId === undefined || isLoading) return;
    handled.current.add(wireId(skillId));

    const finish = (next: ReturnedSkillProblem | undefined): void => {
      setProblem(next);
      onHandledRef.current?.();
    };
    if (listState.isError) return finish('failed');
    if (listState.attached.some((skill) => skill.id === skillId)) return finish(undefined);
    if (listState.isFull) return finish('full');
    void baseVersionId(projectId, skillId)
      .then((skillVersionId) => mutateAsync({ skillId, skillVersionId }))
      .then(
        () => finish(undefined),
        () => finish('failed'),
      );
  }, [readOnly, skillId, projectId, versionId, isLoading, listState, mutateAsync]);

  return problem;
}
