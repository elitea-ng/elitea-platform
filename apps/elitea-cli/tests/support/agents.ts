/**
 * The agent routes of a fake deployment: the list and the export that exist
 * today (`GET /elitea_core/applications/prompt_lib/{project}` and
 * `GET /elitea_core/export_import/prompt_lib/{project}/{id}?format=md`, which
 * answers `text/markdown`, or `application/zip` for an agent with files).
 */
import type { Deployment } from "./deployment.ts";
import { json } from "./stub.ts";
import { PROJECT } from "./ids.ts";
import { TOKEN } from "../../../../extensions/pi-elitea/tests/support/elitea.ts";

export interface FakeAgent {
  id: string;
  name: string;
  /** The key the list shows; undefined leaves the property out, as a deployment before keys does. */
  key?: string | null;
  agentType?: string;
  zip?: boolean;
  bytes: Buffer;
}

export const guid = (n: number): string => `66c32f2a-cf41-4b52-9e60-${String(n).padStart(12, "0")}`;

/** A markdown agent file of the elitea.agent/v1 format. */
export function agentFile(name: string, key: string | null, body = "Answer the question."): Buffer {
  return Buffer.from(`---\nschema: elitea.agent/v1\nname: ${name}\n${key === null ? "" : `key: ${key}\n`}model: gpt-4o\nagent_type: react\n---\n\n${body}\n`);
}

export function serveAgents(d: Deployment, agents: FakeAgent[]): { exports: string[] } {
  const seen = { exports: [] as string[] };
  const inner = d.intercept;
  d.intercept = async (req, res) => {
    if (await inner?.(req, res)) return true;
    const url = new URL(req.url, "http://x");
    const list = `/api/v2/elitea_core/applications/prompt_lib/${PROJECT}`;
    const one = new RegExp(`^/api/v2/elitea_core/export_import/prompt_lib/${PROJECT}/([0-9a-f-]{36})$`).exec(url.pathname);
    if (!(req.method === "GET" && (url.pathname === list || one))) return false;
    if (req.headers.authorization !== `Bearer ${TOKEN}`) {
      json(res, 401, { error: { message: "missing authorization header", type: "authentication_error", code: "no_credential" } });
      return true;
    }
    if (url.pathname === list) {
      const limit = Number(url.searchParams.get("limit") ?? 50);
      const offset = Number(url.searchParams.get("offset") ?? 0);
      const rows = agents.slice(offset, offset + limit).map((a) => ({
        id: a.id, name: a.name, agent_type: a.agentType ?? "react", tags: [], owner_id: "00000000-0000-4000-8000-001000000042", is_forked: false, meta: null, has_interrupt: false,
        created_at: "2026-12-01T00:00:00Z", updated_at: "2026-12-01T00:00:00Z", ...(a.key === undefined ? {} : { key: a.key }),
      }));
      json(res, 200, { rows, total: agents.length, page: Math.floor(offset / limit) + 1, page_size: limit, total_pages: Math.ceil(agents.length / limit) });
      return true;
    }
    const found = agents.find((a) => a.id === one![1]);
    if (!found || url.searchParams.get("format") !== "md" || url.searchParams.get("include_nested") !== "false") {
      json(res, 404, { error: "not found" });
      return true;
    }
    seen.exports.push(found.id);
    res.writeHead(200, { "content-type": found.zip ? "application/zip" : "text/markdown; charset=utf-8", "content-disposition": `attachment; filename="x.agent.${found.zip ? "zip" : "md"}"` });
    res.end(found.bytes);
    return true;
  };
  return seen;
}
