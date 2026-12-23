/**
 * What a paused turn waits for, read from a pause frame's `response_metadata`
 * or from the paused answer's `metadata` in the transcript (the same keys).
 * Pure; no network, no Pi. Every string in here is untrusted text.
 */

export interface Interrupt {
  interruptId: string;
  toolCallId: string | null;
  message: string | null;
  /** The actions the server offers; nothing else may be sent. */
  actions: string[];
  guardrailType: string | null;
  actionLabel: string | null;
  policyMessage: string | null;
  nodeName: string | null;
  toolName: string | null;
  toolkitName: string | null;
  toolkitType: string | null;
  /** The arguments as JSON text, or null when the pause names none. */
  toolArgs: string | null;
  questions: unknown[];
  /** The sub-agent that raised it, when it is not the asked agent. */
  parentAgentName: string | null;
  childThreadId: string | null;
}

export interface AuthRequest {
  requestId: string;
  toolCallId: string | null;
  toolName: string | null;
  toolkitName: string | null;
  serverUrl: string | null;
  /** The authorization server's sign-in endpoint, when the server names one. */
  authorizationEndpoint: string | null;
}

export type Pause =
  | { kind: "approval"; interrupts: Interrupt[]; threadId: string | null }
  | { kind: "sign_in"; requests: AuthRequest[]; threadId: string | null }
  /** Per-card pauses kept on the interrupt ledger (parallel branches, waits for CI). */
  | { kind: "cards" }
  /** The answer stopped at the model's output limit. Not a wait: the answer stands, and a person may continue it. */
  | { kind: "output_limit" }
  /** A pause this version cannot read; only the web app can answer it. */
  | { kind: "unknown" };

export function asRecord(value: unknown): Record<string, unknown> | null {
  return value !== null && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : null;
}

export function asString(value: unknown): string | null {
  return typeof value === "string" && value.trim() !== "" ? value : null;
}

const strings = (value: unknown): string[] =>
  Array.isArray(value) ? value.filter((v): v is string => typeof v === "string" && v !== "").slice(0, 16) : [];

/** A fan-out child's pause: its siblings keep streaming, so it does not end the turn. */
export function isFanoutChild(metadata: Record<string, unknown>): boolean {
  const inner = asRecord(metadata.metadata);
  return asString(inner?.parent_agent_name) !== null && asString(inner?.child_thread_id) !== null;
}

function parseInterrupt(raw: unknown, fallback: Record<string, unknown> = {}): Interrupt | null {
  const record = asRecord(raw);
  if (!record) return null;
  const get = (key: string) => record[key] ?? fallback[key];
  const interruptId = asString(get("interrupt_id"));
  const actions = strings(get("available_actions"));
  // Without an id the server cannot be told WHICH request is decided, and two requests look the same.
  if (interruptId === null) return null;
  const args = get("tool_args");
  const inner = asRecord(record.metadata);
  return {
    interruptId,
    toolCallId: asString(get("tool_call_id")),
    message: asString(get("message")),
    actions,
    guardrailType: asString(get("guardrail_type")),
    actionLabel: asString(get("action_label")),
    policyMessage: asString(get("policy_message")),
    nodeName: asString(get("node_name")),
    toolName: asString(get("tool_name")),
    toolkitName: asString(get("toolkit_name")),
    toolkitType: asString(get("toolkit_type")),
    toolArgs: args === undefined || args === null ? null : JSON.stringify(args, null, 2),
    questions: Array.isArray(get("questions")) ? (get("questions") as unknown[]).slice(0, 20) : [],
    parentAgentName: asString(record.parent_agent_name) ?? asString(inner?.parent_agent_name),
    childThreadId: asString(record.child_thread_id) ?? asString(inner?.child_thread_id),
  };
}

function parseAuthRequest(raw: unknown): AuthRequest | null {
  const record = asRecord(raw);
  if (!record) return null;
  const requestId = asString(record.authorization_request_id) ?? asString(record.interrupt_id) ??
    asString(record.tool_run_id) ?? asString(record.tool_call_id);
  if (requestId === null) return null;
  const server = asRecord(asRecord(record.resource_metadata)?.oauth_authorization_server);
  return {
    requestId,
    toolCallId: asString(record.tool_call_id),
    toolName: asString(record.tool_name),
    toolkitName: asString(record.toolkit_name),
    serverUrl: asString(record.server_url),
    authorizationEndpoint: asString(server?.authorization_endpoint),
  };
}

/** The pause `metadata` describes, or null when it describes none. */
export function parsePause(metadata: Record<string, unknown>): Pause | null {
  const threadId = asString(metadata.thread_id) ?? asString(metadata.root_thread_id);
  if (asRecord(metadata.fanout_parked_v1)) return { kind: "cards" };
  const many = Array.isArray(metadata.hitl_interrupts) ? metadata.hitl_interrupts : [];
  if (Array.isArray(metadata.authorization_requests) && metadata.authorization_requests.length > 0) {
    // One continuation answers approvals or sign-ins, not both.
    if (many.length > 0) return { kind: "unknown" };
    const requests = metadata.authorization_requests.map(parseAuthRequest);
    // A request that cannot be named cannot be answered: do not answer a part of the set.
    if (requests.some((r) => r === null)) return { kind: "unknown" };
    return { kind: "sign_in", requests: requests as AuthRequest[], threadId };
  }
  if (many.length === 0 && !asRecord(metadata.hitl_interrupt)) return null;
  const parsed = many.length > 0
    ? many.map((raw) => parseInterrupt(raw))
    : [parseInterrupt(metadata.hitl_interrupt, metadata)];
  if (parsed.some((i) => i === null)) return { kind: "unknown" };
  const unique = new Map<string, Interrupt>();
  for (const interrupt of parsed as Interrupt[]) {
    const same = unique.get(interrupt.interruptId);
    // Two different requests under one id: the person would see one and decide both.
    if (same && JSON.stringify(same) !== JSON.stringify(interrupt)) return { kind: "unknown" };
    unique.set(interrupt.interruptId, interrupt);
  }
  const interrupts = [...unique.values()];
  if (interrupts.some((i) => i.guardrailType === "external_condition")) return { kind: "cards" };
  return { kind: "approval", interrupts, threadId };
}

/** One stable name for a pause, so that the same pause is reported or asked once. */
export function pauseKey(pause: Pause): string {
  if (pause.kind === "approval") return `approval:${pause.interrupts.map((i) => i.interruptId).join(",")}`;
  if (pause.kind === "sign_in") return `sign_in:${pause.requests.map((r) => r.requestId).join(",")}`;
  return pause.kind;
}
