import { useCallback, useEffect, useMemo, useReducer, useRef } from 'react';

import {
  draftReducer,
  draftStreamReader,
  networkFailure,
  refusalFailure,
  type DraftAction,
  type DraftState,
  type DraftStreamFailure,
} from '@elitea/client-core/agent-builder';
import { EventStreamParser } from '@elitea/client-core/stream';

import { EliteaApiError, eliteaFetch } from '@/shared/api/generated/mutator';
import { hasBackendCapability } from '@/shared/config/backendCapabilities';

import { pipelineDraftBody, pipelineDraftPath, readPipelineDraft, type PipelineDraftRequest, type PipelineDraftResult } from './pipelineDraft';

/**
 * One Build with AI or Edit with AI click, streamed when this build serves the
 * stream (`aiDraftStreaming`) and one-shot otherwise. Both end in the same
 * states of the shared draft reducer: streaming, a draft to review, or one
 * failure.
 *
 * The request is a plain read of the saved version on the server's side: it
 * writes nothing. Closing the dialog calls `cancel`, which aborts the request,
 * so a click that was walked away from stops costing a model call; an answer
 * that arrives after the abort is dropped and never reaches the state.
 */
export interface PipelineDraftRun {
  readonly state: DraftState<PipelineDraftResult>;
  /** Runs one click; resolves to the draft, or undefined when it failed or was cancelled. */
  readonly run: (projectId: string, request: PipelineDraftRequest) => Promise<PipelineDraftResult | undefined>;
  readonly cancel: () => void;
  readonly reset: () => void;
}

const IDLE: DraftState<PipelineDraftResult> = { phase: 'idle' };
const MALFORMED: DraftStreamFailure = { code: 'draft_malformed', status: 502, message: 'The server sent a draft this app cannot read.' };
const JSON_HEADERS = { 'Content-Type': 'application/json' } as const;

/** The failure a refusal before the stream opened, or a thrown error, becomes. */
function failureOf(error: unknown): DraftStreamFailure {
  if (error instanceof EliteaApiError && error.failure.kind === 'http') return refusalFailure(error.failure.status, error.failure.body);
  return networkFailure(error);
}

async function readStream(path: string, body: string, signal: AbortSignal, dispatch: (action: DraftAction<PipelineDraftResult>) => void): Promise<void> {
  const response = await eliteaFetch<{ data: ReadableStream<Uint8Array> | null }>(
    path,
    { method: 'POST', headers: { ...JSON_HEADERS, Accept: 'text/event-stream' }, body, signal },
    { stream: true },
  );
  const reader = draftStreamReader<PipelineDraftResult>(dispatch, readPipelineDraft);
  const parser = new EventStreamParser();
  const source = response.data?.getReader();
  while (source !== undefined) {
    const chunk = await source.read();
    if (chunk.done) break;
    reader.feed(parser.push(chunk.value));
  }
  reader.feed(parser.end());
  reader.finish();
}

async function readOnce(path: string, body: string, signal: AbortSignal, dispatch: (action: DraftAction<PipelineDraftResult>) => void): Promise<void> {
  const response = await eliteaFetch<{ data: unknown }>(path, { method: 'POST', headers: JSON_HEADERS, body, signal });
  const draft = readPipelineDraft(response.data);
  dispatch(draft === undefined ? { type: 'error', failure: MALFORMED } : { type: 'complete', draft });
}

export function usePipelineDraftRequest(): PipelineDraftRun {
  const [state, dispatch] = useReducer(draftReducer<PipelineDraftResult>, IDLE);
  const controller = useRef<AbortController | null>(null);

  const cancel = useCallback(() => {
    controller.current?.abort();
    controller.current = null;
  }, []);
  // Leaving the dialog, by any route, ends the request.
  useEffect(() => cancel, [cancel]);

  const run = useCallback(
    async (projectId: string, request: PipelineDraftRequest): Promise<PipelineDraftResult | undefined> => {
      cancel();
      const own = new AbortController();
      controller.current = own;
      let result: PipelineDraftResult | undefined;
      const fold = (action: DraftAction<PipelineDraftResult>): void => {
        if (own.signal.aborted) return;
        if (action.type === 'complete') result = action.draft;
        dispatch(action);
      };
      dispatch({ type: 'start' });
      const stream = hasBackendCapability('aiDraftStreaming');
      const path = pipelineDraftPath(projectId, request.mode, stream);
      const body = JSON.stringify(pipelineDraftBody(request));
      try {
        await (stream ? readStream : readOnce)(path, body, own.signal, fold);
      } catch (error) {
        if (!own.signal.aborted) fold({ type: 'error', failure: failureOf(error) });
      } finally {
        if (controller.current === own) controller.current = null;
      }
      return own.signal.aborted ? undefined : result;
    },
    [cancel],
  );

  const reset = useCallback(() => {
    cancel();
    dispatch({ type: 'reset' });
  }, [cancel]);

  return useMemo(() => ({ state, run, cancel, reset }), [state, run, cancel, reset]);
}
