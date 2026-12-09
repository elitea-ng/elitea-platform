/**
 * Hands an agent or pipeline created from the chat (the composer's "+" > Create) to the chat it was created from
 * (issues 3361 and 3395).
 *
 * The editors live in `processes/chat`; the selection logic that attaches an entity, creates the conversation when
 * the chat is still a draft, and makes the entity the active participant lives in `widgets/chat-box`
 * (`useAddEntityParticipant`). The layers only meet through props, so the composition root creates one channel, passes
 * it down with the editor callbacks, the chat box registers its "+"-menu selection handler on it, and the editors
 * deliver the created entity there. A created entity then takes exactly the path a picked one takes.
 *
 * In `shared/lib` because both ends (`processes` and `widgets`) must import the type.
 */

/** A "+"-menu selection: `participantType`, `id`, `name`, `project_id` and the version, as the catalogue rows carry. */
export type CreatedParticipantSelection = Readonly<Record<string, unknown>>;

export type CreatedParticipantHandler = (selection: CreatedParticipantSelection) => void;

export interface CreatedParticipantChannel {
  /** Registers the chat's selection handler; returns the function that unregisters it. */
  readonly register: (handler: CreatedParticipantHandler) => () => void;
  /** Gives a created entity to the registered handler. False when no chat is listening. */
  readonly deliver: (selection: CreatedParticipantSelection) => boolean;
}

export function createCreatedParticipantChannel(): CreatedParticipantChannel {
  let current: CreatedParticipantHandler | undefined;
  return {
    register: (handler) => {
      current = handler;
      return () => {
        if (current === handler) current = undefined;
      };
    },
    deliver: (selection) => {
      if (current === undefined) return false;
      current(selection);
      return true;
    },
  };
}
