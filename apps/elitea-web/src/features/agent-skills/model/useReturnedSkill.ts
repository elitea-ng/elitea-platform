import { useEffect, useRef } from 'react';

import { getSkill } from '@/shared/api/generated/skills/skills';
import { unwrapBody } from '@/shared/api/unwrap';

import type { AgentSkillsState } from './useAgentSkills';

export interface ReturnedSkillInput {
  readonly projectId: string | undefined;
  readonly versionId: number | undefined;
  readonly skills: Pick<AgentSkillsState, 'attached' | 'isLoading' | 'attach'>;
  /** The skill New Skill created and came back with (`?newSkillId=`), if any. */
  readonly skillId: number | undefined;
  /** A read-only view attaches nothing. */
  readonly readOnly: boolean;
  /** Called once the returned skill is attached, already there, or could not be attached. */
  readonly onHandled: (() => void) | undefined;
}

/** The version an attachment carries: the skill's `base`, which the server lists first. */
async function baseVersionId(projectId: string, skillId: number): Promise<number | undefined> {
  const skill = unwrapBody(await getSkill(projectId, skillId)) as { readonly versions?: readonly { readonly id?: string | number }[] } | undefined;
  const id = Number(skill?.versions?.[0]?.id);
  return Number.isInteger(id) && id > 0 ? id : undefined;
}

/**
 * The inbound half of the picker's "Create new" round trip (issue 3480).
 *
 * New Skill returns to the agent editor with `?newSkillId=<id>`; the page
 * reads it and hands it here. Once the version and its attached list are
 * loaded, the skill is attached with the same call a manual pick makes (its
 * `base` version), unless it is already there. `onHandled` then lets the page
 * remove the param, so a reload or Back does not attach it again. Each id is
 * handled once per mount.
 */
export function useReturnedSkill({ projectId, versionId, skills, skillId, readOnly, onHandled }: ReturnedSkillInput): void {
  const handled = useRef<Set<number>>(new Set());
  const { attached, isLoading, attach } = skills;
  const { mutateAsync } = attach;
  const onHandledRef = useRef(onHandled);
  onHandledRef.current = onHandled;

  useEffect(() => {
    if (readOnly || skillId === undefined || projectId === undefined || versionId === undefined || isLoading) return;
    if (handled.current.has(skillId)) return;
    handled.current.add(skillId);

    const alreadyAttached = attached.some((skill) => skill.id === skillId);
    const attachment = alreadyAttached
      ? Promise.resolve()
      : baseVersionId(projectId, skillId).then((skillVersionId) =>
          skillVersionId === undefined ? undefined : mutateAsync({ skillId, skillVersionId }),
        );
    void attachment.catch(() => undefined).then(() => onHandledRef.current?.());
  }, [readOnly, skillId, projectId, versionId, isLoading, attached, mutateAsync]);
}
