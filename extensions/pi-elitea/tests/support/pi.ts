/**
 * A stand-in for Pi: it records what the extension registers and keeps the
 * session entries as Pi's session file does (types.d.ts and session-manager.d.ts
 * of @earendil-works/pi-coding-agent). Dialogs answer from `answers`; a dialog
 * without a planned answer fails the test instead of choosing something.
 */
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { TOKEN } from "./elitea.ts";

export interface ToolResult {
  content: { type: string; text: string }[];
  details: Record<string, unknown>;
  isError?: boolean;
}
interface ToolDef {
  name: string;
  execute: (id: string, params: Record<string, unknown>, signal: AbortSignal | undefined, onUpdate: unknown, ctx: unknown) => Promise<ToolResult>;
}
interface CommandDef {
  handler: (args: string, ctx: unknown) => Promise<void>;
  getArgumentCompletions?: (prefix: string) => Array<{ value: string; label: string }> | null;
}
export interface Entry {
  type: "custom" | "custom_message";
  customType: string;
  data?: unknown;
  content?: string;
  details?: unknown;
}
export interface Dialog {
  kind: "select" | "input" | "editor" | "confirm";
  title: string;
  options?: string[];
  prefill?: string;
}
type Answer = string | undefined | ((dialog: Dialog) => string | undefined | Promise<string | undefined>);

export interface FakePi {
  pi: never;
  ctx: never;
  tools: Map<string, ToolDef>;
  commands: Map<string, CommandDef>;
  entries: Entry[];
  sent: Array<{ message: { customType: string; content: string; details: Record<string, unknown> }; options: Record<string, unknown> }>;
  notes: string[];
  status: Map<string, string | undefined>;
  mcp: string[];
  dialogs: Dialog[];
  answers: Answer[];
  token: string | null;
  call(name: string, params?: Record<string, unknown>, signal?: AbortSignal): Promise<ToolResult>;
  run(name: string, args?: string): Promise<string>;
  /** Runs the handlers of an event; returns the first result that a handler gave. */
  emit(event: string, payload?: unknown): Promise<unknown>;
  flags: Map<string, boolean | string>;
  reloads: number;
}

export function makePi(options: { hasUI?: boolean; entries?: Entry[]; cwd?: string; trusted?: boolean; flags?: Record<string, string> } = {}): FakePi {
  const handlers = new Map<string, Array<(event: unknown, ctx: unknown) => unknown>>();
  const entries = options.entries ?? [];
  const self: Partial<FakePi> = {
    tools: new Map(), commands: new Map(), entries, sent: [], notes: [], status: new Map(), mcp: [], dialogs: [], answers: [], token: TOKEN, flags: new Map(Object.entries(options.flags ?? {})), reloads: 0,
  };
  const fake = self as FakePi;
  const ask = async (dialog: Dialog, signal?: AbortSignal) => {
    fake.dialogs.push(dialog);
    if (fake.answers.length === 0) throw new Error(`unplanned dialog: ${dialog.title}`);
    const answer = fake.answers.shift();
    if (signal?.aborted) return undefined;
    return typeof answer === "function" ? answer(dialog) : answer;
  };
  fake.pi = {
    on(event: string, handler: (event: unknown, ctx: unknown) => unknown) {
      handlers.set(event, [...(handlers.get(event) ?? []), handler]);
      return () => {};
    },
    registerCommand: (name: string, def: CommandDef) => { fake.commands.set(name, def); },
    registerTool: (def: ToolDef) => { fake.tools.set(def.name, def); },
    registerFlag: () => {},
    getFlag: (name: string) => fake.flags.get(name),
    registerMcpServer: (_name: string, server: { url: string }) => { fake.mcp.push(server.url); },
    unregisterMcpServer: () => { fake.mcp.push("(unregistered)"); },
    registerMessageRenderer: () => {},
    appendEntry: (customType: string, data: unknown) => { entries.push({ type: "custom", customType, data: structuredClone(data) }); },
    sendMessage: (message: FakePi["sent"][number]["message"], sendOptions: Record<string, unknown>) => {
      fake.sent.push({ message, options: sendOptions });
      entries.push({ type: "custom_message", customType: message.customType, content: message.content, details: structuredClone(message.details) });
    },
  } as never;
  fake.ctx = {
    hasUI: options.hasUI ?? true,
    mode: options.hasUI === false ? "print" : "tui",
    cwd: options.cwd ?? tmpdir(),
    isProjectTrusted: () => options.trusted ?? true,
    reload: async () => { fake.reloads++; },
    signal: undefined,
    isIdle: () => true,
    sessionManager: { getEntries: () => entries, getBranch: () => entries },
    modelRegistry: { getApiKeyForProvider: async () => fake.token },
    ui: {
      notify: (text: string) => { fake.notes.push(text); },
      setStatus: (key: string, text: string | undefined) => { fake.status.set(key, text); },
      select: (title: string, choices: string[], o?: { signal?: AbortSignal }) => ask({ kind: "select", title, options: choices }, o?.signal),
      input: (title: string, _placeholder?: string, o?: { signal?: AbortSignal }) => ask({ kind: "input", title }, o?.signal),
      editor: (title: string, prefill?: string) => ask({ kind: "editor", title, prefill }),
      confirm: async (title: string, message: string) => (await ask({ kind: "confirm", title: `${title}\n${message}` })) === "yes",
    },
  } as never;
  fake.call = async (name, params = {}, signal) => {
    const tool = fake.tools.get(name);
    if (!tool) throw new Error(`tool ${name} is not registered`);
    return tool.execute("call-1", params, signal, undefined, fake.ctx);
  };
  fake.run = async (name, args = "") => {
    const command = fake.commands.get(name);
    if (!command) throw new Error(`command ${name} is not registered`);
    await command.handler(args, fake.ctx);
    return fake.notes.at(-1) ?? "";
  };
  fake.emit = async (event, payload = {}) => {
    let first: unknown;
    for (const handler of handlers.get(event) ?? []) {
      const result = await handler(payload, fake.ctx);
      if (first === undefined && result !== undefined) first = result;
    }
    return first;
  };
  return fake;
}

const ENV = ["ELITEA_ORIGIN", "ELITEA_API_KEY"] as const;

/** An agent directory for `origin`, with the environment that could override it cleared. */
export async function withAgentDir(origin: string | null, body: (dir: string) => Promise<void>): Promise<void> {
  const saved = ENV.map((key) => process.env[key]);
  for (const key of ENV) delete process.env[key];
  const dir = await mkdtemp(join(tmpdir(), "pi-elitea-test-"));
  if (origin !== null) await writeFile(join(dir, "models.json"), JSON.stringify({ providers: { elitea: { baseUrl: `${origin}/llm/v1` } } }));
  try {
    await body(dir);
  } finally {
    ENV.forEach((key, i) => { if (saved[i] === undefined) delete process.env[key]; else process.env[key] = saved[i]; });
    await rm(dir, { recursive: true, force: true });
  }
}

/** Wait until `check` holds; fails after two seconds. */
export async function until(check: () => boolean, what = "condition"): Promise<void> {
  for (let i = 0; i < 400; i++) {
    if (check()) return;
    await new Promise((resolve) => setTimeout(resolve, 5));
  }
  throw new Error(`timed out waiting for ${what}`);
}
