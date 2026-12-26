/**
 * The plan and apply routes of a fake deployment. It stands in for the server's
 * answers, not for its rules (those are the server's own tests): each entity has
 * a stored text, and a test sets what the server would refuse or report.
 *
 * TODO(contract 4563/4565): the paths and fields follow src/agents/routes.ts and
 * change with it when the contract commit is known.
 */
import { createHash } from "node:crypto";
import type { Deployment } from "./deployment.ts";
import { json } from "./stub.ts";
import { PROJECT } from "./ids.ts";
import { TOKEN } from "../../../../extensions/pi-elitea/tests/support/elitea.ts";

export interface Entity {
  key: string;
  revision: number;
  digest: string;
  /** What the last apply wrote; a revision beyond it is a change outside Git. */
  appliedRevision: number;
}

export interface Refusal {
  status: number;
  code: string;
  message: string;
  paths?: string[];
}

export interface AgentFilesState {
  entities: Map<string, Entity>;
  /** Refuses the apply of this key. */
  refuse: Map<string, Refusal>;
  /** Problems the plan reports for this key. */
  problems: Map<string, Array<{ code: string; message: string; path?: string }>>;
  dependsOn: Map<string, string[]>;
  /** Keys with an agent of the same name and no key: the plan says `adopt_needed`. */
  adoptNeeded: Set<string>;
  live: Map<string, Array<{ kind: string; state?: string; granted?: boolean }>>;
  outside: Map<string, Array<{ path: string; before: unknown; after: unknown }>>;
  plans: Array<{ key: string; query: Record<string, string> }>;
  applies: Array<{ key: string; query: Record<string, string>; contentType: string }>;
  /** Fail the apply of this key with a dropped connection. */
  drop: Set<string>;
  methods: string[];
}

export const keyOf = (bytes: Buffer): string => /^key:\s*(\S+)$/m.exec(bytes.toString("utf8"))?.[1] ?? "";
const digestOf = (bytes: Buffer): string => createHash("sha256").update(bytes).digest("hex");

export function serveAgentFiles(d: Deployment): AgentFilesState {
  const state: AgentFilesState = {
    entities: new Map(), refuse: new Map(), problems: new Map(), dependsOn: new Map(), adoptNeeded: new Set(), live: new Map(), outside: new Map(),
    plans: [], applies: [], drop: new Set(), methods: [],
  };
  const inner = d.intercept;
  d.intercept = async (req, res) => {
    if (await inner?.(req, res)) return true;
    const url = new URL(req.url, "http://x");
    const match = new RegExp(`^/api/v2/projects/${PROJECT}/agent_files:(plan|apply)$`).exec(url.pathname);
    if (url.pathname.startsWith("/api/v2/projects/") || url.pathname.includes("agent_files")) state.methods.push(req.method);
    if (!match) return false;
    if (req.headers.authorization !== `Bearer ${TOKEN}`) {
      json(res, 401, { error: { message: "missing authorization header", type: "authentication_error", code: "no_credential" } });
      return true;
    }
    const query = Object.fromEntries(url.searchParams);
    const contentType = String(req.headers["content-type"] ?? "");
    const key = keyOf(req.raw);
    const stored = state.entities.get(key);
    if (match[1] === "plan") {
      state.plans.push({ key, query });
      const problems = state.problems.get(key) ?? [];
      const digest = digestOf(req.raw);
      const action = !stored ? "create" : stored.digest === digest ? "noop" : "update";
      json(res, 200, {
        action, key, key_derived: false, adopt_needed: state.adoptNeeded.has(key), problems,
        warnings: [], current_revision: stored?.revision ?? null, depends_on: state.dependsOn.get(key) ?? [],
        changes: action === "update" ? [{ path: "instructions", before: "old", after: "new" }] : action === "create" ? [{ path: "name", after: key }] : [],
        changed_outside_git: stored && stored.revision > stored.appliedRevision ? (state.outside.get(key) ?? [{ path: "instructions", before: "a", after: "b" }]) : [],
        live_bindings: state.live.get(key) ?? [],
        allow_live: query.allow_live === "true" && (state.live.get(key)?.length ?? 0) > 0 ? "used" : (state.live.get(key)?.length ?? 0) > 0 ? "needed" : "not_needed",
      });
      return true;
    }
    state.applies.push({ key, query, contentType });
    if (state.drop.has(key)) {
      req.socket?.destroy();
      return true;
    }
    const refusal = state.refuse.get(key);
    if (refusal) {
      json(res, refusal.status, { error: refusal.code, message: refusal.message, ...(refusal.paths ? { paths: refusal.paths } : {}) });
      return true;
    }
    const revision = (stored?.revision ?? 0) + 1;
    state.entities.set(key, { key, revision, digest: digestOf(req.raw), appliedRevision: revision });
    json(res, 200, { action: stored ? "update" : "create", key, revision });
    return true;
  };
  return state;
}

/** An agent file as the fake reads it: a key, an optional list of keys it attaches, and a body. */
export function file(key: string, body = "Answer the question.", dependsOn: string[] = []): Buffer {
  return Buffer.from(`---\nschema: elitea.agent/v1\nname: ${key}\nkey: ${key}\n---\n\n${body}\n`);
}
