/**
 * The live reply's activity label (ADR-0061 decision 4c, #3069): what the answering agent does
 * now, read from the stream's `agent_state` frames (state and `activity`, client contract 1.38
 * plus #3068). Text only, so it shows under reduced motion and data saver as well; the avatar
 * itself follows `avatarMotion`'s rules.
 */
import { AGENT_STATE } from '@elitea/client-core/stream';
import { activityLabel, shownState, type AvatarStates, type ParticipantName } from '@elitea/client-core/conversation';

import { toolWords } from '@/features/chat/toolActivity';
import { TEAM_COPY } from '@/features/localWork/teamCopy';
import type { ObjectId } from '@/api/ids';

/** The label of `participantId`'s state, or null when no frame named it or it is idle. */
export function liveActivityLabel(states: AvatarStates, participantId: ObjectId | null, now: number, names: ParticipantName): string | null {
  if (participantId === null) return null;
  const entry = states[participantId];
  if (entry === undefined) return null;
  const state = shownState(entry, now);
  if (state === AGENT_STATE.Idle) return null;
  // The web tools in words, as in the status line and the tool list.
  const tool = entry.activity?.program ?? entry.activity?.tool;
  const words = state === AGENT_STATE.Working && tool !== undefined ? toolWords(tool) : null;
  if (words) return words.busy;
  return activityLabel(state, entry.activity, names, TEAM_COPY.activity);
}
