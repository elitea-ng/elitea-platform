/**
 * The plan and apply routes of a fake deployment, as `v2.yaml` writes them
 * (`planAgentFile`, `applyAgentFile`: a JSON body with the file in base64, the
 * answers `AgentFilePlan`, `AgentFileApplied` and `AgentFileRefusal`). It
 * stands in for the server's answers, not for its rules (those are the server's
 * own tests): each entity has a stored text, and a test sets what the server
 * would refuse or report.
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
  /** The revision the last apply wrote; a later one is a change outside Git. */
  appliedRevision: number;
}

export interface Problem {
  code: string;
  path?: string;
  message: string;
  names?: string[];
  paths?: string[];
  bindings?: Array<{ kind: string; id?: string | null; name?: string; state: string; grant: boolean }>;
  reason?: string;
}

export interface Refusal {
  status: number;
  code: string;
  message: string;
  paths?: string[];
}

export interface Seen {
  key: string;
  /** The request body as the server read it, the file left out. */
  request: Record<string, unknown>;
}

export interface AgentFilesState {
  entities: Map<string, Entity>;
  /** Refuses the apply of this key (a race: the plan was fine). */
  refuse: Map<string, Refusal>;
  /** Problems the plan reports for this key. */
  problems: Map<string, Problem[]>;
  /** Names of the agents this key attaches (`depends_on` of the plan). */
  attaches: Map<string, string[]>;
  bindings: Map<string, Array<{ kind: string; state: string; name?: string; grant: boolean }>>;
  tier: Map<string, string>;
  plans: Seen[];
  applies: Seen[];
  /** Drop the connection on the apply of this key. */
  drop: Set<string>;
  methods: string[];
  /** A personal token bound to this project: every other project is refused. Null: not bound. */
  boundTo: string | null;
}

const front = (bytes: Buffer, name: string): string => new RegExp(`^${name}:[ \\t]*(\\S.*?)[ \\t]*$`, "m").exec(bytes.toString("utf8"))?.[1] ?? "";
const digestOf = (bytes: Buffer): string => createHash("sha256").update(bytes).digest("hex");

export function serveAgentFiles(d: Deployment): AgentFilesState {
  const state: AgentFilesState = {
    entities: new Map(), refuse: new Map(), problems: new Map(), attaches: new Map(), bindings: new Map(), tier: new Map(),
    plans: [], applies: [], drop: new Set(), methods: [], boundTo: null,
  };
  const inner = d.intercept;
  d.intercept = async (req, res) => {
    if (await inner?.(req, res)) return true;
    const url = new URL(req.url, "http://x");
    const match = new RegExp(`^/api/v2/elitea_core/agent_file_(plan|apply)/prompt_lib/([0-9a-f-]{36})$`).exec(url.pathname);
    state.methods.push(req.method);
    if (!match) return false;
    if (req.headers.authorization !== `Bearer ${TOKEN}`) {
      json(res, 401, { error: { message: "missing authorization header", type: "authentication_error", code: "no_credential" } });
      return true;
    }
    if (state.boundTo !== null && match[2] !== state.boundTo) {
      json(res, 403, { error: "This token is bound to another project.", code: "token_project_mismatch", problems: [{ code: "token_project_mismatch", path: "project", message: "This token is bound to another project." }] });
      return true;
    }
    const { file, ...request } = JSON.parse(req.body) as { file: { name: string; content_base64: string } } & Record<string, unknown>;
    const bytes = Buffer.from(file.content_base64, "base64");
    const key = front(bytes, "key");
    const stored = state.entities.get(key);
    const seen = { key, request };
    if (match[1] === "plan") {
      state.plans.push(seen);
      const digest = digestOf(bytes);
      const action = !stored ? "create" : stored.digest === digest ? "noop" : "update";
      const bindings = state.bindings.get(key) ?? [];
      const tier = state.tier.get(key) ?? "low";
      const problems = [...(state.problems.get(key) ?? [])];
      const outside = stored !== undefined && stored.revision > stored.appliedRevision;
      if (outside && request.force !== true) problems.push({ code: "drift", path: "version", message: "The version was saved after the last apply.", paths: ["instructions"] });
      json(res, 200, {
        action, key, name: front(bytes, "name") || key, version: "base", agent_type: "agent", application_id: stored ? "3c0f6f4e-5a3e-4b3a-8f1e-0e2a1d9c7b11" : null,
        version_id: stored ? "9b1d2c40-7f55-4f0a-a5c1-62d0b8e4a2d7" : null, creates_version: false, adopt: request.adopt === true && state.problems.get(key)?.some((p) => p.code === "adopt_needed") === true,
        risk_tier: tier,
        changes: action === "update" ? [{ path: "instructions", before: "old", after: "new" }] : action === "create" ? [{ path: "name", before: null, after: key }] : [],
        problems: request.adopt === true ? problems.filter((p) => p.code !== "adopt_needed") : problems,
        depends_on: (state.attaches.get(key) ?? []).map((name) => ({ name, kind: "agent" })),
        warnings: (state.attaches.get(key) ?? []).length ? [{ code: "nested_not_applied", path: "nested_agents", message: "Attached agents are not written." }] : [],
        bindings: bindings.map((b) => ({ id: null, name: "", ...b })),
        current_revision: stored?.revision ?? null, last_applied_digest: null, changed_outside_git: outside, file_digest: digest,
        allow_live: { requested: request.allow_live === true, permitted: tier === "low" && !bindings.some((b) => b.grant) },
      });
      return true;
    }
    state.applies.push(seen);
    if (state.drop.has(key)) {
      res.destroy();
      return true;
    }
    const refusal = state.refuse.get(key);
    if (refusal) {
      const problem = { code: refusal.code, path: "version", message: refusal.message, ...(refusal.paths ? { paths: refusal.paths } : {}) };
      json(res, refusal.status, { error: refusal.message, code: refusal.code, problems: [problem] });
      return true;
    }
    const revision = (stored?.revision ?? 0) + 1;
    state.entities.set(key, { key, revision, digest: digestOf(bytes), appliedRevision: revision });
    json(res, 200, { action: stored ? "updated" : "created", key, application_id: "3c0f6f4e-5a3e-4b3a-8f1e-0e2a1d9c7b11", version_id: "9b1d2c40-7f55-4f0a-a5c1-62d0b8e4a2d7", version: "base", revision, file_digest: digestOf(bytes), changes: [], warnings: [] });
    return true;
  };
  return state;
}

/** An agent file as the fake reads it: a key, a name and a body. */
export function file(key: string, body = "Answer the question."): Buffer {
  return Buffer.from(`---\nschema: elitea.agent/v1\nname: ${key}\nkey: ${key}\n---\n\n${body}\n`);
}
