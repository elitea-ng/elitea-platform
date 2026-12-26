/** `elitea agents export <dir>`: one file per agent or pipeline, named by its key. */
import { ApiError } from "../core/api.ts";
import { safeLine } from "../core/safe-text.ts";
import { isObjectId } from "../core/ids.ts";
import { connect, resolveProject, sourceNote } from "../connection.ts";
import { EXIT, Unsupported } from "../failure.ts";
import type { Runtime } from "../io.ts";
import { json } from "../output.ts";
import { apiKeyOf } from "../secrets.ts";
import { KEY, exportDirectory, frontMatterKey, walk, writeInto, type WriteResult } from "./files.ts";

const PAGE = 100;
/** What one agent's export may be refused with and the rest still go on. */
const REFUSALS = new Set(["permission", "not-found", "bad-input", "conflict"]);
/** More than this is a sign of a loop, not of a project. */
const MAX_ENTITIES = 5_000;

interface Row {
  id: string;
  name: string;
  key: string | null;
  agentType: string;
}

interface Exported {
  key: string;
  file: string;
  type: string;
  result: WriteResult;
}

interface Problem {
  name: string;
  key: string | null;
  reason: string;
}

async function listAll(rt: Runtime, connection: Awaited<ReturnType<typeof connect>>, project: string): Promise<{ rows: Row[]; keysSeen: boolean }> {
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

export async function exportAgents(rt: Runtime, options: { url?: string; project?: string; json: boolean; words: string[] }): Promise<number> {
  const [dirWord] = options.words;
  const dir = await exportDirectory(dirWord);
  const connection = await connect(rt, options.url);
  const { project, ...resolution } = await resolveProject(rt, connection, options.project);
  rt.io.err(`Exporting the agents and pipelines of ${safeLine(project.name, 80)} (#${project.id}, ${sourceNote({ project, ...resolution })})...\n`);

  const { rows, keysSeen } = await listAll(rt, connection, project.id);
  if (rows.length > 0 && !keysSeen) {
    throw new Unsupported("This deployment does not give agents a key yet, so their files cannot be named. Update the deployment, then export again.");
  }
  const secret = apiKeyOf(rt.env);
  const done: Exported[] = [];
  const problems: Problem[] = [];
  const taken = new Set<string>();

  for (const row of rows) {
    const label = safeLine(row.name, 80) || row.id;
    let response: Response;
    try {
      response = await connection.api.raw(`/elitea_core/export_import/prompt_lib/${project.id}/${row.id}?format=md`, { headers: { accept: "*/*" }, signal: rt.signal });
    } catch (error) {
      if (error instanceof ApiError && REFUSALS.has(error.kind)) {
        problems.push({ name: label, key: row.key, reason: `the server refused the export (${error.status ?? error.kind})` });
        continue;
      }
      throw error;
    }
    const type = (response.headers.get("content-type") ?? "").toLowerCase();
    const kind = type.startsWith("text/markdown") ? "md" : type.startsWith("application/zip") ? "zip" : null;
    const bytes = Buffer.from(await response.arrayBuffer());
    if (kind === null) {
      problems.push({ name: label, key: row.key, reason: "the server answered with a file type that is not an agent file" });
      continue;
    }
    // The key names the file. The list gives it; a file that names its own key is the second witness.
    const key = row.key ?? (kind === "md" ? frontMatterKey(bytes) : null);
    if (key === null || !KEY.test(key)) {
      problems.push({ name: label, key: null, reason: "it has no usable key (1 to 64 of a-z, 0-9, - and _), so it is not written" });
      continue;
    }
    if (kind === "md") {
      const own = frontMatterKey(bytes);
      if (own !== null && own !== key) {
        problems.push({ name: label, key, reason: "the key in the file differs from the key of the list, so it is not written" });
        continue;
      }
    }
    const text = bytes.toString("latin1");
    if (/elitea_pat_/.test(text) || (secret !== undefined && text.includes(secret))) {
      problems.push({ name: label, key, reason: "the file holds an access token, so it is not written" });
      continue;
    }
    const file = `${key}.agent.${kind}`;
    if (taken.has(file)) {
      problems.push({ name: label, key, reason: `another agent already gave the file ${file}` });
      continue;
    }
    taken.add(file);
    try {
      done.push({ key, file, type: row.agentType, result: await writeInto(dir, file, bytes) });
    } catch (error) {
      problems.push({ name: label, key, reason: safeLine(error instanceof Error ? error.message : String(error), 200) });
    }
  }

  done.sort((a, b) => (a.file < b.file ? -1 : 1));
  // Files of a former export that the server no longer lists: said, never removed.
  const present = await walk(dir);
  const notOnServer = present.files.filter((f) => f.nameKey !== null && !done.some((d) => d.key === f.nameKey) && !problems.some((p) => p.key === f.nameKey)).map((f) => f.path);
  const counts = { written: 0, updated: 0, unchanged: 0 };
  for (const item of done) counts[item.result]++;

  if (options.json) {
    rt.io.out(`${json({ project_id: project.id, exported: done, problems, not_on_server: notOnServer, counts })}\n`);
  } else {
    for (const item of done) if (item.result !== "unchanged") rt.io.out(`${item.result.padEnd(9)} ${item.file}\n`);
    for (const problem of problems) rt.io.err(`not written: ${problem.name}: ${problem.reason}\n`);
    for (const path of notOnServer) rt.io.err(`note: ${safeLine(path, 120)} is in the directory and not on the server; it is left as it is.\n`);
    rt.io.err(`${done.length} file${done.length === 1 ? "" : "s"}: ${counts.written} written, ${counts.updated} updated, ${counts.unchanged} unchanged${problems.length ? `; ${problems.length} not written` : ""}.\n`);
  }
  return problems.length > 0 ? EXIT.failed : EXIT.ok;
}
