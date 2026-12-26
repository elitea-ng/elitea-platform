/**
 * The two routes of the plan and the apply (ADR-0070 decision 3), as the rest
 * of the command line sees them. The wire shape is read here and nowhere else:
 * a change of the contract is a change of this file and of the fake deployment.
 *
 * The CLI sends the bytes of a file and takes the server's reading of it. It
 * never looks inside a file, so it needs no parser and has no second set of rules.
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
}

/** A webhook or a schedule that runs the target version. Never a secret or an address. */
export interface LiveBinding {
  kind: string;
  state?: string;
  /** A webhook holding a grant of "run without asking". `--allow-live` is refused for this version. */
  granted: boolean;
}

export interface FilePlan {
  action: "create" | "update" | "noop";
  key: string | null;
  derived: boolean;
  adoptNeeded: boolean;
  changes: Change[];
  problems: Issue[];
  warnings: Issue[];
  /** What a write must name as `expected_revision`; null for a file that creates. */
  revision: string | number | null;
  /** Keys of the agents or pipelines this file attaches; they are written first. */
  dependsOn: string[];
  /** What was changed on the server after the last apply, path by path. */
  outside: Change[];
  live: LiveBinding[];
  /** The plan says that `--allow-live` would be used (or refused) for this file. */
  allowLive: "not_needed" | "used" | "refused" | "needed";
}

export interface Applied {
  action: "create" | "update" | "noop";
  key: string | null;
  revision: string | number | null;
}

// TODO(contract 4563/4565): paths and field names follow the ADR text until the contract commit lands.
const base = (project: string): string => `/projects/${project}/agent_files`;
const MEDIA = { md: "text/markdown", zip: "application/zip" } as const;

const text = (value: unknown, max = 300): string => safeLine(typeof value === "string" ? value : "", max);
const record = (value: unknown): Record<string, unknown> => (value !== null && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : {});
const list = (value: unknown): unknown[] => (Array.isArray(value) ? value : []);

function issues(value: unknown): Issue[] {
  return list(value).map((item) => {
    if (typeof item === "string") return { code: "problem", message: text(item) };
    const o = record(item);
    return { code: text(o.code, 80) || "problem", message: text(o.message ?? o.msg ?? o.reason) || text(o.code, 80), ...(typeof o.path === "string" ? { path: text(o.path, 200) } : {}) };
  });
}

function changes(value: unknown): Change[] {
  return list(value).map((item) => {
    const o = record(item);
    return { path: text(o.path, 200), before: o.before, after: o.after };
  });
}

export function readPlan(raw: unknown): FilePlan {
  const o = record(raw);
  const action = o.action === "create" || o.action === "update" || o.action === "noop" ? o.action : "noop";
  const revision = typeof o.current_revision === "string" || typeof o.current_revision === "number" ? o.current_revision : null;
  const allow = o.allow_live === "used" || o.allow_live === "refused" || o.allow_live === "needed" ? o.allow_live : "not_needed";
  return {
    action,
    key: typeof o.key === "string" && o.key !== "" ? o.key : null,
    derived: o.key_derived === true,
    adoptNeeded: o.adopt_needed === true,
    changes: changes(o.changes),
    problems: issues(o.problems),
    warnings: issues(o.warnings),
    revision,
    dependsOn: list(o.depends_on).filter((k): k is string => typeof k === "string"),
    outside: changes(o.changed_outside_git),
    live: list(o.live_bindings).map((b) => ({ kind: text(record(b).kind, 40), state: text(record(b).state, 40) || undefined, granted: record(b).granted === true })),
    allowLive: allow,
  };
}

/** Asks the server what a file would do. Writes nothing. */
export async function planFile(api: ApiClient, project: string, file: AgentFile, options: { allowLive: boolean; signal?: AbortSignal }): Promise<FilePlan> {
  const response = await api.raw(`${base(project)}:plan${options.allowLive ? "?allow_live=true" : ""}`, {
    method: "POST",
    headers: { "content-type": MEDIA[file.kind], accept: "application/json" },
    body: new Uint8Array(file.bytes),
    ...(options.signal ? { signal: options.signal } : {}),
  });
  return readPlan(await response.json());
}

export interface ApplyRequest {
  expectedRevision: string | number | null;
  adopt: boolean;
  force: boolean;
  /** Sent only when the person passed `--allow-live`; never anything else. */
  allowLive: boolean;
}

/** Writes one file as a draft. A refusal of the server (409, 422) is a `Refused`, with the server's own code. */
export async function applyFile(api: ApiClient, project: string, file: AgentFile, request: ApplyRequest, signal?: AbortSignal): Promise<Applied> {
  const query = new URLSearchParams();
  if (request.expectedRevision !== null) query.set("expected_revision", String(request.expectedRevision));
  if (request.adopt) query.set("adopt", "true");
  if (request.force) query.set("force", "true");
  if (request.allowLive) query.set("allow_live", "true");
  try {
    const response = await api.raw(`${base(project)}:apply${query.size ? `?${query}` : ""}`, {
      method: "POST",
      headers: { "content-type": MEDIA[file.kind], accept: "application/json" },
      body: new Uint8Array(file.bytes),
      ...(signal ? { signal } : {}),
    });
    const o = record(await response.json());
    const action = o.action === "create" || o.action === "update" ? o.action : "noop";
    return { action, key: typeof o.key === "string" ? o.key : null, revision: typeof o.revision === "string" || typeof o.revision === "number" ? o.revision : null };
  } catch (error) {
    if (error instanceof ApiError && error.kind === "conflict") throw new Refused(refusalText(error));
    throw error;
  }
}

/** The server's refusal as one sentence: its code and its message, both made safe. */
export function refusalText(error: ApiError): string {
  const body = (() => {
    try { return record(JSON.parse(error.body ?? "")); } catch { return {}; }
  })();
  const message = text(body.message, 400) || text(error.message, 400);
  const code = error.code ? text(error.code, 60) : "";
  const named = list(body.paths).filter((p): p is string => typeof p === "string").slice(0, 10).map((p) => text(p, 120));
  return `${code ? `${code}: ` : ""}${message}${named.length ? ` (${named.join(", ")})` : ""}`;
}
