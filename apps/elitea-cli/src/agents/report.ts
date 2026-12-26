/** What validate, diff and apply print: one line per file, then what is wrong or would change. */
import { safeLine } from "../core/safe-text.ts";
import { json } from "../output.ts";
import type { Io } from "../io.ts";
import type { Checked, Entry } from "./plan.ts";
import type { Change, Issue } from "./routes.ts";

const shown = (value: unknown): string => {
  if (value === undefined) return "(none)";
  const text = typeof value === "string" ? JSON.stringify(value) : JSON.stringify(value) ?? "(none)";
  return safeLine(text, 100);
};
const changeLine = (c: Change): string => `${safeLine(c.path, 80)}: ${shown(c.before)} -> ${shown(c.after)}`;
const issueLine = (i: Issue): string => `${i.path ? `${safeLine(i.path, 80)}: ` : ""}${i.message}${i.code && i.code !== "problem" ? ` (${i.code})` : ""}`;

/** The word for what the plan of a file says. */
export function verdict(entry: Entry): string {
  if (entry.problems.length > 0) return "problem";
  if (!entry.plan) return "problem";
  if (entry.plan.adoptNeeded) return "adopt needed";
  return entry.plan.action;
}

export function printCheck(io: Io, checked: Checked, options: { diff: boolean }): void {
  for (const entry of checked.entries) {
    const word = verdict(entry);
    io.out(`${word.padEnd(12)} ${safeLine(entry.file.path, 120)}${entry.key && options.diff ? `  [${entry.key}${entry.plan?.derived ? ", key derived" : ""}]` : ""}\n`);
    for (const problem of entry.problems) io.out(`    problem: ${issueLine(problem)}\n`);
    for (const warning of entry.warnings) io.out(`    warning: ${issueLine(warning)}\n`);
    if (entry.plan?.adoptNeeded) io.out("    an agent of this name exists without a key: apply --adopt binds the file to it\n");
    if (options.diff && entry.plan) {
      for (const c of entry.plan.changes) io.out(`    ${changeLine(c)}\n`);
      for (const c of entry.plan.outside) io.out(`    changed outside Git: ${changeLine(c)}\n`);
      for (const b of entry.plan.live) io.out(`    runs live: ${safeLine(b.kind, 40)}${b.state ? ` (${safeLine(b.state, 40)})` : ""}${b.granted ? ", with a grant to run without asking" : ""}\n`);
      if (entry.plan.allowLive === "used") io.out("    --allow-live is used for this file\n");
      if (entry.plan.allowLive === "refused") io.out("    --allow-live is refused for this file\n");
      if (entry.plan.allowLive === "needed") io.out("    this version runs live: apply is refused without --allow-live, and --allow-live works only at the low risk tier\n");
    }
  }
  for (const s of checked.skipped) io.out(`problem      ${safeLine(s.path, 120)}: not read (${s.reason})\n`);
  if (options.diff) for (const s of checked.serverOnly) io.out(`on server    ${s.key}  (${s.name}): no file here; apply never deletes\n`);
  const files = checked.entries.length;
  io.err(`${files} file${files === 1 ? "" : "s"}, ${checked.problemCount} problem${checked.problemCount === 1 ? "" : "s"}.\n`);
}

export function checkJson(project: string, checked: Checked): string {
  return json({
    project_id: project,
    files: checked.entries.map((e) => ({
      path: e.file.path,
      key: e.key,
      key_derived: e.plan?.derived ?? false,
      action: e.plan?.action ?? null,
      adopt_needed: e.plan?.adoptNeeded ?? false,
      changes: e.plan?.changes ?? [],
      changed_outside_git: e.plan?.outside ?? [],
      live_bindings: e.plan?.live ?? [],
      allow_live: e.plan?.allowLive ?? "not_needed",
      problems: e.problems,
      warnings: e.warnings,
    })),
    not_read: checked.skipped,
    on_server_only: checked.serverOnly,
    problems: checked.problemCount,
  });
}
