/**
 * Follow one agent turn to its end: read the stream, resume it from the cursor
 * after a lost connection, and hand each pause to a person.
 *
 * Nothing in here can approve: a pause goes to `decide`, and without a decision
 * the turn is returned as `parked`. The wait budget counts only the time the
 * agent works; it stands still while a person reads a dialog.
 */
import { clientProfile } from "./client-profile.ts";
import { ApiError, errorText, sleepFor, type ApiClient } from "./api.ts";
import { readEvents, type StreamResult } from "./events.ts";
import { newFold, type TurnFailure } from "./frames.ts";
import { normalizeOrigin } from "./origin.ts";
import { pauseKey, type Pause } from "./pause.ts";
import { readAnswer, type AnswerState, type TurnRef } from "./transcript.ts";

export interface Deps {
  client: ApiClient;
  origin: string;
  getToken: () => Promise<string | null>;
}

export type Decision =
  /** The run continues as a new execution of the same answer. */
  | { type: "continued"; executionId: string; messageId: string }
  /**
   * Look at the server's state. `sent`: the decision is recorded. `not_sent`: the request changed or
   * somebody answered it. `unknown`: the server did not answer. `look`: the person asked to look.
   */
  | { type: "recheck"; why: "sent" | "not_sent" | "unknown" | "look" }
  /** Nobody decided; the run keeps waiting. */
  | { type: "waiting"; reason: string };

export type Decide = (pause: Pause, ref: TurnRef) => Promise<Decision>;

export interface TurnOutcome {
  state:
    | "answered"
    | "failed"
    | "stopped"
    /** The run waits for a person or a condition. Not a failure. */
    | "parked"
    /** The wait ended before the run did; the run continues on the server. */
    | "running";
  ref: TurnRef;
  text: string;
  outputLimit?: boolean;
  /** The text is not the whole answer, and the stored one could not be read. */
  incomplete?: boolean;
  failure?: TurnFailure;
  pause?: Pause;
  /** Why the wait ended (`parked` and `running`), one sentence for the person. */
  reason?: string;
  /** For `running`: what ended the wait. */
  ended?: "timeout" | "cancelled" | "lost" | "refused";
  /** For `refused`: the credential is missing or no longer accepted. */
  signedOut?: boolean;
}

/** Reconnects without a new frame before the reader gives up. */
const MAX_LOSSES = 5;
/** Pauses one wait answers before it hands the run back (a loop guard, far above a normal run). */
const MAX_PAUSES = 50;
/** How long to look for the continued run after a decision. */
const CONTINUE_WAIT_MS = 60_000;

export interface FollowOptions {
  timeoutMs: number;
  signal?: AbortSignal;
  maxChars?: number;
  decide?: Decide;
  /** What the transcript said, when the caller already read it (a resume by id). */
  known?: AnswerState;
  /** First step of the reconnect and settle-check delays (tests shorten it). */
  stepMs?: number;
}

export function eventsUrlOf(origin: string, ref: TurnRef): string {
  return `${normalizeOrigin(origin)}/api/v2/executions/${ref.projectId}/${encodeURIComponent(ref.executionId)}/events`;
}

export async function followTurn(deps: Deps, start: TurnRef, options: FollowOptions): Promise<TurnOutcome> {
  const stepMs = options.stepMs ?? 1_000;
  let ref = start;
  let left = options.timeoutMs;
  let fold = newFold();
  let cursor: string | null = null;
  let losses = 0;
  let pauses = 0;
  let stored = false;
  let known = options.known;

  /** Run a step on the wait budget. */
  const timed = async <T>(step: () => Promise<T>): Promise<T> => {
    const from = Date.now();
    try {
      return await step();
    } finally {
      left -= Date.now() - from;
    }
  };
  const over = (ended: NonNullable<TurnOutcome["ended"]>, reason: string): TurnOutcome =>
    ({ state: "running", ref, text: fold.text, ended, reason });
  const settled = (state: AnswerState): TurnOutcome | null => {
    if (state.state === "answered") return { state: "answered", ref, text: state.text, outputLimit: state.outputLimit };
    if (state.state === "failed") return { state: "failed", ref, text: "", failure: { message: state.text || "The agent run failed.", retryable: false } };
    if (state.state === "missing") return { state: "stopped", ref, text: fold.text };
    return null;
  };
  const adopt = (executionId: string, messageId = ref.messageId) => {
    ref = { ...ref, executionId, messageId };
    fold = newFold();
    cursor = null;
    losses = 0;
  };

  /** Hand the pause to a person. Returns an outcome, or null when the run continues. */
  const answerPause = async (first: Pause): Promise<TurnOutcome | null> => {
    let pause = first;
    const parked = (reason?: string): TurnOutcome => ({ state: "parked", ref, text: fold.text, pause, reason });
    for (;;) {
      if (!options.decide || ++pauses > MAX_PAUSES) return parked();
      const decision = await options.decide(pause, ref);
      if (decision.type === "waiting") return parked(decision.reason);
      if (decision.type === "continued") {
        adopt(decision.executionId, decision.messageId);
        return null;
      }
      // Look for the run that continues; a parked run is woken by the server itself.
      const answered = pauseKey(pause);
      const until = Math.min(left, CONTINUE_WAIT_MS);
      let next: Pause | null = null;
      for (let waited = 0, polls = 1; next === null; polls++) {
        if (options.signal?.aborted) return over("cancelled", "You stopped waiting.");
        const from = Date.now();
        // One failed read says nothing about the run: ask again.
        const state = await timed(() => readAnswer(deps.client, ref, options.signal)).catch(() => null);
        // The same execution is the paused one: its row can lag behind its stream.
        if (state?.state === "running" && state.executionId && state.executionId !== ref.executionId) {
          adopt(state.executionId);
          return null;
        }
        const outcome = state ? settled(state) : null;
        if (outcome) return outcome;
        if (state?.state === "paused" && (pauseKey(state.pause) !== answered || (state.pause.kind === "cards" && polls % 5 === 0))) {
          next = state.pause;
          break;
        }
        if (waited >= until) return parked("The run has not continued yet.");
        await timed(() => sleepFor(Math.min(stepMs * polls, 5_000), options.signal));
        waited += Date.now() - from;
      }
      pause = next;
    }
  };

  for (;;) {
    if (options.signal?.aborted) return over("cancelled", "You stopped waiting.");
    if (known) {
      const state = known;
      known = undefined;
      const outcome = settled(state);
      if (outcome) return outcome;
      if (state.state === "paused") {
        fold.text = state.text;
        const result = await answerPause(state.pause);
        if (result) return result;
      } else if (state.state === "running" && state.executionId && state.executionId !== ref.executionId) {
        adopt(state.executionId);
      }
    }
    if (left <= 0) return over("timeout", "The wait time is over.");

    let result: StreamResult | undefined;
    let retryIn = 0;
    try {
      const token = await deps.getToken();
      if (!token) return { ...over("refused", `You are not signed in. Run ${clientProfile().signInCommand}.`), signedOut: true };
      const resumeFrom: string | null = cursor;
      const read: StreamResult = await timed(() => readEvents(eventsUrlOf(deps.origin, ref), {
        token, signal: options.signal, maxChars: options.maxChars, cursor: resumeFrom, fold, timeoutMs: left,
      }));
      result = read;
      cursor = read.cursor;
      if (read.progressed) losses = 0;
    } catch (error) {
      if (!(error instanceof ApiError)) throw error;
      const retryable = error.kind === "rate-limit" || error.kind === "server" || error.kind === "transport";
      if (error.kind === "not-found") {
        // The execution's events are gone; the transcript still has the answer.
        losses = MAX_LOSSES;
      } else if (!retryable) {
        return { ...over("refused", errorText(error)), signedOut: error.kind === "unauthenticated" };
      }
      retryIn = Math.min(error.retryAfterMs ?? 0, 30_000);
    }

    if (result?.stop === "timeout") return over("timeout", "The wait time is over.");
    if (result?.stop === "cancelled") return over("cancelled", "You stopped waiting.");
    if (result?.stop === "ended") {
      if (fold.end === "paused" && fold.pause) {
        const outcome = await answerPause(fold.pause);
        if (outcome) return outcome;
        continue;
      }
      if (fold.end === "failed") return { state: "failed", ref, text: fold.text, failure: fold.failure };
      if (fold.end === "stopped") return { state: "stopped", ref, text: fold.text };
      let text = fold.text;
      let incomplete = false;
      if (text === "" || fold.incomplete || stored) {
        const whole = await wholeAnswer(deps, ref, stepMs, options.signal);
        incomplete = whole === null && fold.incomplete;
        text = whole ?? text;
      }
      if (fold.outputLimit && options.decide) {
        const decision = await options.decide({ kind: "output_limit" }, ref);
        if (decision.type === "continued") {
          adopt(decision.executionId, decision.messageId);
          // The new stream carries the rest only; the stored answer has all of it.
          stored = true;
          continue;
        }
      }
      return { state: "answered", ref, text, outputLimit: fold.outputLimit, incomplete };
    }

    // The connection is lost: resume after the cursor, and ask the transcript when that does not help.
    losses++;
    if (losses > MAX_LOSSES || fold.incomplete) {
      const state = await timed(() => readAnswer(deps.client, ref, options.signal)).catch(() => null);
      const outcome = state ? settled(state) : null;
      if (outcome) return outcome;
      if (state?.state === "paused") {
        known = state;
        continue;
      }
      if (losses > MAX_LOSSES) return over("lost", "The connection to the deployment broke.");
    }
    await timed(() => sleepFor(Math.min(Math.max(retryIn, stepMs * 2 ** (losses - 1) * 0.5), Math.max(left, 0)), options.signal));
  }
}

/** The stored answer of a turn whose stream did not carry all of it, or null when it cannot be read. */
async function wholeAnswer(deps: Deps, ref: TurnRef, stepMs: number, signal?: AbortSignal): Promise<string | null> {
  for (let attempt = 0; attempt < 4; attempt++) {
    try {
      const state = await readAnswer(deps.client, ref, signal);
      if (state.state === "answered") return state.text;
      if (state.state !== "running") return null;
    } catch {
      return null;
    }
    // The terminal frame can arrive a moment before the row is final.
    await sleepFor(stepMs * 0.5, signal);
  }
  return null;
}
