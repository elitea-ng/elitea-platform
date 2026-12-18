/**
 * Asking the knowledge graph a question.
 *
 * ONE TOOL, `investigate`, AND ONLY ON THE SEARCH FAMILY. The descriptor
 * declares it on `inventory_search` and nowhere else: "An AI agent will search
 * the graph, explore relationships, and provide a comprehensive answer with
 * citations." Sending it to the `inventory` family is an unknown tool, refused
 * as invalid input — which reads on screen as a broken chat rather than as the
 * wrong address.
 *
 * IT IS A WATCHED RUN, not a read, for the reason the ingestion is: the agent
 * plans, reads the graph and writes, and it streams what it is doing down
 * `custom_events` as it goes. Those events are READ-ONCE — the poll that
 * carries a line is the only poll that will — so awaiting the answer and
 * ignoring the polls throws the whole visible reasoning away and leaves a
 * spinner for as long as the agent takes.
 *
 * IT IS SAVED AS A CONVERSATION (issue 3973). Every question carries the
 * session's key in `X-Elitea-Inventory-Chat` (and the toolkit in
 * `X-Elitea-Inventory-Toolkit`); elitea-main files both turns of it as an
 * ordinary hidden conversation, DeepWiki-style. The browser writes no turn.
 * "Clear" starts a new session (a new key); `resume` continues a stored one
 * by adopting its key and its turns (`useAskSessions` drives both).
 *
 * THE ANSWER IS MARKDOWN AND THE CITATIONS ARE TYPED. `investigate` answers
 * a document with `answer`, `citations`, `tool_calls` and the token counts
 * (services/elitea-inventory-engine/src/investigate/mod.rs). Each citation is
 * either `{entity_name}` — an identifier the answer named — or
 * `{source_toolkit, file_path}` — a source file it read. The entity ones are
 * what makes the answer checkable: the reader clicks one and lands on the
 * entity, because `get_entity` resolves a name as well as an id.
 *
 * `citations` are what the chips show. `entities` (#3970) is the ids of the
 * graph entities the answer cites or the agent looked up: the workspace
 * merges them into the graph canvas and highlights them (#3972). Until #3969
 * this hook read `entities` as the CITATIONS, its tests fed it that way, and
 * the citation row never rendered against the real engine while every test
 * passed — so the two stay apart: `citedSources` never reads `entities`.
 *
 * A FOLLOW-UP CARRIES THE CONVERSATION (#3971). Each question sends `history`:
 * the turns the question starts from, as `{role, content}`, oldest first, at
 * most `ASK_HISTORY_LIMIT` of them — the engine keeps that many
 * (`MAX_HISTORY_TURNS`, services/elitea-inventory-engine/src/investigate).
 * A turn that failed is not sent: its "answer" is a refusal, and the model
 * must not read it as something it said.
 *
 * THE ANSWER IS SHOWN AS IT IS WRITTEN (#3975). The engine streams the
 * model's text: each fragment reaches the invoking user over the project event
 * stream (`useStreamedAnswer`) and, in the same order, the poll's
 * `custom_events` as an `llm_chunk` event — which is an answer fragment, not a
 * step. `streamingAnswer` is the longer of the two copies, so a lost stream
 * falls back to the poll with no text lost; the terminal document replaces it.
 *
 * THE MODEL IS THE CALLER'S CHOICE (#3971). A non-empty `model` is sent as the
 * tool argument `llm_model`; elitea-main checks it against the project's
 * model catalogue and refuses one outside it with a 400 that says "Model not
 * available". That refusal is shown as such, not as the generic failure.
 */
import { useCallback, useEffect, useRef, useState } from 'react';

import {
  INVENTORY_SEARCH_FAMILY,
  inventoryDocuments,
  inventoryInvocations,
  type InventoryTarget,
} from '@/entities/inventory';
import {
  answerFragment,
  drainEventMessages,
  terminalOutcome,
  useInvocationPoll,
  useStreamedAnswer,
  type InvocationPoll,
} from '@/entities/provider-run';

import {
  entityIdsField,
  askParams,
  citedSources,
  refusalText,
  type AskTurn,
} from './askDocument';
import { resolveCitedEntity } from './resolveCitedEntity';

export type { AskTurn } from './askDocument';

/** How often a running question is polled. */
const ASK_POLL_INTERVAL_MS = 1000;

/** The tool the question is sent to. */
const ASK_TOOL = 'investigate';

/** The two headers that file a question under a saved conversation. */
const CHAT_HEADER = 'X-Elitea-Inventory-Chat';
const TOOLKIT_HEADER = 'X-Elitea-Inventory-Toolkit';

/**
 * A fresh session key: opaque, unguessable, 32 hex characters (the header
 * allows 64). `getRandomValues` and not `randomUUID`: the key is minted while
 * the workspace RENDERS, and `randomUUID` exists only in a secure context — on
 * a plain-http intranet deployment it is undefined, and the whole Inventory
 * page would fall into the error boundary.
 */
function newChatKey(): string {
  const bytes = new Uint8Array(16);
  crypto.getRandomValues(bytes);
  return Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('');
}

/** Options for one Ask panel. */
export interface InventoryAskOptions {
  /** The model to answer with (`llm_model`); '' answers with the toolkit's own model. */
  readonly model?: string;
}

/** What the ask panel renders and drives. */
export interface InventoryAskController {
  readonly turns: readonly AskTurn[];
  /**
   * The turn this panel's last question was answered with: a new object per
   * answer, untouched by resume and clear — the signal that an answer is NEW,
   * which a change in `turns` alone cannot give (a resumed transcript can
   * also grow by one).
   */
  readonly answered: AskTurn | null;
  /** The question being answered, or null. */
  readonly pendingQuestion: string | null;
  /** What the agent has said it is doing, for the question in flight. */
  readonly steps: readonly string[];
  /** The answer to the question in flight, as it is written; '' until it starts. */
  readonly streamingAnswer: string;
  readonly error: string | null;
  readonly ask: (question: string) => void;
  readonly stop: () => void;
  /** Start a new conversation: an empty transcript and a new session key. */
  readonly clear: () => void;
  /** The session key the next question is saved under. */
  readonly chatKey: string;
  /** Continue a stored conversation: its turns, and its key. Refused while a question runs. */
  readonly resume: (turns: readonly AskTurn[], chatKey: string) => void;
  /** The id of the entity a cited name refers to, or null when the graph holds none. */
  readonly resolveEntity: (name: string) => Promise<string | null>;
}

function progressText(message: unknown): string {
  if (typeof message === 'string') return message;
  if (typeof message === 'object' && message !== null) {
    const record = message as Record<string, unknown>;
    for (const key of ['message', 'text', 'content']) {
      const value = record[key];
      if (typeof value === 'string' && value !== '') return value;
    }
  }
  return '';
}

/** A poll's drained events, split into the answer's fragments and the steps. */
function splitEvents(poll: InvocationPoll | undefined): { fragments: string[]; steps: string[] } {
  const fragments: string[] = [];
  const steps: string[] = [];
  for (const message of drainEventMessages(poll)) {
    const fragment = answerFragment(message);
    if (fragment !== null) fragments.push(fragment);
    else {
      const line = progressText(message);
      if (line !== '') steps.push(line);
    }
  }
  return { fragments, steps };
}

export function useInventoryAsk(
  target: InventoryTarget,
  options: InventoryAskOptions = {},
): InventoryAskController {
  const [turns, setTurns] = useState<readonly AskTurn[]>([]);
  const [answered, setAnswered] = useState<AskTurn | null>(null);
  // Refs, read when a question is SENT: the history is the transcript the
  // question starts from, and the model the one chosen at that moment.
  const turnsRef = useRef<readonly AskTurn[]>(turns);
  turnsRef.current = turns;
  const modelRef = useRef(options.model ?? '');
  modelRef.current = options.model ?? '';
  const [pendingQuestion, setPendingQuestion] = useState<string | null>(null);
  const [invocationId, setInvocationId] = useState<string | null>(null);
  const [steps, setSteps] = useState<readonly string[]>([]);
  const [error, setError] = useState<string | null>(null);
  // Followed from the moment the question is sent until it settles.
  const answer = useStreamedAnswer(target.projectId, pendingQuestion !== null, invocationId);
  const { reset: resetAnswer, addPolled, closeStream } = answer;
  // The question is held in a ref as well as in state: the poll handler needs
  // it when the answer lands, and reading it from state there would capture
  // whatever it was when the handler was created.
  const questionRef = useRef('');
  const settledRef = useRef(false);
  // A Stop pressed BEFORE the invoke answers has no id to cancel. Without this
  // the press did nothing and the agent went on running — a window of a second
  // or two on a control whose whole purpose is to be pressed immediately.
  const stopRequestedRef = useRef(false);
  // The id is kept in a REF as well as in state, and `stop` reads the ref.
  // State reaches a callback only through the render that follows it, so a
  // Stop pressed between the invoke answering and React re-rendering would
  // read `null` and do nothing — a race a user hits by pressing the button as
  // soon as it appears, which is exactly when they press it.
  const invocationIdRef = useRef<string | null>(null);
  // State for the render (the session list marks the current one), a ref for
  // `ask`, which must send the key of the session on screen right now.
  const [chatKey, setChatKey] = useState(newChatKey);
  const chatKeyRef = useRef(chatKey);
  // True from the moment a question is sent until it settles or fails —
  // wider than `invocationIdRef`, which is still null while the invoke is in
  // flight. Switching sessions inside that window would show the answer in a
  // session it was not saved in.
  const runningRef = useRef(false);
  // Unmounted: nothing this hook started may send another request (issue
  // 4001). The poll loop clears its own timer; this covers the invoke that
  // answers after the screen is gone, which would otherwise start a poll or
  // send a Stop pressed during the invoke against a page that has left.
  const unmountedRef = useRef(false);
  useEffect(() => {
    unmountedRef.current = false;
    return () => {
      unmountedRef.current = true;
    };
  }, []);

  const ask = useCallback(
    (question: string) => {
      const text = question.trim();
      // A second question while one is running would start an invocation whose
      // events interleave with the first one's on a screen that shows one
      // transcript. Refused silently: the composer is disabled while a
      // question runs, so this is the belt to that brace.
      if (text === '' || invocationId !== null) return;
      questionRef.current = text;
      settledRef.current = false;
      runningRef.current = true;
      stopRequestedRef.current = false;
      resetAnswer();
      setPendingQuestion(text);
      setSteps([]);
      setError(null);
      void inventoryInvocations
        .start(
          target,
          INVENTORY_SEARCH_FAMILY,
          ASK_TOOL,
          askParams(text, turnsRef.current, modelRef.current),
          { [CHAT_HEADER]: chatKeyRef.current, [TOOLKIT_HEADER]: target.toolkitId },
        )
        .then((id) => {
          if (unmountedRef.current) return;
          invocationIdRef.current = id;
          setInvocationId(id);
          // The user pressed Stop while this invoke was in flight. Cancel the
          // run the moment it has a name, rather than starting to poll one
          // nobody is waiting for.
          if (stopRequestedRef.current) {
            void inventoryInvocations.cancel(target, INVENTORY_SEARCH_FAMILY, ASK_TOOL, id);
          }
        })
        .catch((reason: unknown) => {
          if (unmountedRef.current) return;
          runningRef.current = false;
          setPendingQuestion(null);
          setError(refusalText(reason));
        });
    },
    [invocationId, resetAnswer, target],
  );

  const stop = useCallback(() => {
    stopRequestedRef.current = true;
    // The run stops: its stream adds nothing more, and the poll settles it.
    closeStream();
    const id = invocationIdRef.current;
    if (id === null) return;
    void inventoryInvocations.cancel(target, INVENTORY_SEARCH_FAMILY, ASK_TOOL, id);
  }, [closeStream, target]);

  const adopt = useCallback((next: readonly AskTurn[], key: string) => {
    chatKeyRef.current = key;
    setChatKey(key);
    setTurns(next);
    setError(null);
  }, []);

  const clear = useCallback(() => {
    // Refused while a question runs, like `resume`: the question belongs to
    // the session it was asked in, and starting a new one under it would show
    // its answer in a session it was not saved in. The stored conversation is
    // kept; the next question opens a new one.
    if (runningRef.current) return;
    adopt([], newChatKey());
  }, [adopt]);

  const resume = useCallback(
    (next: readonly AskTurn[], key: string) => {
      if (runningRef.current) return;
      adopt(next, key);
    },
    [adopt],
  );

  const handlePoll = useCallback((poll: InvocationPoll | undefined) => {
    const { fragments, steps: lines } = splitEvents(poll);
    if (lines.length > 0) setSteps((current) => [...current, ...lines]);
    addPolled(fragments);

    const outcome = terminalOutcome(poll, 'The question ended without an answer.');
    if (outcome === null || settledRef.current) return;
    settledRef.current = true;
    runningRef.current = false;
    invocationIdRef.current = null;
    setInvocationId(null);
    setPendingQuestion(null);
    // The terminal document is the answer; the streamed copy goes.
    resetAnswer();

    if (outcome.kind === 'failed') {
      setError(inventoryDocuments.errorText(outcome.message));
      return;
    }
    const document = inventoryDocuments.document(outcome.result);
    const answer = typeof document?.['answer'] === 'string'
      ? document['answer']
      // A provider that answered text rather than the document still answered.
      // Falling back to the peeled message keeps a working engine usable
      // instead of showing an empty bubble.
      : inventoryDocuments.text(outcome.result);
    const turn: AskTurn = {
      question: questionRef.current,
      answer,
      citations: citedSources(document),
      ...entityIdsField(document),
    };
    setTurns((current) => [...current, turn]);
    setAnswered(turn);
  }, [addPolled, resetAnswer]);

  useInvocationPoll(invocationId, {
    poll: (id) => inventoryInvocations.poll(target, INVENTORY_SEARCH_FAMILY, ASK_TOOL, id),
    onPoll: handlePoll,
    intervalMs: ASK_POLL_INTERVAL_MS,
  });

  const resolveEntity = useCallback((name: string) => resolveCitedEntity(target, name), [target]);

  return {
    turns, answered, pendingQuestion, steps, streamingAnswer: answer.text, error, ask, stop, clear, chatKey, resume, resolveEntity,
  };
}
