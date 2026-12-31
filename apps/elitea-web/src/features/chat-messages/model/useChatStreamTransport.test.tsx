/**
 * useChatStreamTransport.test.tsx — the transport swap (issue #93, Surface B).
 *
 * The frames replayed here are the ones a live standalone stack emitted,
 * captured while `deploy/scripts/chat-smoke.py` ran against it. The end-to-end
 * test is therefore evidence that a real recorded run renders through the real
 * SSE seam — not that a hand-written frame satisfies a hand-written reducer.
 */
import { useLayoutEffect } from "react";
import { act, render, renderHook, waitFor } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  configureGeneratedClient,
  resetGeneratedClient,
} from "@/shared/api/generated/mutator";
import { resetConfigForTests } from "@/shared/config/get-config";
import {
  installTestEventSource,
  type TestEventSourceRegistry,
} from "@/shared/api/sse/testing";
import { server } from "@/test/setup";

import {
  useChatStreamTransport,
  type UseChatStreamTransportResult,
} from "./useChatStreamTransport";
import type { StreamErrorInfo } from "./useChatStreamTransport.types";
import type { ChatMessage } from "../lib/convertMessagesToChatHistory";
import { fanoutFixture } from "../__tests__/fanoutFixtures";

const cardFixture = fanoutFixture<{ interrupt_id: string; interrupt_key: string }>("fanout-interrupt-card-v1");
const parkedFixture = fanoutFixture("fanout-parked-v1");

const BASE = "/api/v2";
const EVENTS_URL = "/api/v2/executions/00000007-0000-4000-8001-000000000000/exec-1/events";
const MESSAGE_ID = "63c6d989-2860-5d68-9e3e-3587c63350d3";
const QUESTION_ID = "62e87daa-1f18-4b82-9d70-69ed141c7d1f";
const RESPONSE_MESSAGE_ID = "e3f5b0f2-8a3c-4d9a-9a1e-0c2b7f5d1a44";

const globals = globalThis as unknown as Record<string, unknown>;
let registry: TestEventSourceRegistry;

function pendingAssistant(): ChatMessage {
  return {
    id: MESSAGE_ID,
    role: "assistant",
    name: "Agent",
    content: "",
    createdAt: "2026-08-13T00:00:00.000Z",
    isStreaming: true,
    isLoading: true,
  };
}

/** The user's question, already on screen before the run is started. */
function userQuestion(): ChatMessage {
  return {
    id: QUESTION_ID,
    role: "user",
    name: "Alice",
    content: "hi",
    createdAt: "2026-08-13T00:00:00.000Z",
  };
}

/**
 * Drives the hook and keeps the history it produces observable to the test.
 *
 * `initial` defaults to a message the reducer has already created. Pass a
 * transcript WITHOUT one to reach the state a refusal arrives in: the run is
 * started, no frame has been folded in yet, so nothing is in flight.
 */
function harness(initial: readonly ChatMessage[] = [pendingAssistant()]): {
  readonly api: { current: UseChatStreamTransportResult | undefined };
  readonly history: { current: readonly ChatMessage[] };
  readonly agentEvents: unknown[];
  readonly errors: string[];
  readonly infos: (StreamErrorInfo | undefined)[];
  readonly connection: boolean[];
  readonly contextRefreshes: (string | number)[];
  readonly Probe: () => null;
} {
  const api: { current: UseChatStreamTransportResult | undefined } = {
    current: undefined,
  };
  const history: { current: readonly ChatMessage[] } = { current: initial };
  const agentEvents: unknown[] = [];
  const errors: string[] = [];
  const infos: (StreamErrorInfo | undefined)[] = [];
  const connection: boolean[] = [];
  const contextRefreshes: (string | number)[] = [];

  function Probe(): null {
    api.current = useChatStreamTransport({
      setChatHistory: (updater) => {
        history.current = updater(history.current);
      },
      context: { name: "Agent", now: () => "2026-08-13T00:00:00.000Z" },
      onAgentEvent: (frame) => agentEvents.push(frame),
      onStreamError: (reason, info) => { errors.push(reason); infos.push(info); },
      onConnectionChange: (lost) => connection.push(lost),
      onContextChanged: (projectId) => contextRefreshes.push(projectId),
    });
    return null;
  }

  return { api, history, agentEvents, errors, infos, connection, contextRefreshes, Probe };
}

function nodeEvent(payload: Record<string, unknown>): string {
  // The live Rust/Main replay currently serialises its absent turn link as
  // JSON null rather than omitting it. Keep that exact shape here: treating
  // only `undefined` as absent passed locally while fresh responses still
  // lost their regeneration identity in the browser.
  return JSON.stringify({ message_id: MESSAGE_ID, question_id: null, ...payload });
}

beforeEach(() => {
  registry = installTestEventSource();
  globals["elitea_ui_config"] = {
    vite_server_url: BASE,
    vite_base_uri: "/",
    vite_public_project_id: "public-1",
  };
  resetConfigForTests();
  configureGeneratedClient({ baseUrl: BASE });
});

afterEach(() => {
  registry.restore();
  delete globals["elitea_ui_config"];
  resetConfigForTests();
  resetGeneratedClient();
});

function okStart(
  body: Record<string, unknown> = {
    task_id: "exec-1",
    events_url: EVENTS_URL,
    response_message_id: RESPONSE_MESSAGE_ID,
  },
): void {
  server.use(
    http.post(`${BASE}/elitea_core/messages/prompt_lib/00000007-0000-4000-8001-000000000000/uuid-1`, () =>
      HttpResponse.json(body),
    ),
  );
}

async function flushRaf(): Promise<void> {
  await act(async () => {
    await new Promise<void>((resolve) => {
      requestAnimationFrame(() => resolve());
    });
  });
}

/** Start a run and wait for its stream, the preamble every case below shares. */
async function started(api: {
  current: UseChatStreamTransportResult | undefined;
}): Promise<void> {
  await act(async () => {
    await api.current?.start(START);
  });
  await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
}

const START = {
  projectId: '00000007-0000-4000-8001-000000000000',
  conversationUuid: "uuid-1",
  contract: "agent.execute.application.v1",
  body: { question: "hi", question_id: QUESTION_ID },
};

describe("useChatStreamTransport", () => {
  it('reconciles direct review and decision before replaying the new response', async () => {
    const decisionId = 'decision-1';
    server.use(
      http.post(`${BASE}/elitea_core/continue_predict/prompt_lib/00000007-0000-4000-8001-000000000000/uuid-1`, () =>
        HttpResponse.json({ events_url: EVENTS_URL, response_message_id: RESPONSE_MESSAGE_ID })),
      http.get(`${BASE}/elitea_core/conversation/prompt_lib/00000007-0000-4000-8001-000000000000/uuid-1`, () => HttpResponse.json({
        id: '00000001-0000-4000-8001-000000000000', name: 'Review', participants: [], message_groups: [
          { id: MESSAGE_ID, role: 'assistant', content: 'Static review', reply_to_id: QUESTION_ID, created_at: '2026-08-13T00:00:01Z', is_streaming: false },
          { id: decisionId, role: 'user', content: '  Change the joke.  ', created_at: '2026-08-13T00:00:02Z' },
          { id: RESPONSE_MESSAGE_ID, role: 'assistant', reply_to_id: decisionId, content: 'Partial server output', created_at: '2026-08-13T00:00:03Z', is_streaming: true },
        ],
      })),
    );
    const { api, history, Probe } = harness([userQuestion(), { ...pendingAssistant(), questionId: QUESTION_ID }]);
    render(<Probe />);
    await act(async () => {
      expect(await api.current?.resume({ projectId: '00000007-0000-4000-8001-000000000000', conversationUuid: 'uuid-1', contract: 'agent.continue.hitl.v1', body: { message_id: MESSAGE_ID } })).toBe(true);
    });
    expect(history.current.map((message) => message.content)).toEqual(['hi', 'Static review', '  Change the joke.  ']);
    expect(history.current[1]?.isStreaming).toBe(false);
    expect(history.current[1]?.questionId).toBe(QUESTION_ID);
    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    act(() => {
      registry.emit('execution.node_event', nodeEvent({ type: 'agent_llm_chunk', message_id: RESPONSE_MESSAGE_ID, content: 'New joke' }));
    });
    await flushRaf();
    expect(history.current.find((message) => message.id === RESPONSE_MESSAGE_ID)?.questionId).toBe(decisionId);
    expect(history.current.filter((message) => message.id === decisionId)).toHaveLength(1);
  });

  it('keeps an accepted resume live when history refresh fails', async () => {
    let admissions = 0;
    server.use(
      http.post(`${BASE}/elitea_core/continue_predict/prompt_lib/00000007-0000-4000-8001-000000000000/uuid-1`, () => {
        admissions += 1;
        return HttpResponse.json({ events_url: EVENTS_URL, response_message_id: RESPONSE_MESSAGE_ID });
      }),
      http.get(`${BASE}/elitea_core/conversation/prompt_lib/00000007-0000-4000-8001-000000000000/uuid-1`, () => new HttpResponse(null, { status: 503 })),
    );
    const { api, history, errors, Probe } = harness();
    render(<Probe />);
    await act(async () => {
      expect(await api.current?.resume({ projectId: '00000007-0000-4000-8001-000000000000', conversationUuid: 'uuid-1', contract: 'agent.continue.hitl.v1', body: { message_id: MESSAGE_ID } })).toBe(true);
    });
    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    expect(admissions).toBe(1);
    expect(history.current[0]?.isStreaming).toBe(false);
    expect(errors[0]).toContain('decision was saved');
  });

  it.each([null, "", undefined])("preserves the original question after a resume with an absent frame link: %s", async (questionId) => {
    server.use(http.post(`${BASE}/elitea_core/continue_predict/prompt_lib/00000007-0000-4000-8001-000000000000/uuid-1`, () =>
      HttpResponse.json({ task_id: "exec-1", events_url: EVENTS_URL, response_message_id: MESSAGE_ID }),
    ));
    const { api, history, Probe } = harness([
      userQuestion(), { ...pendingAssistant(), questionId: QUESTION_ID },
    ]);
    render(<Probe />);
    await act(async () => {
      await expect(api.current?.resume({
        projectId: '00000007-0000-4000-8001-000000000000', conversationUuid: "uuid-1",
        contract: "agent.continue.authorization.v1",
        body: { message_id: MESSAGE_ID, authorization_request_id: "auth-1", authorization_action: "skip" },
      })).resolves.toBe(true);
    });
    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    act(() => {
      for (const type of ["agent_start", "chat_predict_summary_started", "agent_llm_chunk", "pipeline_finish"]) {
        registry.emit("execution.node_event", nodeEvent({ type, question_id: questionId, content: "Completed after Skip" }));
      }
    });
    expect(history.current).toHaveLength(2);
    expect(history.current[1]?.questionId).toBe(QUESTION_ID);
    expect(history.current[1]?.isStreaming).toBe(false);
    expect(history.current[0]?.content).toBe("hi");
  });

  it("renders a real recorded turn end to end, from POST through SSE to chat history", async () => {
    okStart();
    const { api, history, Probe } = harness();
    render(<Probe />);

    await act(async () => {
      await expect(api.current?.start(START)).resolves.toBe(true);
    });
    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    expect(registry.getOpen()[0]?.url).toContain(EVENTS_URL);

    // The order a live stack emitted, captured from the chat smoke.
    act(() => {
      registry.emit("execution.node_event", nodeEvent({ type: "agent_start" }));
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_on_transitional_edge" }),
      );
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_llm_start" }),
      );
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_llm_chunk", content: "MOCK: " }),
      );
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_llm_chunk", content: "chat smoke" }),
      );
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_llm_end" }),
      );
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "pipeline_finish" }),
      );
    });

    expect(history.current).toHaveLength(1);
    expect(history.current[0]?.content).toBe("MOCK: chat smoke");
    // The recorded frames carry `question_id: null`. The request still
    // owns that identity, so the live answer must be regeneratable before a
    // reload restores its persisted reply edge.
    expect(history.current[0]?.questionId).toBe(QUESTION_ID);
    expect(history.current[0]?.isStreaming).toBe(false);
    expect(history.current[0]?.isLoading).toBe(false);
  });

  it("reports isStreaming false once the turn ends, without waiting for a close", async () => {
    // The regression this pins shipped and was caught only by the #284
    // journey ("the composer must be released when the turn ends"). The
    // server NEVER closes this stream — executions/events.go keeps it open and
    // emits `: heartbeat` comments — so a transport that waits for a close to
    // stop reporting isStreaming reports it forever. ChatBox gates BOTH the
    // Stop button and the composer on that flag, so the composer stayed
    // disabled for the rest of the session after the first answer.
    //
    // Deliberately asserts the flag AND that nothing is left subscribed: a
    // transport that flipped the flag but kept the socket would still leak
    // frames into the next conversation, which is #328.
    okStart();
    const { api, history, Probe } = harness();
    render(<Probe />);

    await act(async () => {
      await api.current?.start(START);
    });
    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));

    act(() => {
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_llm_chunk", content: "done" }),
      );
    });
    expect(api.current?.isStreaming).toBe(true);

    act(() => {
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "pipeline_finish" }),
      );
    });

    await waitFor(() => expect(api.current?.isStreaming).toBe(false));
    expect(registry.getOpen()).toHaveLength(0);
    expect(history.current[0]?.isStreaming).toBe(false);
  });

  /**
   * DEFECT: `isTurnTerminalFrame` accepted only `pipeline_finish` and an
   * `agent_response` carrying a `finish_reason`. A run that PAUSES emits
   * neither: the worker's `emit_terminal` returns `agent_hitl_interrupt` or
   * `mcp_authorization_required` and stops. The server never closes the stream
   * either, so the connection stayed open forever. `isStreaming` stayed true.
   * ChatBox kept the composer disabled for the rest of the session. The
   * stream held one of the principal's four SSE admission slots.
   *
   * EVIDENCE: `handlers/agent_events.py:293-360` (emit_terminal) and
   * `executions/events.go:181-232` (the server loop has no terminal exit).
   */
  it("releases the stream when the run pauses for a human decision", async () => {
    okStart();
    const { api, history, Probe } = harness();
    render(<Probe />);
    await started(api);

    act(() => {
      registry.emit(
        "execution.node_event",
        nodeEvent({
          type: "agent_hitl_interrupt",
          content: "Approve this tool call?",
          response_metadata: {
            thread_id: "t-1",
            message: "Approve this tool call?",
            hitl_interrupt: { tool_name: "shell" },
          },
        }),
      );
    });

    await waitFor(() => expect(api.current?.isStreaming).toBe(false));
    expect(registry.getOpen()).toHaveLength(0);
    expect(history.current[0]?.isStreaming).toBe(false);
  });

  /**
   * The counterpart guard: a fan-out CHILD pause is not the end of the run.
   * Its siblings keep producing frames on the SAME stream, so detaching there
   * would truncate their output. `classifyHitlPause` is the one rule both the
   * reducer and the transport read.
   */
  it("keeps the stream open when only a fan-out child pauses", async () => {
    okStart();
    const { api, history, Probe } = harness();
    render(<Probe />);
    await started(api);

    act(() => {
      registry.emit(
        "execution.node_event",
        nodeEvent({
          type: "agent_hitl_interrupt",
          content: "child paused",
          response_metadata: {
            message: "child paused",
            metadata: { parent_agent_name: "root", child_thread_id: "child-1" },
          },
        }),
      );
    });

    expect(api.current?.isStreaming).toBe(true);
    expect(registry.getOpen()).toHaveLength(1);

    // A sibling still folds into the same message, which is what the open
    // stream is for.
    act(() => {
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_llm_chunk", content: "sibling output" }),
      );
    });
    await flushRaf();
    expect(history.current[0]?.content).toContain("sibling output");
  });

  /**
   * An in-process PARALLEL AGGREGATE pause IS the end of the run, unlike a
   * fan-out child. One invoke spawns the sub-agents in one process and returns
   * every pause in one frame. The worker emits that frame as the
   * execution terminal (`emit_terminal`, agent_events.py:293-330). Nothing
   * follows it, so a transport that stays attached locks the composer for the
   * rest of the session.
   *
   * The parked message is not streaming (W9).
   */
  it("closes on an in-process parallel aggregate pause", async () => {
    okStart();
    const { api, history, Probe } = harness();
    render(<Probe />);
    await started(api);

    act(() => {
      registry.emit(
        "execution.node_event",
        nodeEvent({
          type: "agent_hitl_interrupt",
          content: "Approve both sub-agents?",
          response_metadata: {
            thread_id: "t-1",
            message: "Approve both sub-agents?",
            hitl_interrupts: [
              { tool_call_id: "c-1", parent_agent_name: "researcher" },
              { tool_call_id: "c-2", parent_agent_name: "writer" },
            ],
          },
        }),
      );
    });

    await waitFor(() => expect(api.current?.isStreaming).toBe(false));
    expect(registry.getOpen()).toHaveLength(0);
    // A parked run is not streaming (W9): every remaining branch is paused.
    expect(history.current[0]?.isStreaming).toBe(false);
  });

  /**
   * Contract v1.1 §9.2 (FU-227): every per-card pause frame carries
   * `pause_progress: true` and the aggregate does not. The batch settles on
   * the first unmarked pause frame, synchronously: no quiet window, no timer.
   */
  it("keeps every marked card of a pause batch and closes on the unmarked aggregate at once", async () => {
    okStart();
    const { api, history, Probe } = harness();
    render(<Probe />);
    await started(api);
    const card = (id: string, name: string) => ({
      type: "hitl", interrupt_id: id, tool_call_id: `tc-${id}`, guardrail_type: "sensitive_tool",
      available_actions: ["approve", "reject"], parent_agent_name: name, parent_agent_call_id: `call-${id}`,
      parent_agent_path: [{ name, call_id: `call-${id}` }],
    });
    const frame = (cards: object[], progress: boolean) => nodeEvent({
      type: "agent_hitl_interrupt",
      content: "Approval needed",
      response_metadata: {
        thread_id: "t-1", message: "Approval needed", hitl_interrupt: cards[0], hitl_interrupts: cards,
        ...(progress ? { pause_progress: true } : {}),
      },
    });
    act(() => {
      registry.emit("execution.node_event", frame([card("i1", "Sub")], true));
      registry.emit("execution.node_event", frame([card("i2", "Sub")], true));
    });
    expect(registry.getOpen()).toHaveLength(1);
    act(() => { registry.emit("execution.node_event", frame([card("i1", "Sub"), card("i2", "Sub")], false)); });
    expect(registry.getOpen()).toHaveLength(0);
    expect((history.current[0]?.hitlInterrupts ?? []).map((entry) => (entry as { interrupt_id?: string }).interrupt_id)).toEqual(["i1", "i2"]);
    expect(api.current?.isStreaming).toBe(false);
  });

  it("closes on the first unmarked pause frame without waiting, and folds nothing after it", async () => {
    okStart();
    const { history, Probe, api } = harness();
    render(<Probe />);
    await started(api);
    const frame = (id: string) => nodeEvent({
      type: "agent_hitl_interrupt",
      content: "Approval needed",
      response_metadata: {
        thread_id: "t-1", message: "Approval needed",
        hitl_interrupts: [{ type: "hitl", interrupt_id: id, tool_call_id: `tc-${id}`, available_actions: ["approve", "reject"] }],
      },
    });
    act(() => { registry.emit("execution.node_event", frame("i1")); });
    expect(registry.getOpen()).toHaveLength(0);
    act(() => { registry.emit("execution.node_event", frame("late")); });
    expect((history.current[0]?.hitlInterrupts ?? []).map((entry) => (entry as { interrupt_id?: string }).interrupt_id)).toEqual(["i1"]);
  });

  it("treats the parked terminal frame as the end of the run and a marked fan-out card as progress", async () => {
    okStart();
    const { history, Probe, api } = harness();
    render(<Probe />);
    await started(api);
    act(() => {
      registry.emit("execution.node_event", nodeEvent({
        type: "agent_interrupt_pending", content: null,
        response_metadata: { pause_progress: true, interrupt_card_v1: cardFixture },
      }));
    });
    expect(registry.getOpen()).toHaveLength(1);
    expect(history.current[0]?.isStreaming).toBe(true);
    act(() => {
      registry.emit("execution.node_event", nodeEvent({
        type: "agent_hitl_interrupt", content: null,
        response_metadata: { fanout_parked_v1: { ...parkedFixture, pending: [{ interrupt_id: cardFixture.interrupt_id, interrupt_key: cardFixture.interrupt_key }] } },
      }));
    });
    expect(registry.getOpen()).toHaveLength(0);
    expect(history.current[0]?.isStreaming).toBe(false);
    expect(history.current[0]?.fanoutParked).toBe(true);
    expect((history.current[0]?.hitlInterrupts ?? []).map((entry) => (entry as { interrupt_key?: string }).interrupt_key)).toEqual([cardFixture.interrupt_key]);
  });

  it("treats a stamped progress card as mid-run, so only the aggregate ends observation", async () => {
    okStart();
    const { history, Probe, api } = harness();
    render(<Probe />);
    await started(api);
    const card = { type: "hitl", interrupt_id: "i1", tool_call_id: "tc-i1", available_actions: ["approve", "reject"] };
    act(() => {
      registry.emit("execution.node_event", nodeEvent({
        type: "agent_hitl_interrupt", content: "Approval needed",
        response_metadata: { thread_id: "t-1", message: "Approval needed", pause_progress: true, hitl_interrupts: [card] },
      }));
    });
    expect(registry.getOpen()).toHaveLength(1);
    expect(history.current[0]?.isStreaming).toBe(true);
  });

  /**
   * `mcp_authorization_required` is emitted TWICE for one run: once as progress
   * from the tool-error path, and once as the execution terminal. Only the
   * terminal frame carries the `authorization_requests` array
   * (`agent_events.py:335-357`). Detaching on the first would drop the second
   * authorization card.
   */
  it("closes on the terminal MCP authorization frame only, not the progress one", async () => {
    okStart();
    const { api, Probe } = harness();
    render(<Probe />);
    await started(api);

    act(() => {
      registry.emit(
        "execution.node_event",
        nodeEvent({
          type: "mcp_authorization_required",
          content: "Authorization required.",
          response_metadata: {
            tool_run_id: "run-1",
            tool_name: "github",
            server_url: "https://mcp.example",
            authorization_servers: ["https://auth.example"],
          },
        }),
      );
    });
    expect(api.current?.isStreaming).toBe(true);
    expect(registry.getOpen()).toHaveLength(1);

    act(() => {
      registry.emit(
        "execution.node_event",
        nodeEvent({
          type: "mcp_authorization_required",
          content: "Toolkit authorization is required.",
          response_metadata: {
            tool_run_id: "run-2",
            tool_name: "github",
            server_url: "https://mcp.example",
            authorization_servers: ["https://auth.example"],
            authorization_requests: [
              { tool_run_id: "run-1" },
              { tool_run_id: "run-2" },
            ],
          },
        }),
      );
    });

    await waitFor(() => expect(api.current?.isStreaming).toBe(false));
    expect(registry.getOpen()).toHaveLength(0);
  });

  /** A failure frame also ends the turn — the worker emits no node event after one. */
  it("releases the stream when the run fails", async () => {
    okStart();
    const { api, Probe } = harness();
    render(<Probe />);
    await started(api);

    act(() => {
      registry.emit(
        "execution.node_event",
        nodeEvent({
          type: "llm_error",
          content: "the model refused the request",
        }),
      );
    });

    await waitFor(() => expect(api.current?.isStreaming).toBe(false));
    expect(registry.getOpen()).toHaveLength(0);
  });

  it("reports false and opens NO stream when the backend rejects the contract", async () => {
    // The documented fallback signal: the caller then emits chat_predict.
    server.use(
      http.post(
        `${BASE}/elitea_core/messages/prompt_lib/00000007-0000-4000-8001-000000000000/uuid-1`,
        () => new HttpResponse(null, { status: 400 }),
      ),
    );
    const { api, Probe } = harness();
    render(<Probe />);

    await act(async () => {
      await expect(api.current?.start(START)).resolves.toBe(false);
    });
    expect(registry.getOpen()).toHaveLength(0);
  });

  it("preserves a typed 422 refusal and its server message for the chat widget", async () => {
    server.use(
      http.post(`${BASE}/elitea_core/messages/prompt_lib/00000007-0000-4000-8001-000000000000/uuid-1`, () =>
        HttpResponse.json(
          {
            error: "unsupported_agent_execution",
            message: "This agent turn requires the current execution path.",
          },
          { status: 422 },
        ),
      ),
    );
    const { api, Probe } = harness();
    render(<Probe />);

    await act(async () => {
      await expect(api.current?.startDetailed(START)).resolves.toEqual({
        started: false,
        reason: "rejected",
        message: "This agent turn requires the current execution path.",
      });
    });
    expect(registry.getOpen()).toHaveLength(0);
  });

  it("reports false when a 200 carries no events_url", async () => {
    // An older backend answering the same route. Treating it as success would
    // leave the run unwatched AND suppress the socket fallback.
    okStart({ task_id: "exec-1" });
    const { api, Probe } = harness();
    render(<Probe />);

    await act(async () => {
      await expect(api.current?.start(START)).resolves.toBe(false);
    });
    expect(registry.getOpen()).toHaveLength(0);
  });

  it("forwards graph frames to the flow editor but never the chunks", async () => {
    okStart();
    const { api, agentEvents, Probe } = harness();
    render(<Probe />);
    await act(async () => {
      await api.current?.start(START);
    });
    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));

    act(() => {
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_on_tool_node" }),
      );
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_llm_chunk", content: "x" }),
      );
    });

    expect(
      agentEvents.map((frame) => (frame as { type: string }).type),
    ).toEqual(["agent_on_tool_node"]);
  });

  it("stops the spinner when the run fails server-side, and says why", async () => {
    okStart();
    const { api, history, errors, Probe } = harness();
    render(<Probe />);
    await act(async () => {
      await api.current?.start(START);
    });
    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));

    act(() => {
      registry.emit(
        "execution.failed",
        JSON.stringify({ code: "INTERNAL", safe_message: "model unavailable" }),
      );
    });

    expect(history.current[0]?.isStreaming).toBe(false);
    expect(history.current[0]?.isLoading).toBe(false);
    expect(history.current[0]?.exception).toBe("model unavailable");
    expect(errors).toEqual(["model unavailable"]);
  });

  it("shows the server's own sentence, which it sends as safe_message", async () => {
    // Measured on a live stack: the native Rust runtime refused an agent
    // profile and Main durably recorded exactly this payload in
    // `elitea_runtime.execution_replay_events`. The transport read `error`,
    // a key no producer of `execution.failed` writes — every one of them
    // emits `{code, safe_message, retryable}` — so the user got the generic
    // "The agent run failed." instead of the reason.
    okStart();
    const { api, history, errors, Probe } = harness();
    render(<Probe />);
    await started(api);

    act(() => {
      registry.emit(
        "execution.failed",
        JSON.stringify({
          code: "UNSUPPORTED_CAPABILITY",
          safe_message: "Configuration type is not supported.",
          retryable: false,
        }),
      );
    });

    expect(history.current[0]?.exception).toBe(
      "Configuration type is not supported.",
    );
    expect(errors).toEqual(["Configuration type is not supported."]);
  });

  it("puts a refusal on screen when it beat the first frame, so no message exists yet", async () => {
    // The second half of the same live observation: the refusal was the run's
    // FIRST event, so the reducer had never created an assistant message —
    // `settleInFlight` matched nothing, returned the history unchanged, and
    // the composer re-enabled over a transcript that said nothing at all.
    okStart();
    const { api, history, Probe } = harness([userQuestion()]);
    render(<Probe />);
    await started(api);

    act(() => {
      registry.emit(
        "execution.failed",
        JSON.stringify({
          code: "UNSUPPORTED_CAPABILITY",
          safe_message: "Configuration type is not supported.",
          retryable: false,
        }),
      );
    });

    expect(history.current).toHaveLength(2);
    const failure = history.current[1];
    expect(failure?.role).toBe("assistant");
    // `exception` is what `ApplicationAnswer` renders through `ErrorTrace`.
    expect(failure?.exception).toBe("Configuration type is not supported.");
    expect(failure?.isStreaming).toBe(false);
    expect(failure?.isLoading).toBe(false);
    // Captured before `detach` clears it, so regenerate can still find the
    // question this refused turn answered.
    expect(failure?.questionId).toBe(QUESTION_ID);
    expect(failure?.id).toBe(RESPONSE_MESSAGE_ID);
  });

  // ADR-0058 E6 (issue 3504): Main puts the typed notice on execution.failed
  // (E6.1b); the transport hands it to the chat model as sent, `reported:
  // false` included, instead of dropping it with the frame's metadata.
  it.each([
    ["the streaming answer", [pendingAssistant()], 0],
    ["a refusal that beat the first frame", [userQuestion()], 1],
  ])("carries execution.failed's blocked_notice to %s", async (_label, initial, index) => {
    okStart();
    const { api, history, Probe } = harness(initial);
    render(<Probe />);
    await started(api);

    act(() => {
      registry.emit(
        "execution.failed",
        JSON.stringify({
          code: "EXECUTION_SUSPENDED",
          safe_message: "An administrator stopped this run. The task may be incomplete.",
          retryable: false,
          response_metadata: { blocked_notice: { kind: "suspended", reported: false, scope: "agent" } },
        }),
      );
    });

    const answer = history.current[index];
    expect(answer?.blockedNotice).toEqual({ kind: "suspended", reported: false });
    expect(answer?.failureCode).toBe("EXECUTION_SUSPENDED");
    expect(answer?.isStreaming).toBe(false);
  });

  it("keeps the code-derived path for an execution.failed without a notice", async () => {
    okStart();
    const { api, history, Probe } = harness();
    render(<Probe />);
    await started(api);

    act(() => {
      registry.emit(
        "execution.failed",
        JSON.stringify({
          code: "CAP_REACHED",
          cap: "max_tool_calls",
          safe_message: "The run stopped at its limit.",
          response_metadata: { blocked_notice: { kind: "a_future_kind", reported: true } },
        }),
      );
    });

    const answer = history.current[0];
    expect(answer?.blockedNotice).toBeUndefined();
    expect(answer?.failureCode).toBe("CAP_REACHED");
    expect(answer?.failureCap).toBe("max_tool_calls");
  });

  it("FU-360: preserves an assembly-time pipeline_node delegation_refused notice when execution.failed settles the turn live", async () => {
    okStart();
    const { api, history, Probe } = harness([userQuestion()]);
    render(<Probe />);
    await started(api);

    act(() => {
      registry.emit(
        "execution.node_event",
        JSON.stringify({
          type: "delegation_refused",
          message_id: RESPONSE_MESSAGE_ID,
          execution_generation: QUESTION_ID,
          response_metadata: {
            delegation_v1: {
              id: "pipeline_node:delegate",
              kind: "refused",
              reason: "no_grant",
              code: "DELEGATION_GRANT_MISSING",
              edge: {
                caller_id: "00000174-0000-4000-8001-000000000000",
                caller_name: "P0r refusal",
                callee_id: "00000171-0000-4000-8001-000000000000",
                callee_name: "delegate",
                kind: "pipeline_node",
              },
              missing: [{ kind: "toolkit", name: "c1mockmcp" }],
              can_review: true,
            },
          },
        }),
      );
      registry.emit(
        "execution.failed",
        JSON.stringify({
          code: "AUTHORIZATION_FAILED",
          safe_message: "Execution authorization failed.",
          retryable: false,
        }),
      );
    });

    expect(history.current).toHaveLength(2);
    const answer = history.current[1];
    expect(answer?.id).toBe(RESPONSE_MESSAGE_ID);
    expect(answer?.isStreaming).toBe(false);
    expect(answer?.isLoading).toBe(false);
    expect(answer?.failureCode).toBe("AUTHORIZATION_FAILED");
    expect(answer?.delegationNotices).toHaveLength(1);
    expect(answer?.delegationNotices?.[0]).toMatchObject({
      id: "pipeline_node:delegate",
      kind: "refused",
      reason: "no_grant",
      callerId: "00000174-0000-4000-8001-000000000000",
      callerName: "P0r refusal",
      calleeId: "00000171-0000-4000-8001-000000000000",
      calleeName: "delegate",
      edgeKind: "pipeline_node",
      canReview: true,
    });
  });

  it("SEC-FU359-02: clears stale prior-generation delegationNotices and failureCode when rebinding a regenerated answer", async () => {
    okStart();
    const staleAnswer: ChatMessage = {
      id: RESPONSE_MESSAGE_ID,
      questionId: QUESTION_ID,
      role: "assistant",
      name: "P0r refusal",
      content: "",
      createdAt: "2026-11-10T00:00:00.000Z",
      isStreaming: false,
      isLoading: false,
      executionGeneration: "prior-gen",
      exception: "Execution authorization failed.",
      failureCode: "AUTHORIZATION_FAILED",
      delegationNotices: [
        {
          id: "pipeline_node:old_node",
          kind: "refused",
          reason: "no_grant",
          callerId: "00000174-0000-4000-8001-000000000000",
          callerName: "P0r refusal",
          calleeId: "00000171-0000-4000-8001-000000000000",
          calleeName: "old_node",
          edgeKind: "pipeline_node",
          missing: [{ kind: "toolkit", name: "old_mcp" }],
          missingTotal: 1,
          canReview: true,
          editors: [],
        },
      ],
    };
    const { api, history, Probe } = harness([userQuestion(), staleAnswer]);
    render(<Probe />);
    await started(api);

    act(() => {
      registry.emit(
        "execution.node_event",
        JSON.stringify({
          type: "delegation_refused",
          message_id: RESPONSE_MESSAGE_ID,
          execution_generation: QUESTION_ID,
          response_metadata: {
            delegation_v1: {
              id: "pipeline_node:new_node",
              kind: "refused",
              reason: "no_grant",
              code: "DELEGATION_GRANT_MISSING",
              edge: {
                caller_id: "00000174-0000-4000-8001-000000000000",
                caller_name: "P0r refusal",
                callee_id: '00000172-0000-4000-8001-000000000000',
                callee_name: "new_node",
                kind: "pipeline_node",
              },
              missing: [{ kind: "toolkit", name: "new_mcp" }],
              can_review: true,
            },
          },
        }),
      );
      registry.emit(
        "execution.failed",
        JSON.stringify({
          code: "AUTHORIZATION_FAILED",
          safe_message: "Execution authorization failed.",
          retryable: false,
        }),
      );
    });

    expect(history.current).toHaveLength(2);
    expect(history.current[1]?.delegationNotices?.map((n) => n.id)).toEqual([
      "pipeline_node:new_node",
    ]);
  });

  it("keeps the user's question when the turn is refused", async () => {
    // Observed once in the browser as a question that vanished on refusal.
    // Nothing in this transport removes it — the assertion pins that.
    okStart();
    const { api, history, Probe } = harness([userQuestion()]);
    render(<Probe />);
    await started(api);

    act(() => {
      registry.emit(
        "execution.failed",
        JSON.stringify({ code: "INTERNAL", safe_message: "nope" }),
      );
    });

    expect(history.current[0]).toEqual(userQuestion());
  });

  it("names the failure by its code when the payload carries no sentence", async () => {
    okStart();
    const { api, history, errors, Probe } = harness();
    render(<Probe />);
    await started(api);

    act(() => {
      registry.emit(
        "execution.failed",
        JSON.stringify({ code: "DEADLINE_EXCEEDED", retryable: true }),
      );
    });

    expect(history.current[0]?.exception).toBe("DEADLINE_EXCEEDED");
    expect(errors).toEqual(["DEADLINE_EXCEEDED"]);
  });

  it("does not settle the message on the first drop — that turn is still resumable", async () => {
    // Before #329 a drop ended the turn on the spot. It is now a reconnect,
    // and settling here would render "done" over an answer still coming.
    okStart();
    const { api, history, errors, Probe } = harness();
    render(<Probe />);
    await started(api);

    act(() => {
      registry.fail();
    });

    expect(history.current[0]?.isStreaming).toBe(true);
    expect(history.current[0]?.isLoading).toBe(true);
    expect(history.current[0]?.exception).toBeUndefined();
    expect(errors).toEqual([]);
  });

  it("does not reopen the stream when the context changes mid-answer", async () => {
    // A reconnect would replay the run from its cursor and duplicate what is
    // already on screen, which is why the context is read through a ref.
    okStart();
    let renderCount = 0;
    const api: { current: UseChatStreamTransportResult | undefined } = {
      current: undefined,
    };
    const history: { current: readonly ChatMessage[] } = {
      current: [pendingAssistant()],
    };

    function Probe(): null {
      renderCount += 1;
      api.current = useChatStreamTransport({
        setChatHistory: (updater) => {
          history.current = updater(history.current);
        },
        // A new object identity on every render — the realistic case.
        context: { name: `Agent ${String(renderCount)}` },
      });
      return null;
    }

    const { rerender } = render(<Probe />);
    await act(async () => {
      await api.current?.start(START);
    });
    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));

    rerender(<Probe />);
    rerender(<Probe />);

    expect(registry.getSources()).toHaveLength(1);
    expect(registry.getOpen()).toHaveLength(1);
  });

  it("closes the stream on request", async () => {
    okStart();
    const { api, Probe } = harness();
    render(<Probe />);
    await act(async () => {
      await api.current?.start(START);
    });
    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));

    act(() => {
      api.current?.close();
    });

    await waitFor(() => expect(registry.getOpen()).toHaveLength(0));
  });

  it("ignores a frame that names no type instead of forwarding it", async () => {
    okStart();
    const { api, history, agentEvents, Probe } = harness();
    render(<Probe />);
    await act(async () => {
      await api.current?.start(START);
    });
    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));

    const before = history.current;
    act(() => {
      registry.emit(
        "execution.node_event",
        JSON.stringify({ message_id: MESSAGE_ID }),
      );
    });

    expect(history.current).toBe(before);
    expect(agentEvents).toHaveLength(0);
  });
});

/* ------------------------------------------------------------------ */
/*  #328 — a stream belongs to the conversation that started it          */
/* ------------------------------------------------------------------ */

/** Two conversations, two histories, one never-unmounted hook — the real ChatBox shape. */
function conversationHarness(): {
  readonly api: { current: UseChatStreamTransportResult | undefined };
  readonly first: { current: readonly ChatMessage[] };
  readonly second: { current: readonly ChatMessage[] };
  readonly Probe: (props: {
    conversationUuid: string | undefined;
    target: { current: readonly ChatMessage[] };
  }) => null;
} {
  const api: { current: UseChatStreamTransportResult | undefined } = {
    current: undefined,
  };
  const first: { current: readonly ChatMessage[] } = {
    current: [pendingAssistant()],
  };
  const second: { current: readonly ChatMessage[] } = { current: [] };

  function Probe({
    conversationUuid,
    target,
  }: {
    conversationUuid: string | undefined;
    target: { current: readonly ChatMessage[] };
  }): null {
    api.current = useChatStreamTransport({
      ...(conversationUuid !== undefined ? { conversationUuid } : {}),
      setChatHistory: (updater) => {
        target.current = updater(target.current);
      },
      context: { name: "Agent", now: () => "2026-08-13T00:00:00.000Z" },
    });
    return null;
  }

  return { api, first, second, Probe };
}

describe("stream ownership (#328)", () => {
  it("does not leak the first conversation's frames into the second one", async () => {
    okStart();
    const { api, first, second, Probe } = conversationHarness();
    const { rerender } = render(
      <Probe conversationUuid="uuid-1" target={first} />,
    );
    await started(api);

    act(() => {
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_llm_chunk", content: "first answer" }),
      );
    });
    await flushRaf();
    expect(first.current[0]?.content).toBe("first answer");

    // The user opens another conversation. ChatBox does NOT unmount — it
    // re-renders against a different conversation and a different history.
    rerender(<Probe conversationUuid="uuid-2" target={second} />);
    // Asserted BEFORE any further frame: a terminal frame would close the
    // stream on its own, which would let this pass with no switch handling
    // at all.
    expect(registry.getOpen()).toHaveLength(0);

    act(() => {
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_llm_chunk", content: "LEAKED" }),
      );
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_response", content: "LEAKED WHOLE" }),
      );
      registry.emit(
        "execution.failed",
        JSON.stringify({ code: "INTERNAL", safe_message: "LEAKED FAILURE" }),
      );
    });

    // The assertion that matters: nothing from the abandoned run reached the
    // transcript now on screen. Asserting `close()` fired would pass even if
    // the frames still landed.
    expect(second.current).toEqual([]);
    expect(first.current[0]?.content).toBe("first answer");
  });

  it("does not leak a run into the next conversation while that one is still loading (issue 3556)", async () => {
    // "Forked from" while the fork's continuation streams: until the source's
    // details arrive ChatBox names the screen by its route id
    // (`useScreenConversationKey`), never `undefined`, which is a new chat.
    okStart();
    const { api, first, second, Probe } = conversationHarness();
    const { rerender } = render(<Probe conversationUuid="uuid-1" target={first} />);
    await started(api);

    rerender(<Probe conversationUuid="pending:41" target={second} />);
    expect(registry.getOpen()).toHaveLength(0);
    act(() => {
      registry.emit("execution.node_event", nodeEvent({ type: "agent_llm_chunk", content: "LEAKED" }));
      registry.emit("execution.node_event", nodeEvent({ type: "agent_response", content: "LEAKED WHOLE" }));
    });
    await flushRaf();
    rerender(<Probe conversationUuid="uuid-2" target={second} />);

    expect(second.current).toEqual([]);
    expect(api.current?.isStreaming).toBe(false);
  });

  it("still streams the first answer of a new chat whose conversation is not on screen yet", async () => {
    // The first send creates the conversation; the page names it only after
    // the route loads. Frames in that gap are the new chat's own.
    okStart();
    const { api, first, Probe } = conversationHarness();
    const { rerender } = render(<Probe conversationUuid={undefined} target={first} />);
    await started(api);

    act(() => {
      registry.emit("execution.node_event", nodeEvent({ type: "agent_llm_chunk", content: "new chat answer" }));
    });
    await flushRaf();
    expect(first.current[0]?.content).toBe("new chat answer");
    rerender(<Probe conversationUuid="uuid-1" target={first} />);
    expect(registry.getOpen()).toHaveLength(1);
  });

  it("subscribes to nothing when the user switches while the start POST is in flight", async () => {
    // The run exists server-side by then, so `start` still answers `true` (a
    // `chat_predict` fallback would run the agent twice) — but its frames
    // belong to a transcript that is no longer on screen.
    okStart();
    const { api, second, Probe } = conversationHarness();
    const { rerender } = render(
      <Probe conversationUuid="uuid-1" target={second} />,
    );

    const pending = api.current?.start(START);
    // A synchronous `act` so the switch is COMMITTED before the POST resolves
    // — the ordering the defect needs.
    act(() => {
      rerender(<Probe conversationUuid="uuid-2" target={second} />);
    });
    let owned: boolean | undefined;
    await act(async () => {
      owned = await pending;
    });

    expect(owned).toBe(true);
    expect(registry.getSources()).toHaveLength(0);
    expect(second.current).toEqual([]);
  });

  it("opens no stream after unmount, including a reconnect already scheduled", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      okStart();
      const { api, history, Probe } = harness();
      const { unmount } = render(<Probe />);
      await started(api);

      act(() => {
        registry.fail();
      });
      const before = history.current;
      unmount();

      act(() => {
        vi.advanceTimersByTime(60_000);
      });

      // One source ever: the original. A pending reconnect that survived
      // unmount would open a second, feeding a hook nothing renders.
      expect(registry.getSources()).toHaveLength(1);
      expect(registry.getOpen()).toHaveLength(0);
      expect(
        registry.emit(
          "execution.node_event",
          nodeEvent({ type: "agent_llm_chunk", content: "after unmount" }),
        ),
      ).toBe(0);
      expect(history.current).toBe(before);
    } finally {
      vi.useRealTimers();
    }
  });
});

/* ------------------------------------------------------------------ */
/*  #328 — Stop                                                          */
/* ------------------------------------------------------------------ */

describe("stop (#328)", () => {
  it("observes the run until server-side cancellation is confirmed", async () => {
    okStart();
    const cancelled: string[] = [];
    server.use(
      http.delete(
        `${BASE}/elitea_core/task/prompt_lib/00000007-0000-4000-8001-000000000000/:responseMessageId`,
        ({ params }) => {
          cancelled.push(String(params["responseMessageId"]));
          return new HttpResponse(null, { status: 204 });
        },
      ),
    );
    const { api, history, Probe } = harness();
    render(<Probe />);
    await started(api);

    act(() => {
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_llm_chunk", content: "half an ans" }),
      );
      api.current?.stop();
    });

    await waitFor(() => expect(cancelled).toEqual([RESPONSE_MESSAGE_ID]));
    expect(registry.getOpen()).toHaveLength(1);
    expect(history.current[0]?.isStreaming).toBe(true);
    act(() => {
      registry.emit("execution.failed", JSON.stringify({
        code: "CANCELLED", safe_message: "Execution was cancelled.",
      }));
    });
    expect(registry.getOpen()).toHaveLength(0);
    expect(history.current[0]?.isStreaming).toBe(false);
    expect(history.current[0]?.isLoading).toBe(false);

    const settled = history.current;
    act(() => {
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_llm_chunk", content: " MORE" }),
      );
    });
    expect(history.current).toBe(settled);
    expect(history.current[0]?.content).toBe("half an ans");
  });

  it("reports a failed Stop request, retains observation, and allows retry", async () => {
    okStart();
    let requests = 0;
    server.use(http.delete(`${BASE}/elitea_core/task/prompt_lib/00000007-0000-4000-8001-000000000000/:id`, () => {
      requests += 1;
      return new HttpResponse(null, { status: 503 });
    }));
    const { api, history, errors, Probe } = harness();
    render(<Probe />);
    await started(api);
    act(() => {
      api.current?.stop();
      api.current?.stop();
    });
    await waitFor(() => expect(errors).toHaveLength(1));
    expect(requests).toBe(1);
    expect(errors[0]).toContain("run may still be active");
    expect(registry.getOpen()).toHaveLength(1);
    expect(history.current[0]?.isStreaming).toBe(true);
    act(() => api.current?.stop());
    await waitFor(() => expect(requests).toBe(2));
  });

  it("reconnects while Stop awaits terminal confirmation", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      okStart();
      server.use(
        http.delete(
          `${BASE}/elitea_core/task/prompt_lib/00000007-0000-4000-8001-000000000000/:id`,
          () => new HttpResponse(null, { status: 204 }),
        ),
      );
      const { api, Probe } = harness();
      render(<Probe />);
      await started(api);

      act(() => {
        api.current?.stop();
        registry.fail();
      });
      act(() => { vi.advanceTimersByTime(1_000); });

      await waitFor(() => expect(registry.getSources().length).toBeGreaterThan(1));
    } finally {
      vi.useRealTimers();
    }
  });
});

/* ------------------------------------------------------------------ */
/*  #329 — reconnect, resume, backoff                                    */
/* ------------------------------------------------------------------ */

describe("resume after a drop (#329)", () => {
  beforeEach(() => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    // The waits are full jitters (ADR-0076); these tests count milliseconds, so every draw is the top of its range.
    vi.spyOn(Math, "random").mockReturnValue(0.999_999_999);
  });
  afterEach(() => {
    vi.restoreAllMocks();
    vi.useRealTimers();
  });

  it("reopens from the last cursor and finishes the answer without duplicating it", async () => {
    okStart();
    const { api, history, errors, Probe } = harness();
    render(<Probe />);
    await started(api);

    act(() => {
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_llm_chunk", content: "MOCK: " }),
        "11",
      );
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_llm_chunk", content: "chat " }),
        "12",
      );
      vi.advanceTimersByTime(20);
    });
    expect(history.current[0]?.content).toBe("MOCK: chat ");

    act(() => {
      registry.fail();
      vi.advanceTimersByTime(999);
    });
    expect(registry.getOpen()).toHaveLength(0);

    act(() => {
      vi.advanceTimersByTime(1);
    });
    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    // The whole point: `cursor` is what `events.go`'s `requestedCursor` reads
    // as `Last-Event-ID`, so the server replays only frames after id 12.
    expect(registry.getOpen()[0]?.url).toContain(
      "/executions/00000007-0000-4000-8001-000000000000/exec-1/events?cursor=12",
    );

    act(() => {
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_llm_chunk", content: "smoke" }),
        "13",
      );
      // The tail `agent_response` carries the WHOLE answer, as the live stack
      // emits it. Nothing may be rendered twice.
      registry.emit(
        "execution.node_event",
        nodeEvent({
          type: "agent_response",
          content: "MOCK: chat smoke",
          response_metadata: { finish_reason: "stop" },
        }),
        "14",
      );
    });

    expect(history.current[0]?.content).toBe("MOCK: chat smoke");
    expect(history.current[0]?.isStreaming).toBe(false);
    expect(errors).toEqual([]);
  });

  it("still reports isStreaming across the gap, so Stop does not turn back into Send", async () => {
    okStart();
    const { api, Probe } = harness();
    render(<Probe />);
    await started(api);
    expect(api.current?.isStreaming).toBe(true);

    act(() => {
      registry.fail();
      vi.advanceTimersByTime(500);
    });

    // Nothing is subscribed right now — and the turn is still running.
    expect(registry.getOpen()).toHaveLength(0);
    expect(api.current?.isStreaming).toBe(true);
  });

  it("resumes from cursor 0 — i.e. no cursor at all — when the drop preceded every frame", async () => {
    okStart();
    const { api, Probe } = harness();
    render(<Probe />);
    await started(api);

    act(() => {
      registry.fail();
      vi.advanceTimersByTime(1_000);
    });

    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    // Asking for `?cursor=` or `?cursor=undefined` would be a 400 from
    // `strconv.ParseUint`; the whole run replays instead, and `agent_start`
    // resets the bubble so the replay cannot double anything.
    expect(registry.getOpen()[0]?.url).not.toContain("cursor");
  });

  it("keeps the run attached across an extended outage and delivers recovery", async () => {
    okStart();
    const { api, history, errors, Probe } = harness();
    render(<Probe />);
    await started(api);
    act(() => {
      registry.emit("execution.node_event", nodeEvent({ type: "agent_llm_chunk", content: "before" }), "41");
    });
    for (const delay of [1_000, 2_000, 4_000, 8_000, 30_000, 30_000]) {
      act(() => { registry.fail(); });
      act(() => { vi.advanceTimersByTime(delay); });
      await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    }
    expect(api.current?.isStreaming).toBe(true);
    expect(registry.getOpen()[0]?.url).toContain("cursor=41");
    expect(history.current[0]?.exception).toBeUndefined();
    expect(errors).toEqual(["Connection interrupted. Reconnecting to the existing run."]);
    act(() => {
      registry.emit("execution.node_event", nodeEvent({ type: "agent_llm_chunk", content: " recovered" }), "42");
      vi.advanceTimersByTime(20);
    });
    expect(history.current[0]?.content).toContain("recovered");
  });

  it("tells the surface the connection is lost after the short ladder, and that it works again (#4861)", async () => {
    okStart();
    const { api, errors, infos, connection, Probe } = harness();
    render(<Probe />);
    await started(api);
    for (const delay of [1_000, 2_000, 4_000, 8_000]) {
      act(() => { registry.fail(); });
      act(() => { vi.advanceTimersByTime(delay); });
      await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    }
    expect(connection).toEqual([]);
    act(() => { registry.fail(); });
    expect(connection).toEqual([true]);
    expect(errors).toEqual(["Connection interrupted. Reconnecting to the existing run."]);
    expect(infos).toEqual([{ recorded: false }]);
    // The person's Retry reopens at once, without the long wait.
    act(() => { api.current?.retryStream(); });
    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    act(() => { registry.emit("execution.node_event", nodeEvent({ type: "agent_llm_chunk", content: "back" }), "5"); });
    expect(connection).toEqual([true, false]);
  });

  it("the lost-connection state does not survive Stop, a conversation switch or the next send (#4861)", async () => {
    okStart();
    const { api, connection, Probe } = harness();
    render(<Probe />);
    const outage = async (): Promise<void> => {
      await started(api);
      for (const delay of [1_000, 2_000, 4_000, 8_000]) {
        act(() => { registry.fail(); });
        act(() => { vi.advanceTimersByTime(delay); });
        await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
      }
      act(() => { registry.fail(); });
    };
    await outage();
    expect(connection).toEqual([true]);
    // Stop settles and a conversation switch detaches through the same close.
    act(() => { api.current?.close(); });
    expect(connection).toEqual([true, false]);
    // The next send is healthy: no banner state is raised or left.
    await started(api);
    expect(connection).toEqual([true, false]);
    // A new send over a run still in its outage clears it too.
    for (const delay of [1_000, 2_000, 4_000, 8_000]) {
      act(() => { registry.fail(); });
      act(() => { vi.advanceTimersByTime(delay); });
      await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    }
    act(() => { registry.fail(); });
    expect(connection).toEqual([true, false, true]);
    await started(api);
    expect(connection).toEqual([true, false, true, false]);
  });

  it("does not invent a failure when an outage precedes the first frame", async () => {
    okStart();
    const { api, history, Probe } = harness([userQuestion()]);
    render(<Probe />);
    await started(api);
    for (const delay of [1_000, 2_000, 4_000, 8_000, 30_000]) {
      act(() => { registry.fail(); });
      act(() => { vi.advanceTimersByTime(delay); });
      await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    }
    expect(api.current?.isStreaming).toBe(true);
    expect(history.current).toEqual([userQuestion()]);
    expect(registry.getOpen()[0]?.url).not.toContain("cursor");
  });

  it("spends a fresh budget after a delivered frame, not the one the last outage exhausted", async () => {
    okStart();
    const { api, history, errors, Probe } = harness();
    render(<Probe />);
    await started(api);

    for (const delay of [1_000, 2_000, 4_000, 8_000]) {
      act(() => {
        registry.fail();
        vi.advanceTimersByTime(delay);
      });
      // eslint-disable-next-line no-await-in-loop -- sequential by construction.
      await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    }

    act(() => {
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_llm_chunk", content: "recovered" }),
        "7",
      );
    });
    act(() => {
      registry.fail();
      vi.advanceTimersByTime(1_000);
    });

    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    expect(registry.getOpen()[0]?.url).toContain("cursor=7");
    expect(history.current[0]?.isStreaming).toBe(true);
    expect(errors).toEqual([]);
  });

  it("does not reconnect once the turn has finished", async () => {
    // The server closes a finished stream, which reaches the client as an
    // `error` event exactly like a drop. Retrying it would reopen a stream
    // with nothing left to send, four times, per completed answer.
    okStart();
    const { api, errors, Probe } = harness();
    render(<Probe />);
    await started(api);

    act(() => {
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "pipeline_finish" }),
        "9",
      );
      registry.fail();
      vi.advanceTimersByTime(600_000);
    });

    expect(registry.getSources()).toHaveLength(1);
    expect(errors).toEqual([]);
  });

  it("keeps streaming through a replay_reset instead of treating the pruned log as a failure", async () => {
    okStart();
    const { api, history, errors, Probe } = harness();
    render(<Probe />);
    await started(api);

    act(() => {
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_llm_chunk", content: "before " }),
        "3",
      );
      registry.fail();
      vi.advanceTimersByTime(1_000);
    });
    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));

    act(() => {
      // The resume landed past the retention window: frames between cursor 3
      // and 40 are gone for good.
      registry.emit(
        "execution.replay_reset",
        JSON.stringify({ reason: "progress_retention_window_elapsed" }),
        "40",
      );
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "agent_llm_chunk", content: "after" }),
        "41",
      );
      registry.emit(
        "execution.node_event",
        nodeEvent({ type: "pipeline_finish" }),
        "42",
      );
    });

    // A hole in the middle, and a turn that still completes — not an error,
    // and not a reconnect loop back onto the pruned cursor.
    expect(history.current[0]?.content).toBe("before after");
    expect(history.current[0]?.isStreaming).toBe(false);
    expect(errors).toEqual([]);
    expect(registry.getSources()).toHaveLength(2);
  });
});

describe("the send path starts a run exactly once", () => {
  it("never runs both transports for one question", async () => {
    // The whole point of `start` returning a boolean: the execution exists
    // server-side the moment the POST succeeds, so an additional chat_predict
    // would run the agent — and bill it — a second time.
    const posts = vi.fn();
    server.use(
      http.post(`${BASE}/elitea_core/messages/prompt_lib/00000007-0000-4000-8001-000000000000/uuid-1`, () => {
        posts();
        return HttpResponse.json({ task_id: "exec-1", events_url: EVENTS_URL });
      }),
    );
    const { api, Probe } = harness();
    render(<Probe />);

    let owned: boolean | undefined;
    await act(async () => {
      owned = await api.current?.start(START);
    });

    expect(owned).toBe(true);
    expect(posts).toHaveBeenCalledTimes(1);
  });
});

describe("the regeneration path owns its replacement stream", () => {
  it("uses the current contract and subscribes to the accepted execution", async () => {
    let requestUrl = "";
    let requestBody: unknown;
    server.use(
      http.post(
        `${BASE}/elitea_core/regenerate/prompt_lib/00000007-0000-4000-8001-000000000000/${RESPONSE_MESSAGE_ID}`,
        async ({ request }) => {
          requestUrl = request.url;
          requestBody = await request.json();
          return HttpResponse.json({
            task_id: "exec-1",
            events_url: EVENTS_URL,
            response_message_id: RESPONSE_MESSAGE_ID,
          });
        },
      ),
    );
    const { api, Probe } = harness();
    render(<Probe />);

    await act(async () => {
      await expect(
        api.current?.regenerate({
          projectId: '00000007-0000-4000-8001-000000000000',
          conversationUuid: "uuid-1",
          responseMessageId: RESPONSE_MESSAGE_ID,
          body: { message_id: RESPONSE_MESSAGE_ID },
        }),
      ).resolves.toBe(true);
    });

    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    expect(new URL(requestUrl).searchParams.get("execution_contract")).toBe(
      "agent.regenerate.v1",
    );
    expect(requestBody).toEqual({
      message_id: RESPONSE_MESSAGE_ID,
      time_zone: new Intl.DateTimeFormat().resolvedOptions().timeZone,
    });
    expect(registry.getOpen()[0]?.url).toContain(EVENTS_URL);
  });

  /**
   * The still-finalizing refusal, read off the REAL response rather than a
   * hand-built error.
   *
   * This is the only place in the app that can tell `retry-later` from every
   * other failure, and the distinction is not cosmetic: `no-transport` sends
   * the caller to the legacy REST trigger, which posts the same regeneration
   * WITHOUT an `execution_contract` and is answered 400 — so a widget-level
   * retry can only ever work if this classification happens here first.
   */
  it("reports the still-finalizing 409 as retry-later, not as an absent transport", async () => {
    server.use(
      http.post(
        `${BASE}/elitea_core/regenerate/prompt_lib/00000007-0000-4000-8001-000000000000/${RESPONSE_MESSAGE_ID}`,
        () =>
          HttpResponse.json(
            {
              error: "agent_regeneration_pending",
              message: "The previous agent response is still being finalized.",
              retryable: true,
            },
            { status: 409, headers: { "Retry-After": "1" } },
          ),
      ),
    );
    const { api, Probe } = harness();
    render(<Probe />);

    await act(async () => {
      await expect(
        api.current?.regenerateDetailed({
          projectId: '00000007-0000-4000-8001-000000000000',
          conversationUuid: "uuid-1",
          responseMessageId: RESPONSE_MESSAGE_ID,
          body: { message_id: RESPONSE_MESSAGE_ID },
        }),
      ).resolves.toEqual({ started: false, reason: "retry-later" });
    });

    // Refused ⇒ no run to watch. A subscription here would leave a stream open
    // for an execution the server never created.
    expect(registry.getOpen()).toHaveLength(0);
  });

  /**
   * The OTHER 409s on the same route state `retryable: false`
   * (`agent_hitl_already_resolved`, `agent_authorization_already_resolved`) —
   * repeating those never succeeds, so they are refusals to show, not retries.
   */
  it("does NOT read a non-retryable 409 as retry-later", async () => {
    server.use(
      http.post(
        `${BASE}/elitea_core/regenerate/prompt_lib/00000007-0000-4000-8001-000000000000/${RESPONSE_MESSAGE_ID}`,
        () =>
          HttpResponse.json(
            { error: "agent_hitl_already_resolved", retryable: false },
            { status: 409 },
          ),
      ),
    );
    const { api, Probe } = harness();
    render(<Probe />);

    await act(async () => {
      await expect(
        api.current?.regenerateDetailed({
          projectId: '00000007-0000-4000-8001-000000000000',
          conversationUuid: "uuid-1",
          responseMessageId: RESPONSE_MESSAGE_ID,
          body: { message_id: RESPONSE_MESSAGE_ID },
        }),
      ).resolves.toMatchObject({ started: false, reason: "rejected" });
    });
  });

  // Issue 3510 and #4030: every answer of the contract route is final, with
  // the notice it carries. The older trigger posts no contract and is
  // answered 400, so a fallback only hid the reason.
  it.each([
    ["a suspension's 409", 409, "suspended", { started: false, reason: "rejected", message: "An administrator stopped this agent.", blockedNotice: { kind: "suspended", reported: true } }],
    ["a 409 with another notice kind", 409, "guardrail", { started: false, reason: "rejected", message: "An administrator stopped this agent.", blockedNotice: { kind: "guardrail", reported: true } }],
    ["a 422 with a suspended notice", 422, "suspended", { started: false, reason: "rejected", message: "An administrator stopped this agent.", blockedNotice: { kind: "suspended", reported: true } }],
  ] as const)("reads %s on the regenerate route", async (_label, status, kind, expected) => {
    server.use(
      http.post(
        `${BASE}/elitea_core/regenerate/prompt_lib/00000007-0000-4000-8001-000000000000/${RESPONSE_MESSAGE_ID}`,
        () =>
          HttpResponse.json(
            { error: "An administrator stopped this agent.", code: "execution_suspended", message: "An administrator stopped this agent.", blocked_notice: { kind, reported: true } },
            { status },
          ),
      ),
    );
    const { api, Probe } = harness();
    render(<Probe />);

    await act(async () => {
      await expect(
        api.current?.regenerateDetailed({
          projectId: '00000007-0000-4000-8001-000000000000',
          conversationUuid: "uuid-1",
          responseMessageId: RESPONSE_MESSAGE_ID,
          body: { message_id: RESPONSE_MESSAGE_ID },
        }),
      ).resolves.toEqual(expected);
    });
  });

  // #4030: a plain refusal (the untyped 422 a deleted toolkit credential
  // used to raise) is the reason; it must not send the caller to the older
  // trigger, which answers 400 and left the card silent.
  it("reads a plain 422 refusal as rejected with its message", async () => {
    server.use(
      http.post(
        `${BASE}/elitea_core/regenerate/prompt_lib/00000007-0000-4000-8001-000000000000/${RESPONSE_MESSAGE_ID}`,
        () =>
          HttpResponse.json(
            { error: "unsupported_agent_execution", message: "This agent turn cannot start." },
            { status: 422 },
          ),
      ),
    );
    const { api, Probe } = harness();
    render(<Probe />);

    await act(async () => {
      await expect(
        api.current?.regenerateDetailed({
          projectId: '00000007-0000-4000-8001-000000000000',
          conversationUuid: "uuid-1",
          responseMessageId: RESPONSE_MESSAGE_ID,
          body: { message_id: RESPONSE_MESSAGE_ID },
        }),
      ).resolves.toMatchObject({ started: false, reason: "rejected" });
    });
    expect(registry.getOpen()).toHaveLength(0);
  });

  // Review: a bare gateway failure states no reason of the server's own, so
  // the older trigger is still tried.
  it("still falls back on a failure with no stated reason", async () => {
    server.use(
      http.post(
        `${BASE}/elitea_core/regenerate/prompt_lib/00000007-0000-4000-8001-000000000000/${RESPONSE_MESSAGE_ID}`,
        () => new HttpResponse("Bad gateway", { status: 502 }),
      ),
    );
    const { api, Probe } = harness();
    render(<Probe />);

    await act(async () => {
      await expect(
        api.current?.regenerateDetailed({
          projectId: '00000007-0000-4000-8001-000000000000',
          conversationUuid: "uuid-1",
          responseMessageId: RESPONSE_MESSAGE_ID,
          body: { message_id: RESPONSE_MESSAGE_ID },
        }),
      ).resolves.toEqual({ started: false, reason: "no-transport" });
    });
  });

  it("still falls back when the regenerate route is absent", async () => {
    server.use(
      http.post(
        `${BASE}/elitea_core/regenerate/prompt_lib/00000007-0000-4000-8001-000000000000/${RESPONSE_MESSAGE_ID}`,
        () => HttpResponse.json({ error: "not found" }, { status: 404 }),
      ),
    );
    const { api, Probe } = harness();
    render(<Probe />);

    await act(async () => {
      await expect(
        api.current?.regenerateDetailed({
          projectId: '00000007-0000-4000-8001-000000000000',
          conversationUuid: "uuid-1",
          responseMessageId: RESPONSE_MESSAGE_ID,
          body: { message_id: RESPONSE_MESSAGE_ID },
        }),
      ).resolves.toEqual({ started: false, reason: "no-transport" });
    });
  });
});

it('refreshes root occupancy on admission, root measurement and terminal failure', async () => {
  okStart();
  const { api, Probe, contextRefreshes } = harness();
  render(<Probe />);
  await started(api);
  expect(contextRefreshes).toEqual(['00000007-0000-4000-8001-000000000000']);
  await act(() => registry.emit('execution.node_event', nodeEvent({type:'agent_context_status', response_metadata:{model_scope:'agent', parent_agent_call_id:'child', context_status:{version:1,phase:'compacting'}}})));
  expect(contextRefreshes).toEqual(['00000007-0000-4000-8001-000000000000']);
  await act(() => registry.emit('execution.node_event', nodeEvent({type:'agent_context_status', response_metadata:{model_scope:'agent', context_status:{version:1,phase:'measured'}}})));
  expect(contextRefreshes).toEqual(['00000007-0000-4000-8001-000000000000','00000007-0000-4000-8001-000000000000']);
  await act(() => registry.emit('execution.failed', JSON.stringify({safe_message:'The runtime operation failed.'})));
  expect(contextRefreshes).toEqual(['00000007-0000-4000-8001-000000000000','00000007-0000-4000-8001-000000000000','00000007-0000-4000-8001-000000000000']);
});


describe("editor Test observer recovery", () => {
  const run = {
    response_message_id: RESPONSE_MESSAGE_ID,
    question_id: QUESTION_ID,
    execution_id: "exec-1",
    execution_generation: "generation-original",
    phase: "RUNNING" as const,
    state: "RUNNING",
    desired_state: "RUNNING",
    admitted_at: "2026-10-02T00:00:00Z",
    settled_at: null,
    input_reference: {
      bundle_id: "original",
      entry_id: "request",
      immutable_version: "v1",
      content_digest: "a".repeat(64),
    },
    can_control: true,
    events_url: EVENTS_URL,
  };
  it("attaches with zero admission and cancels only the original response", async () => {
    const starts = vi.fn();
    const stops = vi.fn();
    server.use(
      http.post(`${BASE}/elitea_core/messages/prompt_lib/00000007-0000-4000-8001-000000000000/uuid-1`, () => {
        starts();
        return HttpResponse.json({});
      }),
      http.delete(
        `${BASE}/elitea_core/task/prompt_lib/00000007-0000-4000-8001-000000000000/${RESPONSE_MESSAGE_ID}`,
        () => {
          stops();
          return new HttpResponse(null, { status: 204 });
        },
      ),
    );
    const hook = renderHook(() =>
      useChatStreamTransport({
        conversationUuid: "uuid-1",
        setChatHistory: () => {},
      }),
    );
    act(() =>
      expect(
        hook.result.current.attachExistingRun({
          conversationUuid: "uuid-1",
          projectId: '00000007-0000-4000-8001-000000000000',
          run,
        }),
      ).toBe(true),
    );
    expect(starts).not.toHaveBeenCalled();
    expect(registry.getOpen()).toHaveLength(1);
    act(() => hook.result.current.stop());
    await waitFor(() => expect(stops).toHaveBeenCalledTimes(1));
    hook.unmount();
    expect(registry.getOpen()).toHaveLength(0);
    expect(stops).toHaveBeenCalledTimes(1);
  });
  it("refuses stale, paused, foreign URL and unauthorized attachment without effects", () => {
    const hook = renderHook(() =>
      useChatStreamTransport({
        conversationUuid: "current",
        setChatHistory: () => {},
      }),
    );
    for (const target of [
      { conversationUuid: "stale", projectId: '00000007-0000-4000-8001-000000000000', run },
      {
        conversationUuid: "current",
        projectId: '00000007-0000-4000-8001-000000000000',
        run: { ...run, phase: "PAUSED" as const },
      },
      {
        conversationUuid: "current",
        projectId: '00000007-0000-4000-8001-000000000000',
        run: { ...run, can_control: false },
      },
      {
        conversationUuid: "current",
        projectId: '00000007-0000-4000-8001-000000000000',
        run: { ...run, events_url: "/api/v2/executions/00000008-0000-4000-8001-000000000000/foreign/events" },
      },
    ])
      act(() =>
        expect(hook.result.current.attachExistingRun(target)).toBe(false),
      );
    expect(registry.getSources()).toHaveLength(0);
  });
});

describe('reattach after a reload mid-turn (#6654)', () => {
  it('resets only the accepted replay and waits for the same generation final result', async () => {
    const generation = '5b9a0f4b-1bfd-4462-b96f-b7362db5b9bc';
    const seeded: ChatMessage = {
      ...pendingAssistant(), content: '...', taskId: 'exec-1', questionId: QUESTION_ID,
      toolActions: [{ id: 'seed-tool', name: 'search', status: 'complete' } as never],
    };
    const { api, history, Probe } = harness([userQuestion(), seeded]);
    render(<Probe />);
    act(() => {
      api.current?.reattach({ projectId: '00000007-0000-4000-8001-000000000000', conversationUuid: 'uuid-1', executionId: 'exec-1',
        responseMessageId: MESSAGE_ID, questionId: QUESTION_ID });
    });
    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    await act(() => registry.emit('execution.node_event', nodeEvent({ type: 'agent_start',
      execution_generation: generation, question_id: 'another-question' })));
    expect(history.current[1]).toBe(seeded);
    act(() => {
      registry.emit('execution.node_event', nodeEvent({ type: 'agent_start', execution_generation: generation }));
      registry.emit('execution.node_event', nodeEvent({ type: 'agent_llm_chunk', execution_generation: generation, content: 'partial answer' }));
      registry.emit('execution.node_event', nodeEvent({ type: 'full_message', execution_generation: 'e6c5c930-202b-4c09-b7ac-6d6de2b1c77c', content: 'stale answer' }));
      registry.emit('execution.node_event', nodeEvent({ type: 'pipeline_finish', execution_generation: generation }));
    });
    expect(history.current[1]).toMatchObject({ content: 'partial answer', executionGeneration: generation, questionId: QUESTION_ID });
    expect(history.current[1]?.toolActions ?? []).toHaveLength(0);
    expect(registry.getOpen()).toHaveLength(1);
    await act(() => registry.emit('execution.node_event', nodeEvent({ type: 'full_message', execution_generation: generation, content: 'authoritative answer' })));
    expect(history.current).toHaveLength(2);
    expect(history.current[1]).toMatchObject({ content: 'authoritative answer', isStreaming: false, questionId: QUESTION_ID });
    expect(registry.getOpen()).toHaveLength(0);
  });

  it('replays the seeded in-flight turn from cursor 0 into the same message, once', async () => {
    const seeded: ChatMessage = { ...pendingAssistant(), content: '...', taskId: 'exec-1', questionId: QUESTION_ID };
    const { api, history, Probe } = harness([userQuestion(), seeded]);
    render(<Probe />);

    let opened: boolean | undefined;
    act(() => {
      opened = api.current?.reattach({
        projectId: '00000007-0000-4000-8001-000000000000', conversationUuid: 'uuid-1', executionId: 'exec-1',
        responseMessageId: MESSAGE_ID, questionId: QUESTION_ID,
      });
    });
    expect(opened).toBe(true);
    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    // No cursor: the server replays the execution from its first frame.
    expect(registry.getOpen()[0]?.url).toBe(EVENTS_URL);
    // The seeded row stays as it was until the replay delivers a frame.
    expect(history.current[1]).toBe(seeded);

    act(() => {
      registry.emit('execution.node_event', nodeEvent({ type: 'agent_start' }));
      registry.emit('execution.node_event', nodeEvent({ type: 'agent_llm_chunk', content: 'MOCK: ' }));
      registry.emit('execution.node_event', nodeEvent({ type: 'agent_llm_chunk', content: 'final answer' }));
      registry.emit('execution.node_event', nodeEvent({ type: 'pipeline_finish', content: 'MOCK: final answer' }));
    });
    expect(history.current).toHaveLength(2);
    expect(history.current[1]?.content).toBe('MOCK: final answer');
    expect(history.current[1]?.isStreaming).toBe(false);
    expect(history.current[1]?.questionId).toBe(QUESTION_ID);
  });

  it('clears the seeded turn in the update that applies the first replayed frame', async () => {
    const seeded: ChatMessage = {
      ...pendingAssistant(), content: '...', taskId: 'exec-1', questionId: QUESTION_ID,
      toolActions: [{ id: 'seed-tool', name: 'search', status: 'complete' } as never],
    };
    const { api, history, Probe } = harness([userQuestion(), seeded]);
    render(<Probe />);
    act(() => {
      api.current?.reattach({ projectId: '00000007-0000-4000-8001-000000000000', conversationUuid: 'uuid-1', executionId: 'exec-1', responseMessageId: MESSAGE_ID });
    });
    await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
    act(() => {
      registry.emit('execution.node_event', nodeEvent({ type: 'agent_llm_chunk', content: 'answer' }));
    });
    await flushRaf();
    // Not "...answer", and the seeded tool row is not kept twice.
    expect(history.current[1]?.content).toBe('answer');
    expect(history.current[1]?.toolActions ?? []).toHaveLength(0);
  });

  it('gives up a reattach that fails before it opens, and leaves the seeded row', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      // A viewer without models.chat.messages.create gets 403 on the events
      // route: EventSource reports it only as an error, before any open.
      const seeded: ChatMessage = { ...pendingAssistant(), content: '...', taskId: 'exec-1', questionId: QUESTION_ID };
      const { api, history, Probe } = harness([userQuestion(), seeded]);
      render(<Probe />);
      act(() => {
        api.current?.reattach({ projectId: '00000007-0000-4000-8001-000000000000', conversationUuid: 'uuid-1', executionId: 'exec-1', responseMessageId: MESSAGE_ID });
      });
      await waitFor(() => expect(api.current?.isStreaming).toBe(true));
      await waitFor(() => expect(registry.getOpen()).toHaveLength(1));

      act(() => {
        registry.fail();
      });

      // The composer is released and nothing retries.
      await waitFor(() => expect(api.current?.isStreaming).toBe(false));
      await act(async () => {
        await vi.advanceTimersByTimeAsync(120_000);
      });
      expect(registry.getSources()).toHaveLength(1);
      expect(registry.getOpen()).toHaveLength(0);
      // Still the seed's own object, so the settled refetch may replace it.
      expect(history.current[1]).toBe(seeded);

      // Ownership is gone: a later reattach of a new turn is accepted.
      let opened: boolean | undefined;
      act(() => {
        opened = api.current?.reattach({ projectId: '00000007-0000-4000-8001-000000000000', conversationUuid: 'uuid-1', executionId: 'exec-1', responseMessageId: MESSAGE_ID });
      });
      expect(opened).toBe(true);
    } finally {
      vi.useRealTimers();
    }
  });

  it('keeps retrying a reattach whose stream opened before it dropped', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const seeded: ChatMessage = { ...pendingAssistant(), content: '...', taskId: 'exec-1' };
      const { api, Probe } = harness([userQuestion(), seeded]);
      render(<Probe />);
      act(() => {
        api.current?.reattach({ projectId: '00000007-0000-4000-8001-000000000000', conversationUuid: 'uuid-1', executionId: 'exec-1', responseMessageId: MESSAGE_ID });
      });
      await waitFor(() => expect(registry.getOpen()).toHaveLength(1));
      act(() => {
        registry.emit('open');
        registry.fail();
      });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(60_000);
      });
      expect(api.current?.isStreaming).toBe(true);
      expect(registry.getSources().length).toBeGreaterThan(1);
    } finally {
      vi.useRealTimers();
    }
  });

  it('refuses a malformed execution id without subscribing', () => {
    const { api, Probe } = harness([userQuestion(), { ...pendingAssistant(), taskId: '..' }]);
    render(<Probe />);
    let opened: boolean | undefined;
    act(() => {
      opened = api.current?.reattach({ projectId: '00000007-0000-4000-8001-000000000000', conversationUuid: 'uuid-1', executionId: '..', responseMessageId: MESSAGE_ID });
    });
    expect(opened).toBe(false);
    expect(registry.getSources()).toHaveLength(0);
    expect(api.current?.isStreaming).toBe(false);
  });

  it('opens nothing while this transport already owns a run', async () => {
    okStart();
    const { api, Probe } = harness();
    render(<Probe />);
    await started(api);
    let opened: boolean | undefined;
    act(() => {
      opened = api.current?.reattach({ projectId: '00000007-0000-4000-8001-000000000000', conversationUuid: 'uuid-1', executionId: 'exec-2', responseMessageId: 'other' });
    });
    expect(opened).toBe(false);
    expect(registry.getOpen()).toHaveLength(1);
  });
});

describe('requestAnimationFrame SSE delta batching and synchronous flush', () => {
  it('coalesces rapid agent_llm_chunk deltas in one frame into a single setChatHistory commit', async () => {
    okStart();
    let historyCommits = 0;
    const api: { current: UseChatStreamTransportResult | undefined } = { current: undefined };
    const history: { current: readonly ChatMessage[] } = { current: [pendingAssistant()] };

    function SpyProbe(): null {
      api.current = useChatStreamTransport({
        setChatHistory: (updater) => {
          historyCommits += 1;
          history.current = updater(history.current);
        },
        context: { name: 'Agent', now: () => '2026-08-13T00:00:00.000Z' },
      });
      return null;
    }

    render(<SpyProbe />);
    await started(api);

    act(() => {
      for (let i = 0; i < 20; i += 1) {
        registry.emit('execution.node_event', nodeEvent({ type: 'agent_llm_chunk', content: `t${i} ` }));
      }
    });

    // Not committed per-token yet; waiting for the animation frame.
    expect(historyCommits).toBe(0);
    expect(history.current[0]?.content).toBe('');

    await flushRaf();

    expect(historyCommits).toBe(1);
    expect(history.current[0]?.content).toBe(
      Array.from({ length: 20 }, (_, i) => `t${i} `).join(''),
    );
  });

  it('flushes buffered deltas synchronously on terminal pipeline_finish without losing tokens', async () => {
    okStart();
    const { api, history, Probe } = harness();
    render(<Probe />);
    await started(api);

    act(() => {
      registry.emit('execution.node_event', nodeEvent({ type: 'agent_llm_chunk', content: 'Hello ' }));
      registry.emit('execution.node_event', nodeEvent({ type: 'agent_llm_chunk', content: 'world' }));
      registry.emit('execution.node_event', nodeEvent({ type: 'pipeline_finish' }));
    });
    expect(history.current[0]?.content).toBe('Hello world');
    expect(history.current[0]?.isStreaming).toBe(false);
  });

  it('flushes buffered deltas synchronously on execution.failed before recording the failure', async () => {
    okStart();
    const { api, history, Probe } = harness();
    render(<Probe />);
    await started(api);

    act(() => {
      registry.emit('execution.node_event', nodeEvent({ type: 'agent_llm_chunk', content: 'partial-' }));
      registry.emit('execution.node_event', nodeEvent({ type: 'agent_llm_chunk', content: 'before-error' }));
      registry.emit('execution.failed', JSON.stringify({ code: 'INTERNAL', safe_message: 'stream failed' }));
    });
    expect(history.current[0]?.content).toBe('partial-before-error');
    expect(history.current[0]?.exception).toContain('stream failed');
  });

  it('discards queued conversation-A rAF deltas if conversationUuid switches to B before passive useEffect detach runs', async () => {
    okStart();
    const pendingCallbacks: FrameRequestCallback[] = [];
    const rafSpy = vi.spyOn(globalThis, 'requestAnimationFrame').mockImplementation((cb) => {
      pendingCallbacks.push(cb);
      return pendingCallbacks.length;
    });
    const cancelSpy = vi.spyOn(globalThis, 'cancelAnimationFrame').mockImplementation(() => undefined);

    try {
      const api: { current: UseChatStreamTransportResult | undefined } = { current: undefined };
      const first: { current: readonly ChatMessage[] } = { current: [pendingAssistant()] };
      const second: { current: readonly ChatMessage[] } = { current: [] };

      function RacingProbe({
        conversationUuid,
        target,
      }: {
        readonly conversationUuid: string;
        readonly target: { current: readonly ChatMessage[] };
      }): null {
        api.current = useChatStreamTransport({
          conversationUuid,
          setChatHistory: (updater) => {
            target.current = updater(target.current);
          },
          context: { name: 'Agent', now: () => '2026-08-13T00:00:00.000Z' },
        });
        // Runs synchronously after render commit and BEFORE passive useEffect detach():
        // simulates a queued rAF firing during the A -> B switch window.
        useLayoutEffect(() => {
          if (conversationUuid === 'uuid-2') {
            while (pendingCallbacks.length > 0) {
              pendingCallbacks.shift()?.(0);
            }
          }
        }, [conversationUuid]);
        return null;
      }

      const { rerender } = render(<RacingProbe conversationUuid="uuid-1" target={first} />);
      await started(api);

      act(() => {
        registry.emit('execution.node_event', nodeEvent({ type: 'agent_llm_chunk', content: 'stale-from-A' }));
      });
      expect(pendingCallbacks).toHaveLength(1);
      expect(first.current[0]?.content).toBe('');

      rerender(<RacingProbe conversationUuid="uuid-2" target={second} />);

      expect(second.current).toEqual([]);
      expect(first.current[0]?.content).toBe('');
      expect(registry.getOpen()).toHaveLength(0);
    } finally {
      rafSpy.mockRestore();
      cancelSpy.mockRestore();
    }
  });
});
