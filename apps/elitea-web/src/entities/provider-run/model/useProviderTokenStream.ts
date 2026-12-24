/**
 * Follow a provider run's answer as it is written (issue #3975).
 *
 * elitea-main relays the provider's token stream to the user who invoked the
 * tool on the project event stream (GET /events/prompt_lib/{projectId}): one
 * `provider_token` frame per batch of fragments, `{invocation_id, seq, text}`,
 * and one `provider_token_end` frame, `{invocation_id, seq, status, complete,
 * tokens_in?, tokens_out?, duration_ms?}`. The server relays them to the
 * invoking user only. This hook follows them for ONE run and hands its frames
 * on in order; what they add to the answer is the merge's call
 * (`createAnswerMerge`), because the poll carries the same fragments.
 *
 * THE SUBSCRIPTION LIVES AS LONG AS THE RUN. `active` opens it — from the
 * moment the question is sent, BEFORE the invoke answers with an id, so the
 * first fragments are not lost to a connection still opening — and the run's
 * end closes it. Frames that arrive before the id is known are held (bounded)
 * and replayed once it is; frames of any other run are dropped.
 *
 * IT IS A PREVIEW and may fail in every way a live stream can: no
 * `EventSource`, a refused connection, a dropped frame. None of that is an
 * error here. The caller's poll is the answer, and keeps running.
 */
import { useEffect, useId, useMemo, useRef } from 'react';

import { useSharedEventSource } from '@/shared/api/sse';
import { getConfig } from '@/shared/config';
import type { ProjectId } from '@elitea/client-core/ids';

/** The SSE event name of one batch of answer fragments. */
const PROVIDER_TOKEN_EVENT = 'provider_token';
/** The SSE event name of a run's last frame. */
const PROVIDER_TOKEN_END_EVENT = 'provider_token_end';

/** How many frames are held for a run whose id is not known yet. */
const MAX_EARLY_FRAMES = 2000;

/** A run's last frame: how it ended and what it cost. */
interface ProviderTokenEnd {
  readonly status: string;
  /** False when the provider's stream broke before the run ended: the poll has the rest. */
  readonly complete: boolean;
  readonly tokensIn?: number;
  readonly tokensOut?: number;
  readonly durationMs?: number;
}

interface ProviderTokenHandlers {
  /** One batch of fragments, numbered from 0 in the order they were written. */
  readonly onToken: (seq: number, text: string) => void;
  readonly onEnd?: (end: ProviderTokenEnd) => void;
}

type Frame =
  | { readonly kind: 'token'; readonly id: string; readonly seq: number; readonly text: string }
  | { readonly kind: 'end'; readonly id: string; readonly end: ProviderTokenEnd };

function record(data: string): Record<string, unknown> | null {
  try {
    const value: unknown = JSON.parse(data);
    return typeof value === 'object' && value !== null ? (value as Record<string, unknown>) : null;
  } catch {
    return null;
  }
}

/** The counts an end frame carries, each only when it is a number. */
function counts(frame: Record<string, unknown>): Pick<ProviderTokenEnd, 'tokensIn' | 'tokensOut' | 'durationMs'> {
  const { tokens_in: tokensIn, tokens_out: tokensOut, duration_ms: durationMs } = frame;
  return {
    ...(typeof tokensIn === 'number' ? { tokensIn } : {}),
    ...(typeof tokensOut === 'number' ? { tokensOut } : {}),
    ...(typeof durationMs === 'number' ? { durationMs } : {}),
  };
}

function deliver(handlers: ProviderTokenHandlers, frame: Frame): void {
  if (frame.kind === 'token') handlers.onToken(frame.seq, frame.text);
  else handlers.onEnd?.(frame.end);
}

/** Parse one frame strictly; `null` for anything else. */
function parseFrame(kind: Frame['kind'], data: string): Frame | null {
  const frame = record(data);
  if (frame === null) return null;
  const { invocation_id: id, seq, text } = frame;
  if (typeof id !== 'string' || id === '') return null;
  if (kind === 'token') {
    if (typeof seq !== 'number' || !Number.isInteger(seq) || typeof text !== 'string') return null;
    return { kind, id, seq, text };
  }
  const end: ProviderTokenEnd = {
    status: typeof frame['status'] === 'string' ? frame['status'] : '',
    complete: frame['complete'] === true,
    ...counts(frame),
  };
  return { kind, id, end };
}

/** Follow the answer of the run `invocationId` in `projectId` while `active`. */
export function useProviderTokenStream(
  projectId: ProjectId | null | undefined,
  active: boolean,
  invocationId: string | null,
  handlers: ProviderTokenHandlers,
): void {
  const handlersRef = useRef(handlers);
  const invocationRef = useRef(invocationId);
  const early = useRef<Frame[]>([]);
  useEffect(() => {
    handlersRef.current = handlers;
  });

  const receive = (frame: Frame | null): void => {
    if (frame === null) return;
    const current = invocationRef.current;
    if (current === null) {
      if (early.current.length < MAX_EARLY_FRAMES) early.current.push(frame);
      return;
    }
    if (frame.id === current) deliver(handlersRef.current, frame);
  };

  // The id arrived: replay what was held for it, drop the rest.
  useEffect(() => {
    invocationRef.current = invocationId;
    if (invocationId === null) return;
    const held = early.current;
    early.current = [];
    for (const frame of held) if (frame.id === invocationId) deliver(handlersRef.current, frame);
  }, [invocationId]);

  // A run that ended forgets what it held.
  useEffect(() => {
    if (!active) early.current = [];
  }, [active]);

  const config = getConfig();
  const serverUrl = config.status === 'ok' ? config.config.vite_server_url : null;
  const project = projectId === null || projectId === undefined || projectId === '' ? null : String(projectId);
  const streamUrl = useMemo(
    () => (active && project !== null && serverUrl ? `${serverUrl}/events/prompt_lib/${project}` : null),
    [active, project, serverUrl],
  );
  // A channel of its own: two runs on one page each see every frame.
  const channel = `provider-tokens:${useId()}`;
  useSharedEventSource(streamUrl, channel, {
    [PROVIDER_TOKEN_EVENT]: (event: MessageEvent) => receive(parseFrame('token', String(event.data))),
    [PROVIDER_TOKEN_END_EVENT]: (event: MessageEvent) => receive(parseFrame('end', String(event.data))),
  });
}
