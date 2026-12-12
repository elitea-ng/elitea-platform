/**
 * The `/chat` page's active-participant bookkeeping, out of `index.tsx` for its
 * §3.5 400-line budget.
 */
import { canParticipantBeActiveInChat } from '@/features/chat-participants';

export function findActiveParticipantById(participants: readonly unknown[] | undefined, id: string | number | undefined): unknown {
  if (!id) return undefined;
  return participants?.find((raw) => {
    const participant = raw as { readonly id?: string | number; readonly entity_name?: string } | null;
    return participant?.id !== undefined && String(participant.id) === String(id) && canParticipantBeActiveInChat(participant);
  });
}

function participantIdOf(participant: unknown): string | undefined {
  const id = (participant as { readonly id?: unknown } | null | undefined)?.id;
  return typeof id === 'string' || typeof id === 'number' ? String(id) : undefined;
}

/**
 * The participant the restore effect settles on (issue 3537). A FRESH pick
 * whose row the participant list does not hold yet is kept, not cleared:
 * clearing it left nothing picked, and in a chat with messages the target then
 * fell back to the agent that answered last, so an agent just added from "+" >
 * Create Agent never became active.
 *
 * Fresh means still the chat box's normalised row (no `entity_name`): once the
 * list holds the row, the pick is swapped for that wire row. A wire row the
 * list no longer holds was removed (in another tab, by someone else) and is
 * dropped, so a send never targets a participant that is gone.
 */
export function restoredActiveParticipant(participants: readonly unknown[], storedId: string, current: unknown): unknown {
  const found = findActiveParticipantById(participants, storedId);
  if (found !== undefined || !storedId) return found;
  return participantIdOf(current) === storedId && !hasWireEntityName(current) ? current : undefined;
}

function hasWireEntityName(participant: unknown): boolean {
  return (participant as { readonly entity_name?: unknown } | null | undefined)?.entity_name !== undefined;
}

/**
 * The row the page stores for a pick. A pick made from the "+" menu or a
 * created agent arrives as the chat box's normalised row (`entityName`, no
 * `entity_name`), which the target resolution does not read, so it is swapped
 * for the conversation's own wire row. A row that already carries
 * `entity_name` is kept as given: a version switch hands over its new
 * settings that way.
 */
export function asWireParticipant(participants: readonly unknown[] | undefined, participant: unknown): unknown {
  if (participant === null || participant === undefined) return participant;
  if (hasWireEntityName(participant)) return participant;
  return findActiveParticipantById(participants, participantIdOf(participant)) ?? participant;
}
