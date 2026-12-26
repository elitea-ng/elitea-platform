/** The plan of a directory: every file asked of the server, then the checks that only the whole directory can make. */
import { safeLine } from "../core/safe-text.ts";
import type { Connection } from "../connection.ts";
import type { Runtime } from "../io.ts";
import { UsageError } from "../paths.ts";
import { walk, type AgentFile } from "./files.ts";
import { PlanRefused, planFile, type FilePlan, type Flags, type Issue } from "./routes.ts";
import { listAll } from "./server.ts";

export interface Entry {
  file: AgentFile;
  /** The key the plan names, else the one of the file name. */
  key: string | null;
  plan: FilePlan | null;
  problems: Issue[];
  warnings: Issue[];
}

export interface Checked {
  entries: Entry[];
  /** Entries in the order apply writes them: what others attach comes first. */
  order: Entry[];
  /** Files that were found and not read (a link, too large, too many). */
  skipped: Array<{ path: string; reason: string }>;
  /** Agents on the server that have a key and no file here. Information only. */
  serverOnly: Array<{ key: string; name: string }>;
  problemCount: number;
}

/** Asks the server about every file and adds the checks across files: one key once, and an order without a cycle. */
export async function checkDirectory(rt: Runtime, connection: Connection, project: string, dir: string, options: { flags: Flags; withServerList: boolean }): Promise<Checked> {
  const { files, skipped } = await walk(dir);
  if (files.length === 0 && skipped.length === 0) throw new UsageError(`${safeLine(dir, 120)} holds no *.agent.md or *.agent.zip file.`);
  const entries: Entry[] = [];
  for (const file of files) {
    const entry: Entry = { file, key: file.nameKey, plan: null, problems: [], warnings: [] };
    try {
      entry.plan = await planFile(connection.api, project, file, options.flags, rt.signal);
      entry.key = entry.plan.key ?? entry.key;
      entry.problems.push(...entry.plan.problems);
      entry.warnings.push(...entry.plan.warnings);
    } catch (error) {
      // A file the server cannot read or refuses to plan is that file's problem; the others are still checked.
      if (!(error instanceof PlanRefused)) throw error;
      entry.problems.push(...(error.problems.length > 0 ? error.problems : [{ code: "refused", message: error.message }]));
    }
    entries.push(entry);
  }

  const owner = new Map<string, Entry>();
  for (const entry of entries) {
    if (entry.key === null) continue;
    const first = owner.get(entry.key);
    if (first) entry.problems.push({ code: "duplicate_key", message: `the key "${entry.key}" is also the key of ${safeLine(first.file.path, 120)}; one key names one agent` });
    else owner.set(entry.key, entry);
    if (entry.file.nameKey !== null && entry.file.nameKey !== entry.key) entry.warnings.push({ code: "file_name", message: `the file is named for the key "${entry.file.nameKey}" and holds the key "${entry.key}"` });
  }

  const order = ordered(entries);
  const serverOnly = options.withServerList ? await onlyOnServer(rt, connection, project, owner) : [];
  const problemCount = entries.reduce((n, e) => n + e.problems.length, 0) + skipped.length;
  return { entries, order, skipped, serverOnly, problemCount };
}

/** Dependencies first, ties by path. A cycle is a problem of the files in it, and they are left out of the order. */
function ordered(entries: Entry[]): Entry[] {
  const byName = new Map<string, Entry>();
  for (const entry of entries) if (entry.plan?.name) byName.set(entry.plan.name, entry);
  const waiting = new Map<Entry, Set<Entry>>();
  for (const entry of entries) {
    const needs = new Set<Entry>();
    for (const name of entry.plan?.dependsOn ?? []) {
      const dependency = byName.get(name);
      if (dependency && dependency !== entry) needs.add(dependency);
    }
    waiting.set(entry, needs);
  }
  const result: Entry[] = [];
  const pending = [...entries].sort((a, b) => (a.file.path < b.file.path ? -1 : 1));
  for (;;) {
    const ready = pending.find((e) => [...(waiting.get(e) ?? [])].every((d) => result.includes(d)));
    if (!ready) break;
    result.push(ready);
    pending.splice(pending.indexOf(ready), 1);
  }
  for (const entry of pending) {
    // The server names a circle as `dependency_cycle` when it can see it; this covers a circle across files that it cannot.
    if (entry.problems.some((p) => p.code === "dependency_cycle")) continue;
    const cycle = cycleOf(entry, waiting);
    entry.problems.push({ code: "cycle", message: `agents attach each other in a circle: ${cycle.map((e) => e.key ?? e.file.path).join(" -> ")}` });
  }
  return result;
}

function cycleOf(start: Entry, waiting: Map<Entry, Set<Entry>>): Entry[] {
  const path: Entry[] = [];
  let at: Entry | undefined = start;
  while (at && !path.includes(at)) {
    path.push(at);
    at = [...(waiting.get(at) ?? [])].find((d) => !d.plan || waiting.has(d));
  }
  return at ? [...path.slice(path.indexOf(at)), at] : path;
}

async function onlyOnServer(rt: Runtime, connection: Connection, project: string, here: Map<string, Entry>): Promise<Checked["serverOnly"]> {
  const { rows } = await listAll(rt, connection, project);
  return rows.filter((r) => r.key !== null && !here.has(r.key)).map((r) => ({ key: r.key as string, name: safeLine(r.name, 80) })).sort((a, b) => (a.key < b.key ? -1 : 1));
}
