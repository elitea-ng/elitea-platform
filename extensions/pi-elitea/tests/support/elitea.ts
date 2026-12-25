/**
 * A stand-in for Main that keeps the parts of the contract the extension
 * depends on, so that a request Main would refuse fails here too.
 *
 * Shapes and rules come from services/elitea-main/api/openapi/v2.yaml and from
 * the code that writes them; each place names its source. Earlier tests used
 * invented frames (`text_delta`, `turn_ended`) and passed against a client
 * that no deployment could answer.
 */
import { readFileSync } from "node:fs";
import type { ServerResponse } from "node:http";
import { join } from "node:path";
import { NIL_OBJECT_ID } from "../../../../libs/ts/elitea-client-core/src/ids.ts";
import { AGENT as AGENT_ID, CHAT, PROJECT as PROJECT_ID, USER } from "./ids.ts";
import { json, startStub, type StubRequest } from "./stub.ts";

const REPO = join(import.meta.dirname, "..", "..", "..", "..");
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

/** A frame a worker really wrote: testdata/client-frames, captured by both workers' unit tests. */
export function captured(worker: "rust" | "python", name: string): Record<string, unknown> {
  const all = JSON.parse(readFileSync(join(REPO, "testdata/client-frames", `${worker}.json`), "utf8")) as Record<string, Record<string, unknown>>;
  if (!all[name]) throw new Error(`no captured frame ${worker}/${name}`);
  return structuredClone(all[name]);
}

/** A whole stream captured from a running stack (apps/elitea-mobile .../__fixtures__/README.md). */
export function capturedStream(name: string): string {
  return readFileSync(join(REPO, "apps/elitea-mobile/src/features/chat/__fixtures__", name), "utf8");
}

let clock = 0;
/** The NodeEvent envelope: elitea-worker-rust/src/agents/events.rs `fn event`. */
export function node(type: string, content: string | null, metadata: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    type, stream_id: "conversation-1", message_id: ANSWER, question_id: null, content, thinking: null,
    response_metadata: metadata, references: [], sio_event: "chat_predict",
    created_at: new Date(1_790_000_000_000 + clock++).toISOString(), parent_message_id: null, agent_name: null, execution_generation: "generation-1",
  };
}

export const CONVERSATION = "0b6f2c1e-3c57-4e0f-9f0a-6a3f5f1d2c10";
export const ANSWER = "aa5ea578-4aae-55a8-a361-08dae0136a9e";
/** The agent's id (a GUID), and its row id in the conversation (a number): they differ on a server. */
export const AGENT = AGENT_ID;
export const PARTICIPANT = "00000000-0000-4000-8000-004000009001";
/** The id of the nth conversation the stand-in makes: the first is the example of the contract. */
export const chatId = (nth: number): string => (nth === 0 ? CHAT : `0192f5e2-7c3a-7b1e-8a9d-${String(nth).padStart(12, "0")}`);
export const PROJECT = PROJECT_ID;

export const chunk = (text: string) => node("agent_llm_chunk", text, { tool_run_id: "llm-1" });
/** events.rs `finish`: pipeline_finish, agent_response, full_message, in this order, each with the whole reply. */
export const finished = (reply: string) => [
  node("pipeline_finish", reply, { finish_reason: "finished", next_step: "END", thread_id: "thread-1", should_continue: false }),
  node("agent_response", reply, { finish_reason: "stop", thread_id: "thread-1" }),
  node("full_message", reply, { project_id: PROJECT, thread_id: "thread-1", output_limit_reached: false }),
];
/** application/output/runtime_failure.go: the body of `execution.failed`. */
export const failed = (code: string, message: string, retryable = false) => ({ sse: "execution.failed", code, safe_message: message, retryable });

export interface Run {
  frames: Array<Record<string, unknown>>;
  /** Break the connection after this many frames, once. */
  breakAfter?: number;
  /** Break every connection after one new frame (a proxy that limits a connection's time). */
  breakAlways?: boolean;
  /** The first cursor (a stream's ids are the ledger's, they do not start at 1). */
  firstId?: number;
}

export interface Row {
  uid?: string;
  content?: string;
  is_streaming?: boolean;
  task_id?: string;
  metadata?: Record<string, unknown>;
}

export interface FakeElitea {
  origin: string;
  requests: StubRequest[];
  runs: Map<string, Run>;
  /** The answer rows of the transcript, by answer id (`uid`). */
  rows: Map<string, Row>;
  /** Handles a request before the defaults; return true when it answered. */
  intercept?: (req: StubRequest, res: ServerResponse) => boolean | Promise<boolean>;
  sent: Array<Record<string, unknown>>;
  /** The stored conversations, by UUID. */
  conversations: Map<string, Record<string, unknown>>;
  /** Accepted continuations: the contract and the body. */
  continued: Array<{ contract: string; body: Record<string, unknown> }>;
  /** What a continued run streams. */
  next: Run;
  /** The interrupt ledger of the answer (ExecutionInterruptList.interrupts). */
  cards: Array<{ card: Record<string, unknown>; state: string; revision: number }>;
  decisions: Array<{ key: string; body: Record<string, unknown> }>;
  waits: Array<Record<string, unknown>>;
  /** Unread notifications. */
  unread: number;
  bodies(part: string): Array<Record<string, unknown>>;
  close(): Promise<void>;
}

export const TOKEN = "tok-contract";

export async function startElitea(first: Run = { frames: finished("ok") }): Promise<FakeElitea> {
  const broken = new Set<string>();
  const admissions = new Map<string, { body: string; executionId: string; messageId: string }>();
  let admitted = 0;
  let created = 0;
  const fake: Partial<FakeElitea> = { runs: new Map([["exec-1", first]]), rows: new Map(), conversations: new Map(), sent: [], continued: [], next: { frames: finished("done") }, cards: [], decisions: [], waits: [], unread: 0 };
  const self = fake as FakeElitea;

  const stub = await startStub(async (req, res) => {
    if (self.intercept && await self.intercept(req, res)) return;
    const url = new URL(req.url, "http://x");
    const path = url.pathname;
    if (path === "/.well-known/elitea-client") return json(res, 200, { native_auth: null, client_contract: "1.2" });
    if (req.headers.authorization !== `Bearer ${TOKEN}`) {
      // internal/api/middleware/auth.go: the nested refusal envelope.
      return json(res, 401, { error: { message: "missing authorization header", type: "authentication_error", code: "no_credential" } });
    }
    if (path === "/api/v2/social/author") return json(res, 200, { id: USER, name: "Example User", email: "e@example.test", avatar: "", description: "", personal_project_id: PROJECT });
    if (path === `/api/v2/projects/project/default/${NIL_OBJECT_ID}`) {
      return json(res, 200, [{ id: PROJECT, name: "Personal", owner_id: USER, plugins: [], keycloak_groups: {}, create_success: true, suspended: false, groups: [] }]);
    }
    if (req.method === "POST" && path === `/api/v2/elitea_core/conversations/prompt_lib/${PROJECT}`) {
      const body = JSON.parse(req.body) as { name: string; client_request_id: string; participants: Array<{ entity_name: string; entity_meta: Record<string, unknown> }> };
      if ([...body.name].length > 128 || !UUID.test(body.client_request_id)) return json(res, 400, { error: "bad conversation" });
      const same = [...self.conversations.values()].find((c) => (c.meta as Record<string, unknown>).client_request_id === body.client_request_id);
      if (same) return json(res, 201, same);
      // conversations/handler.go: 201 with the stored conversation; `id` is a string.
      const nth = created++;
      const conversation = {
        id: chatId(nth), uuid: nth === 0 ? CONVERSATION : CONVERSATION.replace(/^0b/, String(10 + nth)), project_id: PROJECT, name: body.name, is_private: true, message_count: 0, meta: { client_request_id: body.client_request_id }, created_by: "42",
        created_at: "2026-12-21T00:00:00Z", updated_at: "2026-12-21T00:00:00Z",
        participants: [
          { id: "00000000-0000-4000-8000-004000009000", entity_name: "user", entity_meta: { id: USER }, meta: { user_name: "Example User" } },
          ...body.participants.map((p) => ({ id: PARTICIPANT, ...p, meta: { name: "Release helper" } })),
        ],
      };
      self.conversations.set(conversation.uuid, conversation);
      return json(res, 201, conversation);
    }
    if (req.method === "GET" && path === `/api/v2/elitea_core/conversations/prompt_lib/${PROJECT}`) {
      // ConversationSummary: `id` is a GUID.
      const rows = [...self.conversations.values()].map((c) => ({
        id: c.id, uuid: c.uuid, name: c.name, created_at: c.created_at, updated_at: c.updated_at, duration: -1, message_groups_count: 2,
        is_pinned: false, is_archived: false, activity: { state: "needs_you", since: c.updated_at },
      }));
      return json(res, 200, { total: rows.length, rows });
    }
    const chat = /^\/api\/v2\/elitea_core\/(conversation|conversation_export)\/prompt_lib\/([0-9a-f-]{36})\/([^/]+)$/.exec(path);
    if (chat && req.method === "GET") {
      // The id or the UUID, in its own project only.
      const found = [...self.conversations.values()].find((c) => (c.uuid === chat[3] || c.id === chat[3]) && chat[2] === c.project_id);
      if (!found) return json(res, 404, { error: "conversation not found" });
      if (chat[1] === "conversation") return json(res, 200, found);
      if (url.searchParams.get("format") === "json") return json(res, 200, { id: found.id, messages: [] });
      return void res.writeHead(200, { "content-type": "text/markdown", "content-disposition": "attachment" }).end(`# ${String(found.name)}\n`);
    }
    const messages = /^\/api\/v2\/elitea_core\/messages\/prompt_lib\/([0-9a-f-]{36})\/([^/]+)$/.exec(path);
    if (messages && req.method === "POST") {
      const body = JSON.parse(req.body) as Record<string, unknown>;
      self.sent.push(body);
      const invalid = body.project_id !== messages[1] || body.conversation_uuid !== messages[2] || !UUID.test(String(body.question_id)) ||
        url.searchParams.get("execution_contract") !== "agent.execute.application.v1";
      if (invalid) return json(res, 400, { error: "invalid_request" });
      // The participant's row id, never the agent id (ChatSendRequest.participant_id).
      if (!self.conversations.has(String(body.conversation_uuid))) return json(res, 404, { error: "conversation not found" });
      if (body.participant_id !== PARTICIPANT) return json(res, 422, { error: "unsupported_agent_execution", message: "This agent execution is not supported." });
      const prior = admissions.get(String(body.question_id));
      if (prior && prior.body !== req.body) return json(res, 409, { error: "Agent execution request conflicts with an existing turn" });
      const admission = prior ?? { body: req.body, executionId: `exec-${++admitted}`, messageId: admitted === 1 ? ANSWER : ANSWER.replace(/^aa/, String(10 + admitted)) };
      admissions.set(String(body.question_id), admission);
      if (!self.rows.has(admission.messageId)) self.rows.set(admission.messageId, { is_streaming: true, task_id: admission.executionId });
      return json(res, 200, started(admission.executionId, admission.messageId, !prior));
    }
    if (messages && req.method === "GET") {
      const items = [...self.rows].map(([uid, row], i) => ({ id: String(1000 + i), uid, conversation_id: "311", role: "assistant", content: "", created_at: "2026-12-21T00:00:00Z", metadata: {}, ...row })).reverse();
      const offset = Number(url.searchParams.get("offset") ?? 0);
      return json(res, 200, { items: items.slice(offset, offset + Number(url.searchParams.get("limit") ?? 10)), total: items.length, page: 1, page_size: 50, total_pages: 1 });
    }
    const resume = /^\/api\/v2\/elitea_core\/continue_predict\/prompt_lib\/([0-9a-f-]{36})\/([^/]+)$/.exec(path);
    if (resume && req.method === "POST") {
      const body = JSON.parse(req.body) as Record<string, unknown>;
      const contract = url.searchParams.get("execution_contract") ?? "";
      if (body.project_id !== resume[1] || body.conversation_uuid !== resume[2] || !body.message_id || !validContinuation(contract, body)) {
        return json(res, 422, { error: "unsupported_agent_execution", message: "This agent execution is not supported." });
      }
      const row = self.rows.get(String(body.message_id));
      const pending = row?.metadata ?? {};
      const waits = contract === "agent.continue.hitl.v1" ? pending.hitl_interrupt ?? pending.hitl_interrupts
        : contract === "agent.continue.authorization.v1" ? pending.authorization_requests : pending.output_limit_reached;
      if (!row || row.is_streaming || !waits) return json(res, 409, { error: "agent_hitl_already_resolved", message: "This request was already answered.", retryable: false });
      self.continued.push({ contract, body });
      const executionId = `exec-continued-${self.continued.length}`;
      self.runs.set(executionId, self.next);
      self.rows.set(String(body.message_id), { is_streaming: true, task_id: executionId });
      return json(res, 200, started(executionId, String(body.message_id), true));
    }
    const task = /^\/api\/v2\/elitea_core\/task\/prompt_lib\/([0-9a-f-]{36})\/([^/]+)(?:\/(.*))?$/.exec(path);
    if (task && task[3] === undefined && req.method === "DELETE") {
      const row = self.rows.get(task[2]);
      if (!row?.is_streaming) return json(res, 409, { error: "not running" });
      const run = self.runs.get(row.task_id ?? "");
      self.rows.set(task[2], { content: "part", metadata: { is_error: true } });
      if (run) run.frames = [...run.frames, failed("CANCELLED", "The run was stopped.")];
      return void res.writeHead(204).end();
    }
    if (path === `/api/v2/notifications/notifications/prompt_lib/${PROJECT}` && url.searchParams.get("only_new") === "true" && url.searchParams.get("only_total") === "true") {
      return json(res, 200, { total: self.unread });
    }
    if (task?.[3] === "interrupts") {
      return json(res, 200, { schema: "elitea.pipeline.fanout-interrupt-list.v1", response_message_id: task[2], decision_revision: self.decisions.length, interrupts: self.cards });
    }
    if (task?.[3] === "external-waits") return json(res, 200, { waits: self.waits });
    const decide = /^interrupts\/([0-9a-f]{64})\/decision$/.exec(task?.[3] ?? "");
    if (decide && req.method === "POST") {
      const body = JSON.parse(req.body) as Record<string, unknown>;
      const card = self.cards.find((c) => c.card.interrupt_key === decide[1]);
      // interrupts.go writeInterruptError.
      const refuse = (status: number, error: string, message: string) => json(res, status, { error, message, retryable: false });
      if (!card) return refuse(404, "agent_interrupt_not_found", "This interrupt does not exist.");
      const replay = self.decisions.find((d) => d.key === decide[1]);
      if (replay && JSON.stringify(replay.body) !== JSON.stringify(body)) return refuse(409, "agent_interrupt_already_resolved", "This request was already answered.");
      if (card.card.kind === "external_condition") return refuse(409, "interrupt_action_not_allowed", "This card continues by itself when its condition is met; it cannot be answered.");
      const valued = ["edit", "block_with_comment", "answer"].includes(String(body.action));
      const valid = /^[0-9a-f]{64}$/.test(String(body.request_id)) && (body.expected_revision === card.revision || replay) && typeof body.value === "string" &&
        (body.value !== "") === valued && (card.card.available_actions as string[]).includes(String(body.action)) && Object.keys(body).length === 4;
      if (!valid) return refuse(400, "agent_interrupt_invalid_decision", "This decision is not valid for the interrupt.");
      if (!replay) {
        self.decisions.push({ key: decide[1], body });
        card.state = "DECIDED";
        card.revision++;
        if (self.cards.every((c) => c.state === "DECIDED")) {
          // Main wakes the parked run itself.
          self.runs.set("exec-woken", self.next);
          self.rows.set(task?.[2] ?? "", { is_streaming: true, task_id: "exec-woken" });
        }
      }
      return json(res, 200, { schema: "elitea.pipeline.fanout-interrupt-decision-result.v1", interrupt_key: decide[1], state: "DECIDED", revision: card.revision, request_id: body.request_id, replay: replay !== undefined });
    }
    const events = /^\/api\/v2\/executions\/([0-9a-f-]{36})\/([^/]+)\/events$/.exec(path);
    if (events) {
      const run = self.runs.get(events[2]);
      if (!run) return void res.writeHead(403, { "content-type": "text/plain" }).end("forbidden");
      const after = Number(req.headers["last-event-id"] ?? 0);
      // executions/events.go: id, event, one-line data; `: connected` first; the server never closes the stream.
      res.writeHead(200, { "content-type": "text/event-stream" });
      res.write(": connected\n\n");
      for (const [i, frame] of run.frames.entries()) {
        const id = (run.firstId ?? 101) + i;
        if (run.breakAfter === i && !broken.has(events[2])) {
          broken.add(events[2]);
          setTimeout(() => res.destroy(), 20);
          return;
        }
        if (id <= after) continue;
        const { sse, ...data } = frame as { sse?: string };
        keepPause(self, events[2], data);
        res.write(`id: ${id}\nevent: ${sse ?? "execution.node_event"}\ndata: ${JSON.stringify(data)}\n\n`);
        if (run.breakAlways && !sse) return void setTimeout(() => res.destroy(), 5);
      }
      return;
    }
    res.writeHead(404).end();
  });
  self.origin = stub.origin;
  self.requests = stub.requests;
  self.close = stub.close;
  self.bodies = (part) => stub.requests.filter((r) => r.method === "POST" && r.url.includes(part)).map((r) => JSON.parse(r.body) as Record<string, unknown>);
  return self;
}

/** route.go `Continue`: what each contract accepts. */
function validContinuation(contract: string, body: Record<string, unknown>): boolean {
  const has = (key: string) => body[key] !== undefined && body[key] !== "";
  const decisions = body.hitl_decisions as Array<Record<string, unknown>> | undefined;
  const keys = (allowed: string[]) => (decisions ?? []).every((d) => Object.keys(d).every((k) => allowed.includes(k)) && typeof d.interrupt_id === "string");
  const isObject = (v: unknown) => v !== null && typeof v === "object" && !Array.isArray(v);
  switch (contract) {
    case "agent.continue.hitl.v1": {
      const valueFits = (action: unknown, value: unknown) =>
        action === "answer" ? typeof value === "string" || isObject(value) : ["edit", "block_with_comment"].includes(String(action)) ? typeof value === "string" && value !== "" : value === undefined;
      if (body.hitl_resume !== true || has("authorization_request_id") || has("authorization_action")) return false;
      return decisions?.length
        ? !has("hitl_action") && !has("hitl_value") && decisions.length <= 16 && keys(["interrupt_id", "tool_call_id", "action", "value"]) && decisions.every((d) => valueFits(d.action, d.value))
        : ["approve", "reject", "edit", "block_with_comment", "answer"].includes(String(body.hitl_action)) && valueFits(body.hitl_action, body.hitl_value);
    }
    case "agent.continue.authorization.v1":
      if (has("hitl_action") || !isObject(body.mcp_tokens) || !Array.isArray(body.ignored_mcp_servers) || !Array.isArray(body.user_declined_mcp_servers)) return false;
      return decisions?.length
        ? body.hitl_resume === true && !has("authorization_request_id") && !has("authorization_action") && keys(["interrupt_id", "tool_call_id", "guardrail_type", "action"])
        : body.hitl_resume === false && has("authorization_request_id") && ["authorize", "skip"].includes(String(body.authorization_action));
    case "agent.continue.output-limit.v1":
      return Object.keys(body).every((k) => ["project_id", "conversation_uuid", "message_id"].includes(k));
    default:
      return false;
  }
}

/** A pause frame ends its execution: the answer's row then holds the pause (domain/responsepause/responsepause.go). */
function keepPause(self: FakeElitea, executionId: string, frame: Record<string, unknown>): void {
  if (frame.type !== "agent_hitl_interrupt" && frame.type !== "mcp_authorization_required") return;
  const metadata = frame.response_metadata as Record<string, unknown>;
  if (metadata.pause_progress === true || (metadata.metadata as Record<string, unknown> | undefined)?.child_thread_id) return;
  for (const [uid, row] of self.rows) if (row.task_id === executionId) self.rows.set(uid, { metadata });
}

/** agentexecution/route.go: one answer shape for send, regenerate and continue. */
export function started(executionId: string, messageId: string, created: boolean) {
  return {
    task_id: executionId, execution_id: executionId, command_id: `cmd-${executionId}`, response_message_id: messageId,
    events_url: `/api/v2/executions/${PROJECT}/${executionId}/events`, created,
  };
}
