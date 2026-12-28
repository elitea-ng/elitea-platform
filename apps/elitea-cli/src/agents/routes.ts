/**
 * The plan and the apply of an agent file (ADR-0070), as the rest of the
 * command line sees them. The wire shape is read here and nowhere else.
 *
 * The routes are `planAgentFile` and `applyAgentFile` of `v2.yaml`. The command
 * line sends the bytes of a file (base64, inside the JSON of the request) and takes
 * the server's reading of it. It never looks inside a file, so it needs no
 * parser and has no second set of rules.
 */
import { ApiError, type ApiClient } from "../core/api.ts";
import { safeLine } from "../core/safe-text.ts";
import { Refused } from "../failure.ts";
import type { AgentFile } from "./files.ts";

export interface Change {
  path: string;
  before: unknown;
  after: unknown;
}

export interface Issue {
  code: string;
  message: string;
  path?: string;
  /** What the problem is about: names that exist, tags, paths of a secret (never a value). */
  names?: string[];
  /** For `drift`: the paths that changed on the server. */
  paths?: string[];
  /** For `live_binding`: what runs the version. */
  bindings?: LiveBinding[];
  /** For `live_binding`: why `--allow-live` cannot lift it. */
  reason?: string;
}

/** A webhook or a schedule that runs the target version. Never a secret or an address. */
export interface LiveBinding {
  kind: string;
  state: string;
  name: string;
  /** A webhook holding a grant of "run without asking". */
  grant: boolean;
}

export interface FilePlan {
  action: "create" | "update" | "noop";
  key: string | null;
  name: string;
  version: string;
  agentType: string;
  riskTier: string;
  derived: boolean;
  /** Apply would write the key to an agent that has none. */
  adopts: boolean;
  changes: Change[];
  problems: Issue[];
  warnings: Issue[];
  bindings: LiveBinding[];
  /** What a write must name as `expected_revision`; null for a new version. */
  revision: number | null;
  changedOutsideGit: boolean;
  /** Names of the agents and pipelines this file attaches (`depends_on`): their files are written first. */
  dependsOn: string[];
  /** `--allow-live` was asked for, and would work here. */
  allowLive: { requested: boolean; permitted: boolean };
}

export interface Applied {
  action: "created" | "updated" | "noop";
  key: string | null;
  version: string;
  revision: number | null;
}

/** The three options a plan and an apply both take. Each is on only when the person passed it. */
export interface Flags {
  adopt: boolean;
  force: boolean;
  allowLive: boolean;
}

const PLAN = "/elitea_core/agent_file_plan/prompt_lib";
const APPLY = "/elitea_core/agent_file_apply/prompt_lib";

const text = (value: unknown, max = 400): string => safeLine(typeof value === "string" ? value : "", max);
const record = (value: unknown): Record<string, unknown> => (value !== null && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : {});
const list = (value: unknown): unknown[] => (Array.isArray(value) ? value : []);
const strings = (value: unknown): string[] => list(value).filter((v): v is string => typeof v === "string").map((v) => text(v, 120));

function bindings(value: unknown): LiveBinding[] {
  return list(value).map((item) => {
    const o = record(item);
    return { kind: text(o.kind, 40), state: text(o.state, 40), name: text(o.name, 80), grant: o.grant === true };
  });
}

function issues(value: unknown): Issue[] {
  return list(value).map((item) => {
    const o = record(item);
    const issue: Issue = { code: text(o.code, 80) || "problem", message: text(o.message) || text(o.code, 80) };
    if (typeof o.path === "string" && o.path !== "") issue.path = text(o.path, 200);
    if (Array.isArray(o.names)) issue.names = strings(o.names);
    if (Array.isArray(o.paths)) issue.paths = strings(o.paths);
    if (Array.isArray(o.bindings)) issue.bindings = bindings(o.bindings);
    if (typeof o.reason === "string") issue.reason = text(o.reason, 40);
    return issue;
  });
}

const changes = (value: unknown): Change[] => list(value).map((item) => {
  const o = record(item);
  return { path: text(o.path, 200), before: o.before, after: o.after };
});

export function readPlan(raw: unknown): FilePlan {
  const o = record(raw);
  const action = o.action === "create" || o.action === "update" ? o.action : "noop";
  const warnings = issues(o.warnings);
  const allow = record(o.allow_live);
  return {
    action,
    key: typeof o.key === "string" && o.key !== "" ? o.key : null,
    name: text(o.name, 120),
    version: text(o.version, 80) || "base",
    agentType: text(o.agent_type, 20),
    riskTier: text(o.risk_tier, 20),
    derived: warnings.some((w) => w.code === "key_derived"),
    adopts: o.adopt === true,
    changes: changes(o.changes),
    problems: issues(o.problems),
    warnings,
    bindings: bindings(o.bindings),
    revision: typeof o.current_revision === "number" ? o.current_revision : null,
    changedOutsideGit: o.changed_outside_git === true,
    dependsOn: list(o.depends_on).map((d) => text(record(d).name, 120)).filter((n) => n !== ""),
    allowLive: { requested: allow.requested === true, permitted: allow.permitted === true },
  };
}

function body(file: AgentFile, flags: Flags, extra: Record<string, unknown> = {}): Record<string, unknown> {
  // An option goes on the wire only when it is on: the server's default is off.
  return {
    file: { name: file.path.split("/").at(-1), content_base64: file.bytes.toString("base64") },
    ...(flags.adopt ? { adopt: true } : {}),
    ...(flags.force ? { force: true } : {}),
    ...(flags.allowLive ? { allow_live: true } : {}),
    ...extra,
  };
}

/** Asks the server what a file would do. Writes nothing. */
export async function planFile(api: ApiClient, project: string, file: AgentFile, flags: Flags, signal?: AbortSignal): Promise<FilePlan> {
  try {
    return readPlan(await api.post(`${PLAN}/${project}`, body(file, flags), { ...(signal ? { signal } : {}), timeoutMs: 60_000 }));
  } catch (error) {
    throw asRefusal(error);
  }
}

/** Writes one file as a draft. */
export async function applyFile(api: ApiClient, project: string, file: AgentFile, flags: Flags, expectedRevision: number | null, signal?: AbortSignal): Promise<Applied> {
  try {
    const o = record(await api.post(`${APPLY}/${project}`, body(file, flags, expectedRevision === null ? {} : { expected_revision: expectedRevision }), { ...(signal ? { signal } : {}), timeoutMs: 60_000 }));
    const action = o.action === "created" || o.action === "updated" ? o.action : "noop";
    return { action, key: typeof o.key === "string" ? o.key : null, version: text(o.version, 80), revision: typeof o.revision === "number" ? o.revision : null };
  } catch (error) {
    throw asRefusal(error);
  }
}

/** The refusal of the server (`AgentFileRefusal`: the first problem in `error`, every problem in `problems`). */
export class PlanRefused extends Refused {
  constructor(message: readonly string[] | string, readonly problems: Issue[]) {
    super(Array.isArray(message) ? message.join(" ") : (message as string));
    this.name = "PlanRefused";
  }
}

/** A refusal with a body that names a code is a `PlanRefused` (exit 7); anything else (a bad key, a busy server) stays what it is. */
function asRefusal(error: unknown): unknown {
  if (!(error instanceof ApiError)) return error;
  if (error.kind === "unauthenticated" || error.kind === "upgrade-required" || error.kind === "rate-limit" || error.kind === "server" || error.kind === "transport") return error;
  let parsed: Record<string, unknown>;
  try { parsed = record(JSON.parse(error.body ?? "")); } catch { return error; }
  if (typeof parsed.code !== "string") return error;
  const problems = issues(parsed.problems);
  return new PlanRefused(refusalText(parsed, problems), problems);
}

/** One sentence for a refusal: the code, the server's sentence, and what it names (paths, names, kinds of bindings). */
export function refusalText(parsed: Record<string, unknown>, problems: Issue[]): string {
  const first = problems[0];
  const detail = [
    ...(first?.paths ?? []).slice(0, 10),
    ...(first?.names ?? []).slice(0, 10),
    ...(first?.bindings ?? []).slice(0, 5).map((b) => `${b.kind} ${b.state}`.trim()),
  ];
  const code = text(parsed.code, 60);
  const message = text(parsed.error, 400) || first?.message || "";
  return `${code}: ${message}${detail.length ? ` (${detail.join(", ")})` : ""}`;
}
