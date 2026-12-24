/**
 * The state of one answer, read from the conversation's transcript.
 *
 * This is the contract's "robust settle check": after a stream closed or broke
 * the message list is the truth. An answer is settled when its row does not
 * stream and `metadata.is_error` is present.
 */
import type { ApiClient } from "./api.ts";
import { asRecord, parsePause, type Pause } from "./pause.ts";
import { plainId } from "./safe-text.ts";
import type { ObjectId } from "./ids.ts";

/** One running (or finished) answer of a conversation. */
export interface TurnRef {
  projectId: ObjectId;
  conversationUuid: string;
  /** The conversation's id, when the server gave one apart from the uuid (web links). */
  conversationId?: string;
  /** What the person knows the asked agent by. */
  agent?: string;
  /** What was asked, or the conversation's name: it tells the person which run a dialog is about. */
  about?: string;
  /** The answer's id: `response_message_id`, the row's `uid` in the transcript. */
  messageId: string;
  /** The execution that writes the answer now; a continued run gets a new one. */
  executionId: string;
}

export type AnswerState =
  | { state: "running"; executionId: string | null }
  | { state: "answered"; text: string; outputLimit: boolean }
  | { state: "failed"; text: string }
  | { state: "paused"; pause: Pause; text: string }
  /** The row is not there: a run stopped before any output is removed with its question. */
  | { state: "missing" };

const PAGE = 50;
const MAX_PAGES = 4;

export function answerStateOf(row: Record<string, unknown>): AnswerState {
  const metadata = asRecord(row.metadata) ?? {};
  const text = typeof row.content === "string" ? row.content : "";
  if (row.is_streaming === true) return { state: "running", executionId: plainId(row.task_id) };
  const pause = parsePause(metadata);
  if (pause) return { state: "paused", pause, text };
  if (typeof metadata.is_error !== "boolean") return { state: "running", executionId: null };
  if (metadata.is_error) return { state: "failed", text };
  return { state: "answered", text, outputLimit: metadata.output_limit_reached === true };
}

/** Read the state of `ref`'s answer. The list is newest first. */
export async function readAnswer(
  client: ApiClient,
  ref: Pick<TurnRef, "projectId" | "conversationUuid" | "messageId">,
  signal?: AbortSignal,
): Promise<AnswerState> {
  for (let page = 0; page < MAX_PAGES; page++) {
    const listing = await client.get<{ items?: unknown }>(
      `/elitea_core/messages/prompt_lib/${ref.projectId}/${encodeURIComponent(ref.conversationUuid)}`,
      { params: { limit: PAGE, offset: page * PAGE }, signal },
    );
    const items = Array.isArray(listing?.items) ? listing.items : [];
    for (const item of items) {
      const row = asRecord(item);
      if (row && row.uid === ref.messageId) return answerStateOf(row);
    }
    if (items.length < PAGE) break;
  }
  return { state: "missing" };
}
