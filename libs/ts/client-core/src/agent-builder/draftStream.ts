/**
 * The streamed agent draft (ADR-0037 decision 4), as pure state shared by the
 * web, desktop and mobile builders.
 *
 * The server route is `generateApplicationDraftStream`
 * (`POST /elitea_core/generate_application_draft_stream/prompt_lib/{project_id}`).
 * It answers `draft.token` frames (model text, shown while it arrives), then
 * one `draft.complete` (the validated draft) or one `draft.error`. Each host
 * reads the bytes with its own HTTP client, feeds them to `EventStreamParser`
 * (`../stream`), and folds the events with `draftReducer`.
 */
import { parseEventData, type SseEvent } from '../stream';

/** The draft stream's event names. */
export const DRAFT_EVENT = {
  token: 'draft.token',
  complete: 'draft.complete',
  error: 'draft.error',
} as const;

/** One suggested project resource of a generated draft. */
export interface DraftSuggestion {
  readonly id: string;
  readonly name: string;
  readonly type?: string | undefined;
  readonly description?: string | undefined;
  readonly agent_type?: string | undefined;
}

/** The validated draft `draft.complete` carries (the `ApplicationDraft` schema). */
export interface StreamedAgentDraft {
  readonly name: string;
  readonly description: string;
  readonly instructions: string;
  readonly welcome_message: string;
  readonly conversation_starters: readonly string[];
  /**
   * The persona the model proposed (ADR-0050 decision 1a): an `AgentSoulV1`
   * document the server already checked. Absent when it proposed none.
   */
  readonly soul?: Readonly<Record<string, unknown>> | undefined;
  readonly suggested_toolkits: readonly DraftSuggestion[];
  readonly suggested_mcp: readonly DraftSuggestion[];
  readonly suggested_pipelines: readonly DraftSuggestion[];
  readonly suggested_agents: readonly DraftSuggestion[];
  readonly suggested_skills: readonly DraftSuggestion[];
}

/** One problem a refused draft names (the `PipelineDraftIssue` schema of a pipeline draft). */
export interface DraftFailureIssue {
  readonly code: string;
  readonly message: string;
  readonly node_id?: string | undefined;
  readonly field?: string | undefined;
  readonly suggestion?: string | undefined;
}

/** The data of `draft.error` (the `DraftStreamError` schema). */
export interface DraftStreamFailure {
  readonly code: string;
  readonly status: number;
  readonly message: string;
  /** The rules a refused pipeline draft broke, by node. Absent for an agent draft. */
  readonly issues?: readonly DraftFailureIssue[] | undefined;
  /** The revision a pipeline draft's 409 says the saved version has now. */
  readonly currentRevision?: string | undefined;
}

/** One turn of the builder conversation, as the route takes it. */
export interface DraftTurn {
  readonly role: 'user' | 'assistant';
  readonly content: string;
}

/**
 * Appends one exchange to the builder conversation: the request and a short
 * statement of the draft it produced (the route is shown the draft itself as
 * `current_draft`, so the assistant turn only needs to name it).
 */
export function recordTurn(
  turns: readonly DraftTurn[],
  request: string,
  draft: { readonly name: string; readonly description: string },
): DraftTurn[] {
  return [...turns, { role: 'user', content: request }, { role: 'assistant', content: `${draft.name}: ${draft.description}` }];
}

/** The route keeps at most this many history turns; the client sends no more. */
export const MAX_DRAFT_HISTORY = 20;

/** Reads the data of a `draft.complete` frame into a draft, or undefined when it is not one. */
export type DraftReader<D> = (data: unknown) => D | undefined;

/**
 * The events of a draft stream. `D` is the draft a `draft.complete` frame
 * carries: the agent draft by default, a pipeline draft for the pipeline
 * builder, which shares everything else.
 */
export type DraftStreamEvent<D = StreamedAgentDraft> =
  | { readonly type: 'token'; readonly text: string }
  | { readonly type: 'complete'; readonly draft: D }
  | { readonly type: 'error'; readonly failure: DraftStreamFailure };

const list = (value: unknown): DraftSuggestion[] => (Array.isArray(value) ? (value as DraftSuggestion[]) : []);
const text = (value: unknown): string => (typeof value === 'string' ? value : '');
const soulOf = (value: unknown): Readonly<Record<string, unknown>> | undefined =>
  typeof value === 'object' && value !== null && !Array.isArray(value) ? (value as Record<string, unknown>) : undefined;

/** The draft in a `draft.complete` frame or a one-shot `ApplicationDraft` answer, or undefined when it is not one. */
export function readDraft(data: unknown): StreamedAgentDraft | undefined {
  if (typeof data !== 'object' || data === null) return undefined;
  const raw = data as Record<string, unknown>;
  if (typeof raw['name'] !== 'string' || typeof raw['instructions'] !== 'string') return undefined;
  const soul = soulOf(raw['soul']);
  return {
    name: raw['name'],
    description: text(raw['description']),
    instructions: raw['instructions'],
    welcome_message: text(raw['welcome_message']),
    conversation_starters: Array.isArray(raw['conversation_starters']) ? raw['conversation_starters'].filter((s): s is string => typeof s === 'string') : [],
    ...(soul === undefined ? {} : { soul }),
    suggested_toolkits: list(raw['suggested_toolkits']),
    suggested_mcp: list(raw['suggested_mcp']),
    suggested_pipelines: list(raw['suggested_pipelines']),
    suggested_agents: list(raw['suggested_agents']),
    suggested_skills: list(raw['suggested_skills']),
  };
}

const REFUSAL_FALLBACK = 'The draft could not be generated. Try again.';

/** The issues of a refusal body or an error frame; entries without a code and a message are dropped. */
function readIssues(value: unknown): readonly DraftFailureIssue[] | undefined {
  if (!Array.isArray(value)) return undefined;
  const issues = value.flatMap((entry): DraftFailureIssue[] => {
    if (typeof entry !== 'object' || entry === null) return [];
    const raw = entry as Record<string, unknown>;
    if (typeof raw['code'] !== 'string' || typeof raw['message'] !== 'string') return [];
    return [
      {
        code: raw['code'],
        message: raw['message'],
        ...(typeof raw['node_id'] === 'string' ? { node_id: raw['node_id'] } : {}),
        ...(typeof raw['field'] === 'string' ? { field: raw['field'] } : {}),
        ...(typeof raw['suggestion'] === 'string' ? { suggestion: raw['suggestion'] } : {}),
      },
    ];
  });
  return issues.length > 0 ? issues : undefined;
}

const withDetail = (issues: readonly DraftFailureIssue[] | undefined, currentRevision?: unknown): Pick<DraftStreamFailure, 'issues' | 'currentRevision'> => ({
  ...(issues === undefined ? {} : { issues }),
  ...(typeof currentRevision === 'string' && currentRevision !== '' ? { currentRevision } : {}),
});

/**
 * The failure an HTTP refusal before the stream opened becomes (400, 403,
 * 503, ...): the JSON body's `error` and `code`, else the status alone.
 * `body` is the parsed body, or undefined when there was none.
 */
export function refusalFailure(status: number, body: unknown): DraftStreamFailure {
  const raw = typeof body === 'object' && body !== null ? (body as { error?: unknown; code?: unknown; issues?: unknown; current_revision?: unknown }) : {};
  return {
    code: typeof raw.code === 'string' ? raw.code : `http_${String(status)}`,
    status,
    message: typeof raw.error === 'string' && raw.error !== '' ? raw.error : REFUSAL_FALLBACK,
    ...withDetail(readIssues(raw.issues), raw.current_revision),
  };
}

/** `refusalFailure` for a body read as text (not JSON is the same as no body). */
export function refusalFailureFromText(status: number, text: string): DraftStreamFailure {
  try {
    return refusalFailure(status, JSON.parse(text) as unknown);
  } catch {
    return refusalFailure(status, undefined);
  }
}

/** The failure a thrown error (a dropped connection, a client error) becomes. */
export function networkFailure(error: unknown): DraftStreamFailure {
  return { code: 'network', status: 0, message: error instanceof Error && error.message !== '' ? error.message : REFUSAL_FALLBACK };
}

/** One SSE event of the draft stream as a builder event; unknown events are ignored (undefined). */
export function draftStreamEvent(event: SseEvent): DraftStreamEvent | undefined;
export function draftStreamEvent<D>(event: SseEvent, read: DraftReader<D>): DraftStreamEvent<D> | undefined;
export function draftStreamEvent<D>(event: SseEvent, read: DraftReader<D> = readDraft as unknown as DraftReader<D>): DraftStreamEvent<D> | undefined {
  const data = parseEventData(event.data);
  if (event.event === DRAFT_EVENT.token) {
    const delta = typeof data === 'object' && data !== null ? (data as { text?: unknown }).text : undefined;
    return typeof delta === 'string' ? { type: 'token', text: delta } : undefined;
  }
  if (event.event === DRAFT_EVENT.complete) {
    const draft = read(data);
    return draft === undefined ? malformed() : { type: 'complete', draft };
  }
  if (event.event === DRAFT_EVENT.error) {
    const raw = typeof data === 'object' && data !== null ? (data as Record<string, unknown>) : {};
    return {
      type: 'error',
      failure: {
        code: text(raw['code']) || 'draft_failed',
        status: typeof raw['status'] === 'number' ? raw['status'] : 502,
        message: text(raw['message']) || 'The draft could not be generated.',
        ...withDetail(readIssues(raw['issues'])),
      },
    };
  }
  return undefined;
}

const malformed = (): DraftStreamEvent<never> => ({ type: 'error', failure: { code: 'draft_malformed', status: 502, message: 'The server sent a draft this app cannot read.' } });

/** The builder: idle, streaming (with the text so far), a draft to review, or a failure. */
export type DraftState<D = StreamedAgentDraft> =
  | { readonly phase: 'idle' }
  | { readonly phase: 'streaming'; readonly text: string }
  | { readonly phase: 'review'; readonly draft: D; readonly text: string }
  | { readonly phase: 'failed'; readonly failure: DraftStreamFailure; readonly text: string };

export const INITIAL_DRAFT_STATE: DraftState = { phase: 'idle' };

export type DraftAction<D = StreamedAgentDraft> = DraftStreamEvent<D> | { readonly type: 'start' } | { readonly type: 'reset' } | { readonly type: 'ended' };

/** The failure a stream that ended without `draft.complete` or `draft.error` becomes. */
export const STREAM_CUT_FAILURE: DraftStreamFailure = { code: 'stream_cut', status: 502, message: 'The connection closed before the draft was complete. Try again.' };

/** Folds one action. A token after the end, or an end after a result, changes nothing. */
export function draftReducer<D = StreamedAgentDraft>(state: DraftState<D>, action: DraftAction<D>): DraftState<D> {
  switch (action.type) {
    case 'start':
      return { phase: 'streaming', text: '' };
    case 'reset':
      return { phase: 'idle' };
    case 'token':
      return state.phase === 'streaming' ? { phase: 'streaming', text: state.text + action.text } : state;
    case 'complete':
      return state.phase === 'streaming' ? { phase: 'review', draft: action.draft, text: state.text } : state;
    case 'error':
      return state.phase === 'streaming' ? { phase: 'failed', failure: action.failure, text: state.text } : state;
    case 'ended':
      return state.phase === 'streaming' ? { phase: 'failed', failure: STREAM_CUT_FAILURE, text: state.text } : state;
    default:
      return action satisfies never;
  }
}

/** The fields of a draft the model is shown when it revises one (`current_draft`). */
export interface CurrentDraft {
  readonly name: string;
  readonly description: string;
  readonly instructions: string;
  readonly welcome_message?: string;
  readonly conversation_starters?: readonly string[];
  /** The persona under review, so a refinement keeps or changes it. */
  readonly soul?: Readonly<Record<string, unknown>> | undefined;
}

export interface DraftRequestInput {
  readonly request: string;
  readonly history?: readonly DraftTurn[];
  readonly current?: CurrentDraft | undefined;
  /** True when the reviewer removed the persona: the server then never proposes one. */
  readonly soulDeclined?: boolean | undefined;
}

/** The route's request body: the newest turns only, and the current draft when one is being revised. */
export function draftRequestBody(input: DraftRequestInput): Record<string, unknown> {
  const history = (input.history ?? []).filter((turn) => turn.content.trim() !== '').slice(-MAX_DRAFT_HISTORY);
  return {
    user_description: input.request,
    ...(history.length > 0 ? { conversation_history: history.map((turn) => ({ role: turn.role, content: turn.content })) } : {}),
    ...(input.current === undefined ? {} : { current_draft: input.current }),
    ...(input.soulDeclined === true ? { soul_declined: true } : {}),
  };
}

/**
 * Reads a whole stream of decoded events into actions, in order, and ends
 * the stream with `ended` (a no-op after a result). Hosts with an async byte
 * stream call `feed` per chunk and `finish` at the end.
 */
export interface DraftStreamReader {
  feed(events: readonly SseEvent[]): void;
  finish(): void;
}

export function draftStreamReader(dispatch: (action: DraftAction) => void): DraftStreamReader;
export function draftStreamReader<D>(dispatch: (action: DraftAction<D>) => void, read: DraftReader<D>): DraftStreamReader;
export function draftStreamReader<D>(dispatch: (action: DraftAction<D>) => void, read: DraftReader<D> = readDraft as unknown as DraftReader<D>): DraftStreamReader {
  return {
    feed(events) {
      for (const event of events) {
        const action = draftStreamEvent(event, read);
        if (action !== undefined) dispatch(action);
      }
    },
    finish() {
      dispatch({ type: 'ended' });
    },
  };
}
