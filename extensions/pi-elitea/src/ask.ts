/**
 * Elitea ask: send a question to an agent or pipeline, then consume the
 * durable event stream to the settled answer (or partial + resume hint).
 *
 * The flow is two POSTs (create conversation, send message) followed by a
 * read of the returned events_url. Idempotency comes from the client-generated
 * question_id — a replay returns the original execution, never a duplicate run.
 */
import { randomUUID } from "node:crypto";
import { ApiClient, ApiError } from "./api.ts";
import { consumeEventsStream, type StreamResult } from "./events.ts";

export const ASK_TOOL_NAME = "elitea_ask";
const DEFAULT_TIMEOUT_MS = 60_000;
const MAX_TIMEOUT_MS = 600_000;
const MAX_ANSWER_CHARS = 50_000;

export interface AskResult {
  /** The agent's answer text (a replay also returns the transcript's answer). */
  answer: string;
  /** The execution the turn ran. */
  executionId: string;
  /** The events_url of the turn (for resume). */
  eventsUrl: string;
  /** The frame cursor — the resume hint. */
  cursor: string | null;
  /** The terminal frame, or null when the stream closed/timed out. */
  settled: string | null;
  /** True when the stream reached its normal end. */
  closed: boolean;
  /** Set when execution.failed ended the stream. */
  failure?: StreamResult["failure"];
  /** True when the timeout fired (partial answer). */
  timedOut: boolean;
  /** Set when the connection broke after part of the answer arrived. */
  interrupted?: string;
}

/** Clamp a wait to 1 s..10 min: a larger value overflows setTimeout and fires at once. */
function clampTimeout(ms: number): number {
  return Number.isFinite(ms) ? Math.min(Math.max(ms, 1_000), MAX_TIMEOUT_MS) : DEFAULT_TIMEOUT_MS;
}

function readTimeoutEnv(): number | undefined {
  const raw = process.env.ELITEA_ASK_TIMEOUT_MS;
  if (!raw) return undefined;
  const n = Number(raw);
  if (!Number.isFinite(n) || n <= 0) return undefined;
  return Math.min(Math.max(n, 1_000), MAX_TIMEOUT_MS);
}

function requestId(): string {
  return randomUUID().toLowerCase();
}

/** One line of the question, so the conversation list says what was asked. */
function conversationName(agentId: number, question: string): string {
  const oneLine = question.replace(/\s+/g, " ").trim();
  const head = oneLine.length > 60 ? `${oneLine.slice(0, 59)}…` : oneLine;
  return `Pi ask — agent #${agentId}: ${head}`;
}

function createConversationBody(agentId: number, projectId: number, uuid: string, question: string) {
  return {
    name: conversationName(agentId, question),
    is_private: true,
    client_request_id: uuid,
    participants: [
      {
        entity_name: "application",
        entity_meta: { id: agentId, project_id: projectId },
      },
    ],
  };
}

interface ChatStarted {
  task_id: string;
  execution_id: string;
  command_id: string;
  response_message_id: string;
  events_url: string;
  created: boolean;
}

/** The two POSTs get their own bound; the answer wait has the caller's `timeoutMs`. */
const START_TIMEOUT_MS = 30_000;

/**
 * The events URL the server returned, as an absolute URL on the configured
 * origin. The bearer token goes with it, so any other origin is refused.
 */
export function sameOriginEventsUrl(origin: string, eventsUrl: string): string {
  let base: URL;
  let target: URL;
  try {
    base = new URL(origin);
    // A relative path joins the configured origin string as given (a sub-path
    // prefix such as https://host/elitea is kept); an absolute URL stands alone.
    const joined = /^[a-z][a-z0-9+.-]*:|^\/\//i.test(eventsUrl)
      ? eventsUrl
      : `${origin.replace(/\/+$/, "")}${eventsUrl.startsWith("/") ? "" : "/"}${eventsUrl}`;
    target = new URL(joined, base);
  } catch {
    throw new ApiError("server", "The events URL is not a valid URL");
  }
  if (target.origin !== base.origin) {
    throw new ApiError("server", "The events URL points to a different origin than the Elitea deployment; the credential was not sent");
  }
  return target.toString();
}

export async function ask(
  client: ApiClient,
  origin: string,
  getToken: () => Promise<string | null>,
  input: { agentId: number; projectId: number; question: string; timeoutMs?: number; signal?: AbortSignal },
): Promise<AskResult> {
  const timeoutMs = clampTimeout(input.timeoutMs ?? readTimeoutEnv() ?? DEFAULT_TIMEOUT_MS);
  const uuid = requestId();
  // 1. Create a conversation for the ask (a single-turn conversation). The
  //    conversation's client_request_id is the same UUID as the question_id.
  //    Each POST has its own bound and the caller's cancel; the answer wait
  //    below owns `timeoutMs`, so a slow start cannot eat the answer's time.
  const conversation = await client.post<{ uuid?: string }>(
    `/elitea_core/conversations/prompt_lib/${input.projectId}`,
    createConversationBody(input.agentId, input.projectId, uuid, input.question),
    { signal: input.signal, timeoutMs: START_TIMEOUT_MS },
  );
  const conversationUuid = conversation?.uuid;
  if (!conversationUuid) {
    throw new ApiError("server", "Conversation create returned no uuid");
  }

  // 2. Send the message.
  const started = await client.post<ChatStarted>(
    `/elitea_core/messages/prompt_lib/${input.projectId}/${conversationUuid}`,
    {
      payload: { user_input: input.question },
      project_id: input.projectId,
      participant_id: input.agentId,
      conversation_uuid: conversationUuid,
      question_id: uuid,
    },
    { params: { execution_contract: "agent.execute.application.v1" }, signal: input.signal, timeoutMs: START_TIMEOUT_MS },
  );
  if (!started?.events_url || !started?.execution_id) {
    throw new ApiError("server", "Chat send returned no execution");
  }

  // 3. Consume the event stream until settled, failed, or the timeout fires.
  //    Only the USER's signal is passed: the stream owns the timeout, and on
  //    it returns the partial answer instead of throwing.
  const eventsUrl = sameOriginEventsUrl(origin, started.events_url);
  const stream = await consumeEventsStream(eventsUrl, {
    token: await getToken(),
    signal: input.signal,
    timeoutMs,
    maxChars: MAX_ANSWER_CHARS,
  });
  return toAskResult(started, stream);
}

function toAskResult(started: ChatStarted, stream: StreamResult, priorCursor: string | null = null): AskResult {
  return {
    answer: stream.text,
    executionId: started.execution_id,
    eventsUrl: started.events_url,
    // A resume that saw no new frame keeps the caller's cursor, so it can resume again.
    cursor: stream.cursor ?? priorCursor,
    settled: stream.settled,
    closed: stream.closed,
    failure: stream.failure,
    interrupted: stream.interrupted,
    timedOut: !stream.closed && stream.settled === null && !stream.failure && !stream.interrupted,
  };
}

/** Continue reading a turn's event stream after `cursor` (the resume the answer's hint names). */
export async function resumeAsk(
  origin: string,
  getToken: () => Promise<string | null>,
  input: { eventsUrl: string; executionId?: string; cursor?: string | null; timeoutMs?: number; signal?: AbortSignal },
): Promise<AskResult> {
  const timeoutMs = clampTimeout(input.timeoutMs ?? readTimeoutEnv() ?? DEFAULT_TIMEOUT_MS);
  const stream = await consumeEventsStream(sameOriginEventsUrl(origin, input.eventsUrl), {
    token: await getToken(),
    signal: input.signal,
    timeoutMs,
    maxChars: MAX_ANSWER_CHARS,
    lastEventId: input.cursor ?? null,
  });
  return toAskResult(
    { task_id: "", execution_id: input.executionId ?? "", command_id: "", response_message_id: "", events_url: input.eventsUrl, created: false },
    stream,
    input.cursor ?? null,
  );
}

export function formatAskResult(result: AskResult): string {
  const lines: string[] = [];
  if (result.timedOut) {
    lines.push("Timed out — partial answer below.");
  } else if (result.interrupted) {
    lines.push("The connection broke — partial answer below.");
  } else if (result.failure) {
    lines.push(`Failed: ${result.failure.safe_message ?? result.failure.code ?? "unknown"}`);
  } else if (result.settled && result.settled !== "turn_ended" && result.settled !== "handed_off") {
    lines.push(`Ended: ${result.settled}`);
  }
  if (result.answer.length > 0) {
    lines.push(result.answer);
  } else if (!result.timedOut && !result.failure && !result.interrupted) {
    lines.push("The turn ended without an answer.");
  }
  const resume = [
    `execution ${result.executionId}`,
    result.cursor ? `cursor ${result.cursor}` : null,
    result.eventsUrl && result.settled === null ? `resume: elitea_ask_resume eventsUrl=${result.eventsUrl}${result.cursor ? ` cursor=${result.cursor}` : ""}` : null,
  ].filter(Boolean);
  if (resume.length > 1) lines.push(`\n${resume.join(" · ")}`);
  else if (resume.length === 1) lines.push(`\n${resume[0]}`);
  return lines.join("\n");
}
