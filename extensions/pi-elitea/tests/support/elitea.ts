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
/** The agent's id, and its row id in the conversation: they are different numbers on a server. */
export const AGENT = 5;
export const PARTICIPANT = 9001;
export const PROJECT = 7;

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
  bodies(part: string): Array<Record<string, unknown>>;
  close(): Promise<void>;
}

export const TOKEN = "tok-contract";

export async function startElitea(first: Run = { frames: finished("ok") }): Promise<FakeElitea> {
  const broken = new Set<string>();
  const admissions = new Map<string, { body: string; executionId: string; messageId: string }>();
  let admitted = 0;
  const fake: Partial<FakeElitea> = { runs: new Map([["exec-1", first]]), rows: new Map(), sent: [] };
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
    if (path === "/api/v2/social/author") return json(res, 200, { id: "42", name: "Example User", email: "e@example.test", avatar: "", description: "", personal_project_id: String(PROJECT) });
    if (path === "/api/v2/projects/project/default/1") {
      return json(res, 200, [{ id: PROJECT, name: "Personal", owner_id: 42, plugins: [], keycloak_groups: {}, create_success: true, suspended: false, groups: [] }]);
    }
    if (req.method === "POST" && path === `/api/v2/elitea_core/conversations/prompt_lib/${PROJECT}`) {
      const body = JSON.parse(req.body) as { name: string; client_request_id: string; participants: Array<{ entity_name: string; entity_meta: Record<string, unknown> }> };
      if ([...body.name].length > 128 || !UUID.test(body.client_request_id)) return json(res, 400, { error: "bad conversation" });
      // conversations/handler.go: 201 with the stored conversation; `id` is a string.
      return json(res, 201, {
        id: "311", uuid: CONVERSATION, project_id: String(PROJECT), name: body.name, is_private: true, message_count: 0, created_by: "42",
        created_at: "2026-12-21T00:00:00Z", updated_at: "2026-12-21T00:00:00Z",
        participants: [
          { id: 9000, entity_name: "user", entity_meta: { id: 42 }, meta: { user_name: "Example User" } },
          ...body.participants.map((p) => ({ id: PARTICIPANT, ...p, meta: { name: "Release helper" } })),
        ],
      });
    }
    const messages = /^\/api\/v2\/elitea_core\/messages\/prompt_lib\/(\d+)\/([^/]+)$/.exec(path);
    if (messages && req.method === "POST") {
      const body = JSON.parse(req.body) as Record<string, unknown>;
      self.sent.push(body);
      const invalid = body.project_id !== Number(messages[1]) || body.conversation_uuid !== messages[2] || !UUID.test(String(body.question_id)) ||
        url.searchParams.get("execution_contract") !== "agent.execute.application.v1";
      if (invalid) return json(res, 400, { error: "invalid_request" });
      // The participant's row id, never the agent id (ChatSendRequest.participant_id).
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
    const events = /^\/api\/v2\/executions\/(\d+)\/([^/]+)\/events$/.exec(path);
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
        res.write(`id: ${id}\nevent: ${sse ?? "execution.node_event"}\ndata: ${JSON.stringify(data)}\n\n`);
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

/** agentexecution/route.go: one answer shape for send, regenerate and continue. */
export function started(executionId: string, messageId: string, created: boolean) {
  return {
    task_id: executionId, execution_id: executionId, command_id: `cmd-${executionId}`, response_message_id: messageId,
    events_url: `/api/v2/executions/${PROJECT}/${executionId}/events`, created,
  };
}
