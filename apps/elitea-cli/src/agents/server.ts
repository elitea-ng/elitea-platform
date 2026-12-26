/** What the deployment lists of the agents and pipelines of a project (the route that exists today). */
import type { Connection } from "../connection.ts";
import { isObjectId } from "../core/ids.ts";
import type { Runtime } from "../io.ts";

const PAGE = 100;
/** More than this is a sign of a loop, not of a project. */
const MAX_ENTITIES = 5_000;

export interface Row {
  id: string;
  name: string;
  key: string | null;
  agentType: string;
}

export async function listAll(rt: Runtime, connection: Connection, project: string): Promise<{ rows: Row[]; keysSeen: boolean }> {
  const rows: Row[] = [];
  let keysSeen = false;
  for (let offset = 0; offset < MAX_ENTITIES; offset += PAGE) {
    const page = await connection.api.get<{ rows?: Array<Record<string, unknown>>; total?: number }>(`/elitea_core/applications/prompt_lib/${project}`, {
      params: { limit: PAGE, offset, sort_by: "created_at", sort_order: "asc" },
      signal: rt.signal,
    });
    const batch = Array.isArray(page?.rows) ? page.rows : [];
    for (const item of batch) {
      if (!isObjectId(item.id)) continue;
      if ("key" in item) keysSeen = true;
      rows.push({
        id: item.id,
        name: typeof item.name === "string" ? item.name : "",
        key: typeof item.key === "string" && item.key !== "" ? item.key : null,
        agentType: typeof item.agent_type === "string" ? item.agent_type : "",
      });
    }
    if (batch.length < PAGE || (typeof page.total === "number" && offset + PAGE >= page.total)) break;
  }
  return { rows, keysSeen };
}

