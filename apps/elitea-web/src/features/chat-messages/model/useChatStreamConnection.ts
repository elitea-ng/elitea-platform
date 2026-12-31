/**
 * Observe one durable execution. Reconnect with its last delivered cursor.
 * After the short retry burst, retry every 30 seconds until close or unmount.
 * A connection outage does not establish that the execution failed.
 */
import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { t } from "@/shared/i18n";
import {
  outageRetryDelayMs,
  streamReconnectDelayMs,
  useExecutionEventStream,
  withResumeCursor,
  type ExecutionEventData,
} from "@/shared/api/sse";

/**
 * One subscription to one run: the URL currently open, and the cursor-free URL
 * a resume rebuilds from.
 *
 * `url: null` is the gap between a drop and its reopen — the connection is
 * closed, but the RUN is still this hook's, which is why the connection object
 * survives it. Collapsing that state to `null` would make `isStreaming` go
 * false for a second or eight mid-answer, and the composer would swap Stop
 * back for Send on a turn that has not stopped.
 */
interface StreamConnection {
  readonly baseUrl: string;
  readonly url: string | null;
}

/** What the transport wants told about the stream it asked for. */
export interface ChatStreamConnectionHandlers {
  /** One durable progress frame, in delivery order. */
  readonly onNodeEvent: (frame: ExecutionEventData) => void;
  /** The server reporting the EXECUTION failed — distinct from the stream dropping. */
  readonly onFailed: (frame: ExecutionEventData) => void;
  /**
   * Report an extended outage once. Keep observing the same execution.
   */
  readonly onConnectionInterrupted: (reason: string) => void;
  /** The connection works again after an outage that `onConnectionInterrupted` reported. */
  readonly onConnectionRestored?: (() => void) | undefined;
  /**
   * The stream failed before it ever opened or delivered a frame (a 403, a
   * 404, a pruned log). Return `true` to give up instead of retrying; the
   * connection then closes for good. A reattach to a run this viewer cannot
   * stream uses it (#6654). Omitted or `false` keeps the retry loop.
   */
  readonly onNeverOpened?: (() => boolean) | undefined;
  /** A steering frame (client contract 1.27): its SSE event name and its data. */
  readonly onSteer?: ((event: string, frame: ExecutionEventData) => void) | undefined;
}

/** @public The connection half of the chat transport. */
export interface ChatStreamConnection {
  /** A stream is open, or is between a drop and its scheduled reopen. */
  readonly isStreaming: boolean;
  /** Subscribe to `baseUrl`, from the beginning, with a fresh retry budget. */
  readonly open: (baseUrl: string) => void;
  /** Reopen now, from the last cursor, with a fresh retry budget: the person's Retry. A no-op while a stream is open. */
  readonly retryNow: () => void;
  /** Close the connection and cancel any pending reopen. Reconnects stop for good. */
  readonly close: () => void;
}

/**
 * Subscribe to whatever run `open` was last called with.
 *
 * The handlers are read through a ref: `useEventSource` keys its connection on
 * the URL and the registered event NAMES (never on handler identity), and this
 * hook must not become the thing that reopens a stream — a reopen mid-answer
 * replays from the cursor and duplicates what is already on screen.
 */
export function useChatStreamConnection(
  handlers: ChatStreamConnectionHandlers,
): ChatStreamConnection {
  const [connection, setConnection] = useState<StreamConnection | null>(null);
  const handlersRef = useRef(handlers);
  handlersRef.current = handlers;

  /** The durable cursor of the last frame delivered — what a resume sends back. */
  const cursorRef = useRef<string | null>(null);
  /** The turn is over (finished, failed, or stopped): a drop must NOT reconnect. */
  const doneRef = useRef(false);
  /** Consecutive failed reopen attempts; reset by any delivered frame. */
  const attemptRef = useRef(0);
  const outageReportedRef = useRef(false);
  /** The current subscription opened or delivered a frame at least once. */
  const openedRef = useRef(false);
  const retryTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(
    undefined,
  );

  const clearRetry = useCallback(() => {
    if (retryTimerRef.current === undefined) return;
    clearTimeout(retryTimerRef.current);
    retryTimerRef.current = undefined;
  }, []);

  /** The outage reported to the person is over: the connection works again, or the run it was about ended (Stop, a conversation switch, a new send). */
  const restored = useCallback(() => {
    if (!outageReportedRef.current) return;
    outageReportedRef.current = false;
    handlersRef.current.onConnectionRestored?.();
  }, []);

  const close = useCallback(() => {
    doneRef.current = true;
    clearRetry();
    restored();
    setConnection(null);
  }, [clearRetry, restored]);

  const open = useCallback(
    (baseUrl: string) => {
      clearRetry();
      cursorRef.current = null;
      attemptRef.current = 0;
      restored();
      openedRef.current = false;
      doneRef.current = false;
      setConnection({ baseUrl, url: baseUrl });
    },
    [clearRetry, restored],
  );

  const onOpen = useCallback(() => {
    openedRef.current = true;
    restored();
  }, [restored]);

  const onCursor = useCallback((cursor: string) => {
    cursorRef.current = cursor;
    openedRef.current = true;
    // A delivered frame is proof the connection works, so the next drop starts
    // its backoff from the top instead of inheriting a spent budget.
    attemptRef.current = 0;
    restored();
  }, [restored]);

  const onNodeEvent = useCallback((frame: ExecutionEventData) => {
    openedRef.current = true;
    handlersRef.current.onNodeEvent(frame);
  }, []);

  const onFailed = useCallback((frame: ExecutionEventData) => {
    openedRef.current = true;
    handlersRef.current.onFailed(frame);
  }, []);

  const onSteer = useCallback((event: string, frame: ExecutionEventData) => {
    openedRef.current = true;
    handlersRef.current.onSteer?.(event, frame);
  }, []);

  const onError = useCallback(() => {
    // Transport-level: the stream never opened, or dropped mid-answer.
    if (doneRef.current) {
      close();
      return;
    }
    const baseUrl = connection?.baseUrl;
    if (baseUrl === undefined) return;
    if (!openedRef.current && handlersRef.current.onNeverOpened?.() === true) {
      close();
      return;
    }

    const attempt = attemptRef.current + 1;
    const shortDelay = streamReconnectDelayMs(attempt);
    if (shortDelay === undefined && !outageReportedRef.current) {
      outageReportedRef.current = true;
      handlersRef.current.onConnectionInterrupted(
        t(
          "chatMessages.stream.reconnecting",
          "Connection interrupted. Reconnecting to the existing run.",
        ),
      );
    }
    // Bound the request rate, not the lifetime of the durable execution.
    // Keep the counter bounded during long outages.
    if (shortDelay !== undefined) attemptRef.current = attempt;
    // Both waits are full jitters (ADR-0076): clients that lost one pod do not come back together.
    const delay = shortDelay ?? outageRetryDelayMs();
    clearRetry();
    // Drop the failed connection NOW rather than at reopen time: it is dead
    // either way, and clearing the URL first is what makes the reopen re-run
    // the subscription effect even when the resumed URL is byte-identical.
    setConnection({ baseUrl, url: null });
    retryTimerRef.current = setTimeout(() => {
      retryTimerRef.current = undefined;
      setConnection({
        baseUrl,
        url: withResumeCursor(baseUrl, cursorRef.current),
      });
    }, delay);
  }, [connection, close, clearRetry]);

  const retryNow = useCallback(() => {
    if (doneRef.current) return;
    clearRetry();
    attemptRef.current = 0;
    setConnection((current) => (current === null || current.url !== null ? current : { baseUrl: current.baseUrl, url: withResumeCursor(current.baseUrl, cursorRef.current) }));
  }, [clearRetry]);

  // No `onReplayReset`, and that is the handling rather than an omission.
  // `execution.replay_reset` says the durable log was pruned past the cursor
  // this client resumed from, so some progress frames are gone for good — a
  // hole in the transcript, not a failed turn and not a reason to reconnect
  // onto the same pruned cursor. `useExecutionEventStream` registers the event
  // name either way (an unregistered name is dropped SILENTLY by EventSource),
  // and `onCursor` fires for it like any other, so the cursor moves past the
  // gap and the surviving frames still finish the answer. A no-op callback
  // here would only look like handling that is not there.
  useExecutionEventStream(connection?.url ?? null, {
    onNodeEvent,
    onFailed,
    onSteer,
    onCursor,
    onError,
    onOpen,
  });

  // Release a pending reconnect on unmount. HONEST SCOPE: this is timer
  // hygiene, not the mechanism that stops a post-unmount stream — a late
  // `setConnection` on an unmounted component is already inert, so removing
  // this changes no observable behaviour and no test can prove it. What
  // actually keeps frames out after unmount is `useEventSource`'s own
  // `source.close()` teardown, which the unmount test does pin.
  useEffect(() => clearRetry, [clearRetry]);

  return useMemo(
    () => ({ isStreaming: connection !== null, open, close, retryNow }),
    [connection, open, close, retryNow],
  );
}
