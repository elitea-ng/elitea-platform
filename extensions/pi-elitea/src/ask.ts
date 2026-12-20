/**
 * Elitea ask: send a question to an agent or pipeline, then consume the
 * durable event stream to the settled answer (or partial + resume hint).
 *
 * The flow is two POSTs (create conversation, send message) followed by a
 * read of the returned events_url. Idempotency comes from the client-generated
 * question_id — a replay returns the original execution, never a duplicate run.
 */
import { randomUUID } from "node:crypto";
import { ApiClient, ApiError, boundedText, errorText } from "./api.ts";
import { consumeEventsStream, type StreamResult } from "./events.ts";
import { readEliteaConfig } from "./extension.ts";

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

function createConversationBody(agentId: number, projectId: number, uuid: string) {
  return {
    name: `Pi ask — agent #${agentId}`,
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

export async function ask(
  client: ApiClient,
  origin: string,
  getToken: () => Promise<string | null>,
  input: { agentId: number; projectId: number; question: string; timeoutMs?: number; signal?: AbortSignal },
): Promise<AskResult> {
  const timeoutMs = input.timeoutMs ?? readTimeoutEnv() ?? DEFAULT_TIMEOUT_MS;
  const uuid = requestId();
  // Bound every stage of the ask by the same budget; a slow POST must not hang forever.
  const budget = AbortSignal.any([
    input.signal ?? new AbortController().signal,
    AbortSignal.timeout(timeoutMs),
  ]);
  // 1. Create a conversation for the ask (a single-turn conversation). The
  //    conversation's client_request_id is the same UUID as the question_id.
  const conversation = await client.post<{ uuid?: string }>(
    `/elitea_core/conversations/prompt_lib/${input.projectId}`,
    createConversationBody(input.agentId, input.projectId, uuid),
    { signal: budget },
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
    { params: { execution_contract: "agent.execute.application.v1" }, signal: budget },
  );
  if (!started?.events_url || !started?.execution_id) {
    throw new ApiError("server", "Chat send returned no execution");
  }

  // 3. Consume the event stream until settled, failed, or the timeout fires.
  const eventsUrl = started.events_url.startsWith("http")
    ? started.events_url
    : `${origin}${started.events_url.startsWith("/") ? "" : "/"}${started.events_url}`;
  const token = await getToken();
  const stream = await consumeEventsStream(eventsUrl, {
    token,
    signal: budget,
    timeoutMs,
    maxChars: MAX_ANSWER_CHARS,
  }).catch((error: unknown) => ({
    text: "",
    cursor: null,
    settled: null,
    closed: false,
    failure: undefined,
    answerFromError: error instanceof Error ? error : new Error(String(error)),
  }));

  const streamResult = stream as StreamResult & { answerFromError?: Error };
  if (streamResult.answerFromError && streamResult.text.length === 0) {
    throw streamResult.answerFromError;
  }
  const timedOut = !streamResult.closed && streamResult.settled === null && !streamResult.failure;
  const answer = streamResult.text || "";
  return {
    answer,
    executionId: started.execution_id,
    eventsUrl: started.events_url,
    cursor: streamResult.cursor,
    settled: streamResult.settled,
    closed: streamResult.closed,
    failure: streamResult.failure,
    timedOut,
  };
}

export function formatAskResult(result: AskResult): string {
  const lines: string[] = [];
  if (result.timedOut) {
    lines.push("Timed out — partial answer below.");
  } else if (result.failure) {
    lines.push(`Failed: ${result.failure.safe_message ?? result.failure.code ?? "unknown"}`);
  } else if (result.settled && result.settled !== "turn_ended" && result.settled !== "handed_off") {
    lines.push(`Ended: ${result.settled}`);
  }
  if (result.answer.length > 0) {
    lines.push(result.answer);
  } else if (!result.timedOut && !result.failure) {
    lines.push("The turn ended without an answer.");
  }
  const resume = [
    `execution ${result.executionId}`,
    result.cursor ? `cursor ${result.cursor}` : null,
    result.eventsUrl ? `resume: GET ${result.eventsUrl}` : null,
  ].filter(Boolean);
  if (resume.length > 1) lines.push(`\n${resume.join(" · ")}`);
  else if (resume.length === 1) lines.push(`\n${resume[0]}`);
  return lines.join("\n");
}
