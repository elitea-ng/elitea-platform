/**
 * The conversation's skill pins for the composer (ADR-0050 amendment 1, A1.2;
 * amendment 3, decision 9): the pins, the ids of the project skills among them,
 * and pin/unpin by skill. The "~" picker's "Pin to this conversation" and the
 * "+" menu's Skills submenu both go through here, so they change the same list.
 */
import { useMemo } from 'react';

import { useConversationSkillMutations, useConversationSkills } from '@/entities/conversation-skill';
import type { ConversationSkillPin } from '@/entities/conversation-skill';
import { wireId } from '@elitea/client-core/ids';

/** The part of a picker row pin and unpin read: the project skill's id. */
interface PinnableSkill {
  readonly skillId: string;
}

export interface SkillPins {
  readonly pins: readonly ConversationSkillPin[];
  /** The ids of the pinned project skills, as strings. */
  readonly ids: ReadonlySet<string>;
  /** Undefined without a saved conversation. Rejects with the server's refusal. */
  readonly pin: ((item: PinnableSkill) => Promise<void>) | undefined;
  /** Undefined without a saved conversation; a skill with no pin is already off. Rejects with the server's refusal. */
  readonly unpin: ((item: PinnableSkill) => Promise<void>) | undefined;
}

const NO_PINS: readonly ConversationSkillPin[] = [];

export function useSkillPins(projectId: string | undefined, conversationId: string | undefined): SkillPins {
  const read = useConversationSkills(projectId, conversationId);
  const pins = read.data ?? NO_PINS;
  const ids = useMemo(() => new Set(pins.flatMap((pin) => (pin.skill_id === undefined ? [] : [String(pin.skill_id)]))), [pins]);
  const mutations = useConversationSkillMutations(projectId, conversationId);
  const pinAsync = mutations.pin.mutateAsync;
  const unpinAsync = mutations.unpin.mutateAsync;
  const pin = useMemo(
    () => (conversationId === undefined ? undefined : async (item: PinnableSkill): Promise<void> => { await pinAsync({ skill_id: wireId(item.skillId) }); }),
    [conversationId, pinAsync],
  );
  const unpin = useMemo(() => {
    if (conversationId === undefined) return undefined;
    return async (item: PinnableSkill): Promise<void> => {
      const held = pins.find((candidate) => candidate.skill_id !== undefined && String(candidate.skill_id) === item.skillId);
      if (held !== undefined) await unpinAsync(held.id);
    };
  }, [conversationId, pins, unpinAsync]);
  return { pins, ids, pin, unpin };
}
