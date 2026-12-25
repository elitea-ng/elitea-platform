/**
 * Conversation continuity: which conversation the next question to an agent
 * goes to, and `/elitea-chats` to list, resume, show and export conversations.
 *
 * The choice is kept as an entry of the Pi session, so /resume, /fork and
 * /tree keep the conversation that belongs to that branch. An entry is used
 * only on the deployment and in the project it was made in: a conversation id
 * means nothing in another project.
 */
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import type { ExtensionAPI, ExtensionCommandContext, ExtensionContext } from "@earendil-works/pi-coding-agent";
import { ApiError, errorText, type ApiClient } from "./core/api.ts";
import { agentParticipant, createConversation, newQuestionId, sendQuestion, webLink, type ConversationRef } from "./core/ask.ts";
import { canAsk } from "./decide.ts";
import { asRecord, asString } from "./core/pause.ts";
import { plainId, safeLine, safeText } from "./core/safe-text.ts";
import type { EliteaSession } from "./tools.ts";
import type { TurnRef } from "./core/transcript.ts";
import type { Deps } from "./core/turn.ts";
import { parseObjectId, type ObjectId } from "./core/ids.ts";

const ENTRY = "elitea-conversation";
const LIST_LIMIT = 50;
const SHOWN_MESSAGES = 10;
const COMPLETION_TTL_MS = 30_000;

interface Remembered {
  origin: string;
  projectId: ObjectId;
  agentId: ObjectId;
  /** Null: the person asked for a new conversation. */
  conversation: ConversationRef | null;
}

export function remember(pi: ExtensionAPI, entry: Remembered): void {
  pi.appendEntry(ENTRY, entry);
}

/** The conversation of `agentId` on this branch of the session, for this deployment and project only. */
export function recall(ctx: ExtensionContext, origin: string, projectId: ObjectId, agentId: ObjectId): ConversationRef | null {
  const branch = ctx.sessionManager?.getBranch() ?? [];
  for (const entry of [...branch].reverse()) {
    if (entry.type !== "custom" || entry.customType !== ENTRY) continue;
    const data = asRecord(entry.data);
    if (data?.origin !== origin || data.projectId !== projectId || data.agentId !== agentId) continue;
    const conversation = asRecord(data.conversation);
    const participantId = parseObjectId(conversation?.participantId);
    if (typeof conversation?.uuid !== "string" || participantId === null) return null;
    return {
      uuid: conversation.uuid,
      participantId,
      agent: asString(conversation.agent) ?? `agent #${agentId}`,
      ...(typeof conversation.id === "string" ? { id: conversation.id } : {}),
    };
  }
  return null;
}

interface AgentRow {
  agentId: ObjectId;
  conversation: ConversationRef;
}

export interface Conversation {
  uuid: string;
  id: string;
  name: string;
  agents: AgentRow[];
}

/** One conversation of `projectId`, with its agents. The server refuses one of another project. */
export async function readConversation(client: ApiClient, projectId: ObjectId, id: string, signal?: AbortSignal): Promise<Conversation> {
  const detail = await client.get<Record<string, unknown>>(`/elitea_core/conversation/prompt_lib/${projectId}/${encodeURIComponent(id)}`, { signal });
  const uuid = plainId(detail?.uuid);
  if (uuid === null || parseObjectId(detail.project_id) !== projectId) {
    throw new ApiError("not-found", `Conversation ${safeLine(id, 60)} is not in this project`);
  }
  // The id is for people and web links; a server that sends something else gets the uuid.
  const chatId = plainId(detail.id) ?? uuid;
  const agents: AgentRow[] = [];
  for (const raw of Array.isArray(detail.participants) ? detail.participants : []) {
    const row = asRecord(raw);
    const agentId = parseObjectId(asRecord(row?.entity_meta)?.id);
    if (row?.entity_name !== "application" || agentId === null) continue;
    const participant = agentParticipant([row], agentId);
    if (participant) agents.push({ agentId, conversation: { uuid, id: chatId, participantId: participant.id, agent: participant.agent } });
  }
  return { uuid, id: chatId, name: safeLine(detail.name, 120) || "(no name)", agents };
}

/** The explicit conversation of a follow-up question; the agent must take part in it. */
export async function conversationWith(client: ApiClient, projectId: ObjectId, id: string, agentId: ObjectId, signal?: AbortSignal): Promise<ConversationRef> {
  const found = (await readConversation(client, projectId, id, signal)).agents.find((a) => a.agentId === agentId);
  if (!found) throw new ApiError("bad-input", `Agent #${agentId} does not take part in conversation ${safeLine(id, 60)}`);
  return found.conversation;
}

/** The remembered conversation cannot take a question now; a new one can (route.go writeStartRequestError). */
function needsNewConversation(error: unknown): boolean {
  if (!(error instanceof ApiError)) return false;
  return error.kind === "not-found" || error.kind === "permission" ||
    ["agent_regeneration_pending", "cloud_turn_running", "local_work_thread"].includes(error.code ?? "");
}

export interface Question {
  agentId: ObjectId;
  question: string;
  /** A conversation id, "new", or undefined: go on with this session's conversation with the agent. */
  conversationId?: string;
  signal?: AbortSignal;
}

/** Send a question to the right conversation and remember it for the next one. */
export async function startQuestion(pi: ExtensionAPI, ctx: ExtensionContext, deps: Deps, projectId: ObjectId, input: Question): Promise<{ ref: TurnRef; continued: boolean }> {
  const { agentId, question, signal } = input;
  const place = { origin: deps.origin, projectId, agentId };
  const explicit = input.conversationId !== undefined && input.conversationId !== "new"
    ? await conversationWith(deps.client, projectId, input.conversationId, agentId, signal)
    : null;
  const known = explicit ?? (input.conversationId === undefined ? recall(ctx, deps.origin, projectId, agentId) : null);
  if (known) {
    try {
      const ref = await sendQuestion(deps.client, { conversation: known, projectId, question, questionId: newQuestionId(), signal });
      if (explicit) remember(pi, { ...place, conversation: known });
      return { ref, continued: true };
    } catch (error) {
      // A conversation that the caller named is never replaced silently.
      if (explicit || !needsNewConversation(error)) throw error;
    }
  }
  const questionId = newQuestionId();
  const conversation = await createConversation(deps.client, { agentId, projectId, question, questionId, signal });
  const ref = await sendQuestion(deps.client, { conversation, projectId, question, questionId, signal });
  remember(pi, { ...place, conversation });
  return { ref, continued: false };
}

interface ChatRow {
  id: string;
  name: string;
  line: string;
}

async function listChats(client: ApiClient, projectId: ObjectId, signal?: AbortSignal): Promise<ChatRow[]> {
  const listing = await client.get<Record<string, unknown>>(`/elitea_core/conversations/prompt_lib/${projectId}`, {
    params: { mine: true, limit: LIST_LIMIT }, signal,
  });
  return (Array.isArray(listing?.rows) ? listing.rows : []).map(asRecord)
    .flatMap((row) => {
      const id = row === null ? null : parseObjectId(row.id);
      if (row === null || id === null) return [];
      const name = safeLine(row.name, 80) || "(no name)";
      const state = asRecord(row.activity)?.state;
      const mark = state === "running" ? " · running" : state === "needs_you" ? " · needs you" : "";
      const when = safeLine(row.last_activity_at ?? row.updated_at, 40).slice(0, 16).replace("T", " ");
      return [{ id, name, line: `#${id} ${name} · ${when}${mark}` }];
    });
}

const VERBS = ["list", "resume", "show", "export", "new"];
const USAGE = "Usage: /elitea-chats [list | resume <id> [agent-id] | show <id> | export <id> [md|json] | new <agent-id>]";

export function registerChats(pi: ExtensionAPI, session: EliteaSession): void {
  /** For the completions, which get no context: the context of the session that is open. */
  let current: ExtensionContext | null = null;
  let cache: { at: number; rows: ChatRow[] } | null = null;
  pi.on("session_start", (_event, ctx) => { current = ctx; cache = null; });
  pi.on("session_shutdown", () => { current = null; });
  session.onProjectSwitch(() => { cache = null; });

  const place = async (ctx: ExtensionContext) => {
    const deps = await session.deps(ctx);
    return { deps, project: await session.project(ctx, ctx.signal) };
  };
  const list = async (ctx: ExtensionContext) => {
    const { deps, project } = await place(ctx);
    const rows = await listChats(deps.client, project.id, ctx.signal);
    cache = { at: Date.now(), rows };
    return { deps, project, rows };
  };

  const resume = async (ctx: ExtensionCommandContext, id: string, agentId?: ObjectId) => {
    const { deps, project } = await place(ctx);
    const chat = await readConversation(deps.client, project.id, id, ctx.signal);
    const agents = agentId === undefined ? chat.agents : chat.agents.filter((a) => a.agentId === agentId);
    if (agents.length !== 1) {
      ctx.ui.notify(agents.length === 0
        ? "No agent takes part in this conversation, so Pi cannot continue it."
        : `Several agents take part. Name one: ${agents.map((a) => `/elitea-chats resume ${chat.id} ${a.agentId}  ${a.conversation.agent}`).join("\n")}`, "warning");
      return;
    }
    const [agent] = agents;
    remember(pi, { origin: deps.origin, projectId: project.id, agentId: agent.agentId, conversation: agent.conversation });
    ctx.ui.notify(`The next question to ${agent.conversation.agent} continues "${chat.name}". Ask with /elitea-ask ${agent.agentId} <question>.`, "info");
  };

  const show = async (ctx: ExtensionCommandContext, id: string) => {
    const { deps, project } = await place(ctx);
    const chat = await readConversation(deps.client, project.id, id, ctx.signal);
    const listing = await deps.client.get<Record<string, unknown>>(`/elitea_core/messages/prompt_lib/${project.id}/${encodeURIComponent(chat.uuid)}`, {
      params: { limit: SHOWN_MESSAGES }, signal: ctx.signal,
    });
    const messages = (Array.isArray(listing?.items) ? listing.items : []).map(asRecord).filter((m): m is Record<string, unknown> => m !== null).reverse();
    const text = messages.map((m) => `[${safeLine(m.role, 40)}] ${safeText(m.content, 1_500)}`).join("\n\n");
    const total = typeof listing?.total === "number" ? listing.total : messages.length;
    ctx.ui.notify(`${chat.name}\n${webLink(deps.origin, { projectId: project.id, conversationUuid: chat.uuid, conversationId: chat.id })}\n` +
      `${total > messages.length ? `The last ${messages.length} of ${total} messages:\n` : ""}\n${text || "(no messages)"}`, "info");
  };

  const exportChat = async (ctx: ExtensionCommandContext, id: string, format: string) => {
    const { deps, project } = await place(ctx);
    const chat = await readConversation(deps.client, project.id, id, ctx.signal);
    const document = await deps.client.get<string>(`/elitea_core/conversation_export/prompt_lib/${project.id}/${encodeURIComponent(chat.uuid)}`, {
      params: { format }, signal: ctx.signal, timeoutMs: 60_000, text: true,
    });
    // The name comes from the server's ids only, never from the conversation's title.
    const file = join(ctx.cwd, `elitea-chat-${project.id}-${parseObjectId(chat.id) !== null ? chat.id : "export"}-${new Date().toISOString().replace(/[:.]/g, "-")}.${format}`);
    // "wx": an existing file is never overwritten. The transcript is private to the person.
    await writeFile(file, document, { encoding: "utf8", flag: "wx", mode: 0o600 });
    ctx.ui.notify(`Exported "${chat.name}" to ${file}`, "info");
  };

  pi.registerCommand("elitea-chats", {
    description: "List, resume, show or export your Elitea conversations: /elitea-chats [resume|show|export <id>]",
    getArgumentCompletions: async (prefix) => {
      const [verb, ...rest] = prefix.trimStart().split(/\s+/);
      if (rest.length === 0) {
        const verbs = VERBS.filter((v) => v.startsWith(verb));
        return verbs.length > 0 ? verbs.map((v) => ({ value: v === "list" ? v : `${v} `, label: v })) : null;
      }
      if (rest.length > 1 || !["resume", "show", "export"].includes(verb) || !current) return null;
      try {
        if (!cache || Date.now() - cache.at > COMPLETION_TTL_MS) await list(current);
      } catch {
        return null; // no completions while signed out or offline
      }
      const rows = (cache?.rows ?? []).filter((row) => row.id.startsWith(rest[0]) || row.name.toLowerCase().includes(rest[0].toLowerCase()));
      return rows.length > 0 ? rows.map((row) => ({ value: `${verb} ${row.id}`, label: row.line })) : null;
    },
    handler: async (args, ctx) => {
      const [verb = "", id = "", extra = ""] = args.trim().split(/\s+/);
      try {
        if (verb === "" || verb === "list") {
          const { project, rows } = await list(ctx);
          if (rows.length === 0) return ctx.ui.notify(`You have no conversations in ${project.name}.`, "info");
          if (verb === "list" || !canAsk(ctx)) return ctx.ui.notify(`Conversations in ${project.name}:\n${rows.map((r) => r.line).join("\n")}\n\n${USAGE}`, "info");
          const line = await ctx.ui.select(`Conversations in ${project.name}`, rows.map((r) => r.line));
          const picked = rows.find((r) => r.line === line);
          if (!picked) return;
          const action = await ctx.ui.select(picked.line, ["Resume", "Show", "Export as Markdown", "Export as JSON"]);
          if (action === "Resume") return await resume(ctx, picked.id);
          if (action === "Show") return await show(ctx, picked.id);
          if (action) return await exportChat(ctx, picked.id, action.endsWith("JSON") ? "json" : "md");
          return;
        }
        const newAgent = verb === "new" ? parseObjectId(id) : null;
        const resumeAgent = extra === "" ? undefined : parseObjectId(extra);
        if (newAgent !== null) {
          const { deps, project } = await place(ctx);
          remember(pi, { origin: deps.origin, projectId: project.id, agentId: newAgent, conversation: null });
          return ctx.ui.notify(`The next question to agent #${id} starts a new conversation.`, "info");
        }
        if (verb === "resume" && id && (extra === "" || resumeAgent !== null)) return await resume(ctx, id, resumeAgent ?? undefined);
        if (verb === "show" && id) return await show(ctx, id);
        if (verb === "export" && id && ["", "md", "json"].includes(extra)) return await exportChat(ctx, id, extra || "md");
        ctx.ui.notify(USAGE, "warning");
      } catch (error) {
        ctx.ui.notify(errorText(error), "warning");
      }
    },
  });
}
