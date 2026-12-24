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

type CreatedParticipantHandler = (selection: CreatedParticipantSelection) => void;

export interface CreatedParticipantChannel {
  /** Registers the chat's selection handler; returns the function that unregisters it. */
  readonly register: (handler: CreatedParticipantHandler) => () => void;
  /** Gives a created entity to the registered handler. False when no chat is listening. */
  readonly deliver: (selection: CreatedParticipantSelection) => boolean;
}

export function createCreatedParticipantChannel(): CreatedParticipantChannel {
  // A stack, not one slot: when a chat box remounts (a draft chat becoming a conversation), the new instance can
  // register before the old one unregisters. The latest registration answers, and removing any one leaves the rest.
  const handlers: CreatedParticipantHandler[] = [];
  return {
    register: (handler) => {
      handlers.push(handler);
      return () => {
        const index = handlers.lastIndexOf(handler);
        if (index !== -1) handlers.splice(index, 1);
      };
    },
    deliver: (selection) => {
      const handler = handlers.at(-1);
      if (handler === undefined) return false;
      handler(selection);
      return true;
    },
  };
}

/**
 * The ask a "New chat" click makes of the chat it opens: start from the project's default chat template (issue 4237).
 *
 * The click is read in `processes/chat` (`useCreateChatReset`) and the participants are added in `widgets/chat-box`,
 * which add them through the same path a hand pick takes. The layers only meet through props, so the process hands the
 * chat box this request and the chat box answers through it. In `shared/lib` because both ends import the type.
 */
export interface NewChatTemplateRequest {
  /** The chat box has looked at the project's templates for this click; the process forgets the ask. */
  readonly consume: () => void;
  /** Participants the opener may not use (or that could not be added): the chat still opened without them. */
  readonly onSkipped: (names: readonly string[]) => void;
}
