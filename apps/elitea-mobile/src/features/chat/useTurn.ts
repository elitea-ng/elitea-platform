import { useQueryClient, type QueryClient } from '@tanstack/react-query';
import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from 'react';

import { queryKeys } from '@/api/queries/keys';
import type { components } from '@/api/generated/elitea.gen';
import {
  TurnInputError,
  isPeopleOnlyTurn,
  prepareTurn,
  type ContinueContract,
  type PreparedTurn,
  type TurnAttachment,
  type TurnMentions,
  type TurnModel,
} from '@/api/queries/sendMessage';
import { stopErrorText } from '@/api/queries/stopTurn';
import { answerRegenerated } from '@/features/chat/messageModel';
import { sendPeopleMessage } from '@/features/chat/peopleMessage';
import { log } from '@/lib/log';
import { deviceTimeZone } from '@/lib/time';
import { network } from '@/lib/network';
import { handOffToOutbox, mustQueueBehindOutbox, queueSend, shouldQueue } from '@/sync/appOutbox';
import { isOfflineCopy } from '@/sync/offlineReads';
import { TURN_TAKING_COPY } from '@/features/chat/turnTakingCopy';
import {
  TurnController,
  newQuestionId,
  getLiveTurn,
  setLiveTurn,
  subscribeLiveTurns,
  turnKey,
  type LiveTurn,
  type SteerOutcome,
  type SteeringOffer,
  type StopOptions,
} from '@/features/chat/turnController';
import type { ObjectId } from '@/api/ids';

const noopSubscribe = () => () => {};
const nullSnapshot = () => null;

export interface UseTurnArgs {
  projectId: ObjectId | null;
  /** Route reference the conversation query is keyed by. */
  conversationRef: string;
  /** The conversation's id (from the read), needed for sending. */
  conversationUuid: string | null;
  /**
   * The addressed participant: the single agent, or the model participant. Null when a
   * model conversation has none, or (without a `model`) when sending is not possible.
   */
  participantId: ObjectId | null;
  /** The model of a plain model conversation (adhoc turn); null for an agent. */
  model?: TurnModel | null;
  /**
   * The workspace speaks client contract 1.27: a message sent while the
   * answer runs steers it (it is queued and read at the next safe point).
   */
  steering?: boolean;
}

/** What the composer says when a message could not steer the running answer; null when it was taken. */
export function steerOutcomeText(outcome: SteerOutcome): string | null {
  switch (outcome) {
    case 'queued':
    case 'after_turn':
      return null;
    case 'not_supported':
      return STEERING_NOT_SUPPORTED_TEXT;
    case 'queue_full':
      return 'The agent already has the most waiting messages. Wait for the answer to finish.';
    case 'rate_limited':
      return 'Too many messages at once. Wait a moment and send again.';
    default:
      return "Couldn't send the message to the running answer. Try again.";
  }
}

/** The notice while a turn that cannot take messages runs (a pipeline). */
export const STEERING_NOT_SUPPORTED_TEXT = "This agent can't read new messages while it works. Send yours when the answer is finished.";

/** What a message carries besides its text. */
export interface SendExtras {
  mentions?: TurnMentions | null;
  attachments?: TurnAttachment[] | null;
  /** The agents the message is addressed to (ADR-0050 7c); empty or absent: the floor decides. */
  addressedTo?: ObjectId[] | null;
  /**
   * The participant this send goes to instead of the hook's (a message addressed by mention in
   * a conversation where nothing was chosen yet, issue #1624: its first addressee).
   */
  participantId?: ObjectId;
  /** The question_id to use (minted earlier, e.g. before uploading its files). */
  questionId?: string;
}

/** The composer's text for an input refusal. */
export function inputErrorText(error: TurnInputError): string {
  switch (error.reason) {
    case 'too_large':
      return 'This message is too long.';
    case 'mentions':
      return 'This message mentions too many people.';
    case 'attachments':
      return 'The attached files could not be added to this message.';
    case 'addressed_to':
      return TURN_TAKING_COPY.tooManyAddressees;
    default:
      return 'This message cannot be sent.';
  }
}

export interface UseTurn {
  live: LiveTurn | null;
  /** Starts (or queues) a new turn. Resolves to an error text when the input cannot be sent. */
  send: (text: string, extras?: SendExtras) => Promise<string | null>;
  /**
   * Answers the paused answer and streams the rest of it. Online only and
   * never queued; resolves to an error text when it cannot start.
   */
  continueWith: (contract: ContinueContract, body: components['schemas']['ChatContinueRequest']) => Promise<string | null>;
  /** Re-sends the same body (same question_id) and replays the stream. */
  retry: () => void;
  reconnect: () => void;
  /** Forget a failed or settled turn. */
  dismiss: () => void;
  /**
   * A message sent now steers the running answer (client contract 1.27):
   * the workspace speaks 1.27 and the answer streams and is admitted.
   */
  canSteer: boolean;
  /** Changes the text of a pending steering message. Resolves to an error text, or null. */
  editSteering: (id: string, text: string) => Promise<string | null>;
  /** Removes a pending steering message. Resolves to an error text, or null. */
  removeSteering: (id: string) => Promise<string | null>;
  /**
   * The leftover texts of a stopped or failed turn (client contract 1.27),
   * or null. The server does not send them: the user chooses.
   */
  steeringOffer: string | null;
  /** "Send": hands the texts off and sends them as the next message. Resolves to an error text, or null. */
  sendSteeringOffer: () => Promise<string | null>;
  /** "Dismiss": the texts stay on the server, and the offer goes. */
  dismissSteeringOffer: () => void;
  busy: boolean;
  /**
   * Stops the streaming answer on the server (client contract 1.3; the
   * caller checks the contract). See `StopResult`.
   */
  stop: (options?: StopOptions) => Promise<StopResult>;
  /** The answer streams and is admitted, so it can be stopped now. */
  canStop: boolean;
  /**
   * Whether the live turn is question `questionId` and still sending or
   * streaming (read now, not from the last render): false for a send that
   * was queued for the outbox or handed off to it.
   */
  isRunning: (questionId: string) => boolean;
  /**
   * Regenerates the newest answer in place and streams the new one. Online
   * only, never queued; resolves to an error text when it cannot start.
   */
  regenerate: (target: RegenerateTarget) => Promise<string | null>;
}

/**
 * What a Stop came to: `problem` is an error text, or null; `restoreText` is
 * the user's message when the server removed it with the stopped answer (a
 * run stopped before any output is removed together with its question,
 * cancelChatExecution), so the composer can hand it back instead of the
 * message silently disappearing.
 */
export interface StopResult {
  problem: string | null;
  restoreText: string | null;
  /**
   * The names of the files that went with a removed question. The screen
   * puts back the ones the tray still holds (`restoredAttachments`) and
   * leaves here only those the composer must ask to attach again. Empty
   * otherwise.
   */
  lostAttachments: string[];
  /**
   * The names of the files the screen put back in the tray with the removed
   * question (it kept their local copies until the answer settled, #29);
   * `lostAttachments` then names only the ones it could not.
   */
  restoredAttachments?: string[];
}

/** The text a message with files and no words is sent with (the server needs some). */
export const ATTACHMENT_ONLY_TEXT = '(attachment)';

/** The persisted answer to regenerate and the question it answers. */
export interface RegenerateTarget {
  answerUuid: string;
  questionUuid: string;
  questionText: string;
  /** The answer's author participant; null lets the server use the answer's own. */
  participantId: ObjectId | null;
  /**
   * After the new answer settled and the transcript was read again: true when
   * the persisted answer is the regenerated one (`answerRegenerated`), false
   * when the workspace's fresh transcript still holds the old one, null when
   * the transcript could not be read again (nothing is known).
   */
  onSettled?: (replaced: boolean | null) => void;
}

/** How long the last words of a finished answer take to flow out and fade in (`useSmoothText`). */
const LAST_WORDS_MS = 700;
const answerShown = () => new Promise<void>((resolve) => setTimeout(resolve, LAST_WORDS_MS));

/**
 * Reads a conversation again once a turn has settled: its messages, and the
 * persisted tool calls. The tool history is keyed by message group, and a
 * continuation (an approval, an answer, a sign-in skip, "continue") adds calls
 * to the group the paused answer already had, so without this the answer
 * keeps showing the calls read while it was paused.
 */
export async function refreshTranscript(queryClient: QueryClient, projectId: ObjectId, conversationRef: string): Promise<void> {
  await Promise.all([
    queryClient.invalidateQueries({ queryKey: queryKeys.conversation(projectId, conversationRef) }),
    queryClient.invalidateQueries({ queryKey: queryKeys.traces(projectId) }),
  ]);
}

/**
 * The conversation as the WORKSPACE answered it at or after `since`, or null
 * when the cache cannot say: the refetch failed (React Query keeps the old
 * data and never throws from invalidateQueries), did not run (no observer),
 * or answered with the encrypted device copy (offline fallback). Anything
 * concluded from what the transcript lacks ("the server removed the
 * question", "the answer was not replaced") must come from this, never from
 * whatever happens to be cached.
 */
export function freshConversation<T>(queryClient: QueryClient, projectId: ObjectId, conversationRef: string, since: number): T | null {
  const state = queryClient.getQueryState(queryKeys.conversation(projectId, conversationRef));
  if (!state || state.status !== 'success' || state.dataUpdatedAt < since) return null;
  if (state.data === undefined || state.data === null || isOfflineCopy(state.data)) return null;
  return state.data as T;
}

/**
 * The thread's live turn, kept in the live-turn registry (memory). Mounting
 * the thread starts or re-attaches an unfinished turn (re-POST of the same
 * body, stream replayed from the start); unmounting stops its network work
 * but keeps the turn for the next mount.
 */
export function useTurn({ projectId, conversationRef, conversationUuid, participantId: boundParticipant, model = null, steering = false }: UseTurnArgs): UseTurn {
  const queryClient = useQueryClient();
  // The end-of-turn rule of steering (contract 1.27) sends the leftover texts as ONE normal message, through `send`,
  // with the question id that the hand-off named (when there was a hand-off).
  const sendRef = useRef<(text: string, extras?: SendExtras) => Promise<string | null>>(async () => null);
  const onLeftover = useCallback((text: string, questionId?: string) => {
    void sendRef.current(text, questionId === undefined ? {} : { questionId }).then((problem) => {
      if (problem !== null) log.warn('could not send the waiting messages', { problem });
    });
  }, []);
  const key = projectId !== null && conversationUuid ? turnKey(projectId, conversationUuid) : null;
  // The leftover texts of a stopped or failed turn of this thread: the user sends or dismisses them.
  const keyRef = useRef(key);
  useEffect(() => {
    keyRef.current = key;
  }, [key]);
  const [offer, setOffer] = useState<{ key: string | null; offer: SteeringOffer } | null>(null);
  const onSteeringOffer = useCallback((next: SteeringOffer) => setOffer({ key: keyRef.current, offer: next }), []);
  const steeringOffer = offer !== null && offer.key === key ? offer.offer.text : null;
  const dismissSteeringOffer = useCallback(() => setOffer(null), []);
  const sendSteeringOffer = useCallback(async (): Promise<string | null> => {
    const current = offer;
    if (current === null) return null;
    setOffer(null);
    const problem = await current.offer.send();
    // A failed hand-off keeps its keys: the offer comes back, and Send tries again with them.
    if (problem !== null) setOffer(current);
    return problem;
  }, [offer]);

  const getController = useCallback(() => (key ? (getLiveTurn(key) ?? null) : null), [key]);
  const controller = useSyncExternalStore(subscribeLiveTurns, getController, getController);

  useEffect(() => {
    if (!controller || key === null || projectId === null) return;
    const snapshot = controller.getSnapshot();
    const phase = snapshot.turn.phase;
    if (snapshot.settled || phase === 'done' || phase === 'paused') {
      // Ended while the thread was away: the persisted copy replaces it.
      void refreshTranscript(queryClient, projectId, conversationRef);
      setLiveTurn(key, null);
      return;
    }
    if (phase === 'sending' || phase === 'streaming') void controller.reattach();
    return () => controller.detach();
    // Runs per controller: a new turn, or the thread (re)mounting.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [controller]);

  const live = useSyncExternalStore(
    controller ? controller.subscribe : noopSubscribe,
    controller ? controller.getSnapshot : nullSnapshot,
    controller ? controller.getSnapshot : nullSnapshot,
  );

  const send = useCallback(
    async (text: string, extras: SendExtras = {}): Promise<string | null> => {
      const fields = {
        mentions: extras.mentions && (extras.mentions.userIds.length > 0 || extras.mentions.everyone) ? extras.mentions : null,
        attachments: extras.attachments && extras.attachments.length > 0 ? extras.attachments : null,
        addressedTo: extras.addressedTo && extras.addressedTo.length > 0 ? extras.addressedTo : null,
      };
      // A message for people alone (contract 1.53) has no answerer: nothing of the live turn applies to it.
      const forPeople = isPeopleOnlyTurn(fields);
      const participantId = extras.participantId ?? boundParticipant;
      if (projectId === null || !conversationUuid || (participantId === null && model === null && !forPeople) || key === null) {
        return 'This conversation cannot be messaged from mobile.';
      }
      if (forPeople) {
        let prepared: PreparedTurn;
        try {
          prepared = prepareTurn({ projectId, conversationUuid, participantId, userInput: text, ...fields, questionId: extras.questionId ?? newQuestionId(), timeZone: deviceTimeZone() });
        } catch (error) {
          if (error instanceof TurnInputError) return inputErrorText(error);
          throw error;
        }
        if (shouldQueue() || (await mustQueueBehindOutbox(projectId, conversationUuid))) {
          try {
            await queueSend(prepared, conversationRef);
          } catch (error) {
            log.warn('could not queue the message', { error });
            return 'This message could not be saved to send later. Try again.';
          }
          return null;
        }
        return sendPeopleMessage(prepared, { conversationRef, onStored: () => void refreshTranscript(queryClient, projectId, conversationRef) });
      }
      const running = getLiveTurn(key);
      if (steering && running?.isActive) {
        // Steering (contract 1.27): the text goes to the running answer, not to a new turn.
        if (fields.attachments) return 'Send files when the answer is finished.';
        if (running.getSnapshot().steeringUnsupported === true) return STEERING_NOT_SUPPORTED_TEXT;
        if (!running.canSteer) return 'The answer has not started yet. Try again in a moment.';
        return steerOutcomeText(await running.steer(text));
      }
      if (shouldQueue() || (await mustQueueBehindOutbox(projectId, conversationUuid))) {
        // Offline with the encrypted store open, or an earlier message of this
        // conversation still waits in the outbox (strict order: a live send
        // would overtake it): queue it (question_id minted now, exact body
        // stored); the drain sends it after the earlier ones.
        let prepared: PreparedTurn;
        try {
          prepared = prepareTurn({
            projectId,
            conversationUuid,
            participantId,
            model,
            userInput: text,
            ...fields,
            questionId: extras.questionId ?? newQuestionId(),
            timeZone: deviceTimeZone(),
          });
        } catch (error) {
          if (error instanceof TurnInputError) return inputErrorText(error);
          throw error;
        }
        try {
          await queueSend(prepared, conversationRef);
        } catch (error) {
          // Nothing was stored: say so, so the Composer keeps the text.
          log.warn('could not queue the message', { error });
          return 'This message could not be saved to send later. Try again.';
        }
        return null;
      }
      const refetch = () => refreshTranscript(queryClient, projectId, conversationRef);
      let next: TurnController;
      try {
        next = TurnController.create(
          { projectId, conversationUuid, participantId, model, userInput: text, ...fields, questionId: extras.questionId, timeZone: deviceTimeZone() },
          {
            onSettle: refetch,
            onAnswerShown: answerShown,
            onRefreshNeeded: () => void refetch(),
            // Stored as a message for people alone (no turn): nothing to show live.
            onPosted: () => {
              void refetch();
              if (getLiveTurn(key) === next) setLiveTurn(key, null);
            },
            // The workspace cannot be reached: the outbox shows and retries it.
            handOff: async (prepared, hint) => {
              const queued = await handOffToOutbox(prepared, conversationRef, hint);
              if (queued && getLiveTurn(key) === next) setLiveTurn(key, null);
              return queued;
            },
            onLeftover,
            onSteeringOffer,
          },
        );
      } catch (error) {
        if (error instanceof TurnInputError) return inputErrorText(error);
        throw error;
      }
      // The effect above starts it: a new turn is in phase 'sending'.
      setLiveTurn(key, next);
      return null;
    },
    [projectId, conversationUuid, boundParticipant, model, key, queryClient, conversationRef, steering, onLeftover, onSteeringOffer],
  );
  useEffect(() => {
    sendRef.current = send;
  }, [send]);

  const continueWith = useCallback(
    async (contract: ContinueContract, body: components['schemas']['ChatContinueRequest']): Promise<string | null> => {
      if (projectId === null || !conversationUuid || key === null) return 'This conversation cannot be continued from mobile.';
      if (!network.isOnline()) return "You're offline.";
      const current = getLiveTurn(key);
      if (current?.isActive) return 'Wait for the current answer to finish.';
      const refetch = () => refreshTranscript(queryClient, projectId, conversationRef);
      const next = TurnController.continuation({ projectId, conversationUuid }, contract, body, {
        onSettle: refetch,
        onAnswerShown: answerShown,
        onRefreshNeeded: () => void refetch(),
        // Someone answered it first: the transcript shows what happened.
        onAlreadyResolved: () => void refetch(),
        onLeftover,
        onSteeringOffer,
      });
      setLiveTurn(key, next);
      return null;
    },
    [projectId, conversationUuid, key, queryClient, conversationRef, onLeftover, onSteeringOffer],
  );

  const regenerate = useCallback(
    async (target: RegenerateTarget): Promise<string | null> => {
      if (projectId === null || !conversationUuid || key === null) return 'This answer cannot be regenerated from mobile.';
      if (!network.isOnline()) return "You're offline.";
      if (getLiveTurn(key)?.isActive) return 'Wait for the current answer to finish.';
      const refetch = () => refreshTranscript(queryClient, projectId, conversationRef);
      const { onSettled, ...request } = target;
      let next: TurnController;
      try {
        next = TurnController.regeneration(
          { projectId, conversationUuid, model, timeZone: deviceTimeZone(), ...request },
          {
            onAnswerShown: answerShown,
            onSettle: async () => {
              const since = Date.now();
              await refetch();
              const detail = freshConversation<Parameters<typeof answerRegenerated>[0]>(queryClient, projectId, conversationRef, since);
              const regeneration = next.getSnapshot().regeneration;
              if (regeneration) onSettled?.(detail === null ? null : answerRegenerated(detail, regeneration.answerUuid, regeneration.regenerationId));
            },
            onRefreshNeeded: () => void refetch(),
            onLeftover,
            onSteeringOffer,
          },
        );
      } catch (error) {
        if (error instanceof TurnInputError) return 'This answer cannot be regenerated from mobile.';
        throw error;
      }
      setLiveTurn(key, next);
      return null;
    },
    [projectId, conversationUuid, key, model, queryClient, conversationRef, onLeftover, onSteeringOffer],
  );

  const retry = useCallback(() => void controller?.reattach(), [controller]);
  const reconnect = useCallback(() => controller?.reconnect(), [controller]);
  // Only the turn this render shows: the end-of-turn rule of steering can start the next turn first.
  const dismiss = useCallback(() => {
    if (key && (controller === null || getLiveTurn(key) === controller)) setLiveTurn(key, null);
  }, [key, controller]);
  const editSteering = useCallback(async (id: string, text: string) => (controller ? controller.editSteering(id, text) : null), [controller]);
  const removeSteering = useCallback(async (id: string) => (controller ? controller.removeSteering(id) : null), [controller]);

  const stop = useCallback(async (options?: StopOptions): Promise<StopResult> => {
    const result = (problem: string | null, restoreText: string | null = null, lostAttachments: string[] = []): StopResult => ({
      problem,
      restoreText,
      lostAttachments,
    });
    if (!controller) return result(null);
    if (!network.isOnline()) return result("You're offline. The answer keeps running on the workspace.");
    const before = controller.getSnapshot();
    const since = Date.now();
    try {
      const outcome = await controller.stop(options);
      if (outcome === 'not_ready') return result('The answer has not started yet. Try again in a moment.');
      if (outcome !== 'stopped' || projectId === null) return result(null);
      // The transcript was read again by the stop: is the question still there?
      // Only the workspace's fresh answer can say it is gone.
      const files = before.attachmentNames ?? [];
      const ownMessage = !before.continuation && before.regeneration === null && (before.userText.trim() !== '' || files.length > 0);
      if (!ownMessage) return result(null);
      const detail = freshConversation<{ message_groups?: unknown }>(queryClient, projectId, conversationRef, since);
      const groups = Array.isArray(detail?.message_groups) ? (detail.message_groups as { id?: unknown }[]) : null;
      const removed = groups !== null && !groups.some((group) => group?.id === before.questionId);
      if (!removed) return result(null);
      const text = files.length > 0 && before.userText === ATTACHMENT_ONLY_TEXT ? '' : before.userText;
      return result(null, text, [...files]);
    } catch (error) {
      log.info('stop failed', { error });
      return result(stopErrorText(error));
    }
  }, [controller, projectId, queryClient, conversationRef]);

  const busy = live !== null && (live.turn.phase === 'sending' || live.turn.phase === 'streaming');
  // A regeneration stopped before its first output is removed on the server
  // with its question, which deletes the original exchange (the question and
  // the old answer): it can be stopped only once it has written something.
  const regenerationUnstoppable = live !== null && live.regeneration !== null && live.turn.content === '';
  const canStop =
    live !== null &&
    !live.queued &&
    live.turn.phase === 'streaming' &&
    (live.execution?.responseMessageId ?? null) !== null &&
    !regenerationUnstoppable;
  const isRunning = useCallback(
    (questionId: string) => {
      const current = key ? getLiveTurn(key) : undefined;
      if (!current?.isActive) return false;
      return current.getSnapshot().questionId === questionId;
    },
    [key],
  );
  const canSteer =
    steering &&
    live !== null &&
    !live.queued &&
    live.turn.phase === 'streaming' &&
    (live.execution?.responseMessageId ?? null) !== null &&
    live.steeringUnsupported !== true;
  return { live, send, continueWith, retry, reconnect, dismiss, busy, stop, canStop, isRunning, regenerate, canSteer, editSteering, removeSteering, steeringOffer, sendSteeringOffer, dismissSteeringOffer };
}
