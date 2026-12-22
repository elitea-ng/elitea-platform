/**
 * What the frames of one agent turn mean: the answer text, and how the turn
 * ended. Pure; no network, no Pi.
 *
 * The rules are the client contract's (services/elitea-main/API_CONTRACT.md,
 * "Execution event stream" and "Agent progress frames"). The server never
 * closes the stream, so a client that does not know the terminal frames waits
 * until its own timeout.
 */
import { parsePause, isFanoutChild, asRecord, asString, type Pause } from "./pause.ts";

export type TurnEnd =
  /** The agent answered. */
  | "answered"
  /** The run failed; `failure` says why. */
  | "failed"
  /** A person stopped the run. */
  | "stopped"
  /** The run waits for a person or a condition; `pause` says for what. */
  | "paused";

export interface TurnFailure {
  code?: string;
  message: string;
  retryable: boolean;
}

export interface TurnFold {
  /** The answer so far (the final reply replaces the streamed text). */
  text: string;
  end: TurnEnd | null;
  failure?: TurnFailure;
  pause?: Pause;
  /** The answer stopped at the model's output limit; the run can continue it. */
  outputLimit: boolean;
  /** Frames were pruned: `text` is not the whole answer, read the transcript. */
  incomplete: boolean;
  /**
   * `pipeline_finish` arrived. The Rust worker sends the whole reply in the
   * `agent_response` that follows, so the reader waits a moment for it.
   */
  finishing: boolean;
}

export function newFold(): TurnFold {
  return { text: "", end: null, outputLimit: false, incomplete: false, finishing: false };
}

const TEXT_DELTAS = new Set(["agent_llm_chunk", "chunk", "AIMessageChunk"]);

/** A frame of a sub-agent: its text is not the asked agent's answer. */
function isChildFrame(metadata: Record<string, unknown>): boolean {
  const owners = [metadata, asRecord(metadata.metadata), asRecord(asRecord(metadata.tool_meta)?.metadata)];
  return owners.some((owner) =>
    owner !== null &&
    (asString(owner.parent_agent_name) !== null || (Array.isArray(owner.parent_agent_path) && owner.parent_agent_path.length > 0)));
}

/** Fold one SSE event into the turn. Unknown events and frame types are ignored. */
export function foldEvent(fold: TurnFold, event: string, data: string, maxChars: number): void {
  if (event !== "execution.node_event" && event !== "execution.failed" && event !== "execution.replay_reset") return;
  if (event === "execution.replay_reset") {
    fold.incomplete = true;
    return;
  }
  let frame: Record<string, unknown> | null;
  try {
    frame = asRecord(JSON.parse(data));
  } catch {
    frame = null;
  }
  if (event === "execution.failed") {
    const code = asString(frame?.code) ?? undefined;
    fold.end = code === "CANCELLED" ? "stopped" : "failed";
    fold.failure = {
      code,
      message: asString(frame?.safe_message) ?? code ?? "The run failed.",
      retryable: frame?.retryable === true,
    };
    return;
  }
  if (!frame) return;
  foldNode(fold, frame, maxChars);
}

function foldNode(fold: TurnFold, frame: Record<string, unknown>, maxChars: number): void {
  const type = asString(frame.type);
  const metadata = asRecord(frame.response_metadata) ?? {};
  const content = typeof frame.content === "string" ? frame.content : "";
  const setText = (text: string) => {
    fold.text = text.slice(0, maxChars);
    // The rest is in the transcript only.
    if (text.length > maxChars) fold.incomplete = true;
  };
  if (type === null) return;

  if (type === "agent_start") {
    // A worker that recovered from a checkpoint replays the answer from the start.
    if (metadata.should_continue === false) setText("");
    return;
  }
  if (TEXT_DELTAS.has(type)) {
    if (!isChildFrame(metadata)) setText(fold.text + content);
    return;
  }
  switch (type) {
    case "agent_result_chunk": {
      // A reply too large for one frame: its fragments replace the streamed text.
      if (isChildFrame(metadata)) return;
      const offset = asRecord(metadata.result_chunk_v1)?.offset_bytes;
      setText(offset === 0 ? content : fold.text + content);
      return;
    }
    case "agent_response": {
      if (isChildFrame(metadata)) return;
      if (asString(metadata.finish_reason) !== null) {
        if (content !== "") setText(content);
        if (metadata.finish_reason === "length") fold.outputLimit = true;
        fold.end = "answered";
      } else if (content !== "" && !fold.text.endsWith(content)) {
        setText(fold.text === "" ? content : `${fold.text}\n\n${content}`);
      }
      return;
    }
    case "pipeline_finish":
      if (fold.text === "" && content !== "") setText(content);
      fold.finishing = true;
      return;
    case "full_message":
      if (fold.finishing) fold.end = "answered";
      return;
    case "error":
    case "llm_error":
    case "agent_exception":
      fold.end = "failed";
      fold.failure = { message: content.trim() || "The agent run failed.", retryable: false };
      return;
    case "agent_requires_confirmation":
      fold.outputLimit = true;
      return;
    case "agent_hitl_interrupt":
      if (metadata.pause_progress === true || isFanoutChild(metadata)) return;
      fold.end = "paused";
      fold.pause = parsePause(metadata) ?? { kind: "unknown" };
      return;
    case "mcp_authorization_required":
      if (!Array.isArray(metadata.authorization_requests)) return;
      fold.end = "paused";
      fold.pause = parsePause(metadata) ?? { kind: "unknown" };
      return;
    default:
      return;
  }
}
