/**
 * Ask an agent or pipeline: start one turn and describe how it ended.
 *
 * A turn is two POSTs (create the conversation, send the message) and then the
 * event stream (turn.ts). Both POSTs carry a client-generated UUID and are
 * idempotent on the server, so a lost answer is repeated with the same body and
 * never starts a second run (API_CONTRACT.md, "Chat send and question_id").
 */
import { randomUUID } from "node:crypto";
import { clientProfile } from "./client-profile.ts";
import { ApiError, sleepFor, type ApiClient } from "./api.ts";
import { parseObjectId, type ObjectId } from "./ids.ts";
import { normalizeOrigin } from "./origin.ts";
import { asRecord, asString } from "./pause.ts";
import { plainId, safeLine, safeText } from "./safe-text.ts";
import type { TurnRef } from "./transcript.ts";
import type { TurnOutcome } from "./turn.ts";

const DEFAULT_TIMEOUT_MS = 60_000;
const MAX_TIMEOUT_MS = 600_000;
export const MAX_ANSWER_CHARS = 40_000;
/** Each POST has its own bound; the answer wait has the caller's budget. */
const START_TIMEOUT_MS = 30_000;
/** Tries of an idempotent POST whose answer was lost or that met a full server. */
const START_TRIES = 3;

/** Clamp a wait to 1 s..10 min: a larger value overflows setTimeout and fires at once. */
export function clampTimeout(ms: number | undefined): number {
  const env = Number(process.env.ELITEA_ASK_TIMEOUT_MS);
  const wanted = ms ?? (Number.isFinite(env) && env > 0 ? env : DEFAULT_TIMEOUT_MS);
  return Number.isFinite(wanted) ? Math.min(Math.max(wanted, 1_000), MAX_TIMEOUT_MS) : DEFAULT_TIMEOUT_MS;
}

/** The conversation a turn is sent to. */
export interface ConversationRef {
  uuid: string;
  /** The id for people and web links, when the server named it. */
  id?: string;
  /** The conversation's row id of the agent: what a send names, never the agent's own id. */
  participantId: ObjectId;
  /** What the person knows the agent by. */
  agent: string;
}

/** The id of one question; the server refuses an upper-case UUID. */
export function newQuestionId(): string {
  return randomUUID().toLowerCase();
}

/** One line of the question, so the conversation list says what was asked (the server allows 128 characters). */
function conversationName(agentId: ObjectId, question: string): string {
  const oneLine = question.replace(/\s+/g, " ").trim();
  const head = oneLine.length > 60 ? `${[...oneLine].slice(0, 59).join("")}…` : oneLine;
  return `${clientProfile().conversationLabel} — agent #${agentId}: ${head}`;
}

/** POST a body that the server recognises when it is sent again. */
export async function repeatablePost<T>(client: ApiClient, path: string, body: unknown, options: {
  params?: Record<string, string>;
  signal?: AbortSignal;
  stepMs: number;
}): Promise<T> {
  for (let attempt = 1; ; attempt++) {
    try {
      return await client.post<T>(path, body, { params: options.params, signal: options.signal, timeoutMs: START_TIMEOUT_MS });
    } catch (error) {
      const again = error instanceof ApiError && (error.kind === "transport" || error.status === 502 || error.status === 503 || error.status === 504);
      if (!again || attempt >= START_TRIES || options.signal?.aborted) throw error;
      await sleepFor(Math.min(error.retryAfterMs ?? options.stepMs * attempt, 5_000), options.signal);
    }
  }
}

/** The participant row of `agentId` in a conversation the server returned. */
export function agentParticipant(participants: unknown, agentId: ObjectId): { id: ObjectId; agent: string } | null {
  for (const raw of Array.isArray(participants) ? participants : []) {
    const row = asRecord(raw);
    if (row?.entity_name !== "application" || parseObjectId(asRecord(row.entity_meta)?.id) !== agentId) continue;
    const id = parseObjectId(row.id);
    if (id === null) continue;
    const name = asString(asRecord(row.meta)?.name);
    return { id, agent: name ? `${safeLine(name, 120)} (#${agentId})` : `agent #${agentId}` };
  }
  return null;
}

export async function createConversation(
  client: ApiClient,
  input: { agentId: ObjectId; projectId: ObjectId; question: string; questionId: string; signal?: AbortSignal; stepMs?: number },
): Promise<ConversationRef> {
  const created = await repeatablePost<Record<string, unknown>>(
    client,
    `/elitea_core/conversations/prompt_lib/${input.projectId}`,
    {
      name: conversationName(input.agentId, input.question),
      is_private: true,
      client_request_id: input.questionId,
      participants: [{ entity_name: "application", entity_meta: { id: input.agentId, project_id: input.projectId } }],
    },
    { signal: input.signal, stepMs: input.stepMs ?? 1_000 },
  );
  const uuid = plainId(created?.uuid);
  const id = plainId(created?.id);
  if (uuid === null) throw new ApiError("server", "The new conversation has no uuid");
  const participant = agentParticipant(created.participants, input.agentId);
  if (participant === null) {
    throw new ApiError("not-found", `Agent #${input.agentId} is not in the new conversation. Check the id with elitea_list_agents or elitea_list_pipelines.`);
  }
  return { uuid, ...(id ? { id } : {}), participantId: participant.id, agent: participant.agent };
}

/** Send the question; the same `questionId` and body always name the same run. */
export async function sendQuestion(
  client: ApiClient,
  input: { conversation: ConversationRef; projectId: ObjectId; question: string; questionId: string; signal?: AbortSignal; stepMs?: number },
): Promise<TurnRef> {
  const started = await repeatablePost<Record<string, unknown>>(
    client,
    `/elitea_core/messages/prompt_lib/${input.projectId}/${encodeURIComponent(input.conversation.uuid)}`,
    {
      payload: { user_input: input.question },
      project_id: input.projectId,
      participant_id: input.conversation.participantId,
      conversation_uuid: input.conversation.uuid,
      question_id: input.questionId,
    },
    { params: { execution_contract: "agent.execute.application.v1" }, signal: input.signal, stepMs: input.stepMs ?? 1_000 },
  );
  return {
    projectId: input.projectId,
    conversationUuid: input.conversation.uuid,
    ...(input.conversation.id ? { conversationId: input.conversation.id } : {}),
    agent: input.conversation.agent,
    about: safeLine(input.question, 160),
    ...startedIds(started),
  };
}

/** `execution_id` and `response_message_id` of a ChatExecutionStarted answer (send and continue). */
export function startedIds(started: Record<string, unknown> | undefined): { messageId: string; executionId: string } {
  const executionId = plainId(started?.execution_id);
  const messageId = plainId(started?.response_message_id);
  if (executionId === null || messageId === null) {
    throw new ApiError("server", "The server started no run");
  }
  return { executionId, messageId };
}

/** The conversation in the web app: the place for everything Pi cannot do. */
export function webLink(origin: string, ref: Pick<TurnRef, "projectId" | "conversationUuid" | "conversationId">): string {
  return `${normalizeOrigin(origin)}/app/${ref.projectId}/chat/${encodeURIComponent(ref.conversationId ?? ref.conversationUuid)}`;
}

/** What the tool result carries for programs (codemode, the transcript). */
export interface AskDetails {
  state: TurnOutcome["state"];
  conversationId: string;
  answerId: string;
  executionId: string;
  projectId: ObjectId;
  /** `parked` and `running`: why, and how to go on. */
  reason?: string;
  resumeHint?: string;
}

function waitsFor(outcome: TurnOutcome): string {
  const pause = outcome.pause;
  if (pause?.kind === "approval") {
    const names = pause.interrupts.map((i) => safeLine(i.actionLabel ?? i.toolName ?? i.nodeName ?? "a step", 120));
    return `It waits for a person to decide: ${names.join(", ")}.`;
  }
  if (pause?.kind === "sign_in") {
    return `It waits for a sign-in: ${pause.requests.map((r) => safeLine(r.toolkitName ?? r.serverUrl ?? "an MCP server", 120)).join(", ")}.`;
  }
  return "It waits for a person or for a condition such as CI.";
}

/** The outcome as text for the model and the person, and as details for programs. */
export function describeOutcome(outcome: TurnOutcome, origin: string): { text: string; details: AskDetails } {
  const { ref } = outcome;
  const link = webLink(origin, ref);
  const resumeHint = `elitea_ask_resume conversationId=${ref.conversationUuid} answerId=${ref.messageId}`;
  const answer = safeText(outcome.text, MAX_ANSWER_CHARS);
  const lines: string[] = [];
  const reason = outcome.reason ? safeText(outcome.reason, 1_000) : undefined;
  const details: AskDetails = {
    state: outcome.state,
    conversationId: ref.conversationUuid,
    answerId: ref.messageId,
    executionId: ref.executionId,
    projectId: ref.projectId,
  };
  switch (outcome.state) {
    case "answered":
      lines.push(answer === "" ? "The agent finished without an answer text." : answer);
      if (outcome.incomplete) lines.push(`\nThis is not the whole answer. Read it with: ${resumeHint}`);
      if (outcome.outputLimit) lines.push(`\nThe answer stopped at the model's output limit. Continue it in the web app: ${link}`);
      break;
    case "failed":
      lines.push(`The run failed: ${safeText(outcome.failure?.message ?? "unknown reason", 2_000)}`);
      if (outcome.failure?.retryable) lines.push("The server says that a new try can work.");
      if (answer !== "") lines.push(`Answer up to the failure:\n${answer}`);
      break;
    case "stopped":
      lines.push("The run was stopped before it finished.");
      if (answer !== "") lines.push(`Answer up to the stop:\n${answer}`);
      break;
    case "parked":
      details.reason = reason ? `${waitsFor(outcome)} ${reason}` : waitsFor(outcome);
      details.resumeHint = resumeHint;
      lines.push(`The run is parked. It did not fail and nothing was approved without a person. ${details.reason}`);
      lines.push(`Answer it in the web app (${link}), or read on later with: ${resumeHint}`);
      if (answer !== "") lines.push(`Answer so far:\n${answer}`);
      break;
    case "running":
      details.reason = reason ?? "The wait ended.";
      details.resumeHint = resumeHint;
      lines.push(`${details.reason} The run continues on the server.`);
      lines.push(`Read its answer with: ${resumeHint}`);
      if (answer !== "") lines.push(`Answer so far:\n${answer}`);
      break;
  }
  lines.push(`\nconversation ${ref.conversationUuid} · answer ${ref.messageId} · execution ${ref.executionId}`);
  return { text: lines.join("\n"), details };
}

