/** What validate, diff and apply print: one line per file, then what is wrong or would change. */
import { safeLine } from "../core/safe-text.ts";
import { json } from "../output.ts";
import type { Io } from "../io.ts";
import type { Checked, Entry } from "./plan.ts";
import type { Change, Issue } from "./routes.ts";

/** Shapes of a credential. The server hides these in a change; the line of a CI log hides them again. */
const CREDENTIAL = /(?:sk-|sk_live_|sk_test_|pk_live_|pk_test_|rk_live_|ghp_|gho_|ghu_|ghs_|ghr_|glpat-|xox[bpar]-|ya29\.|AIza|AKIA|ASIA|elitea_pat_)[A-Za-z0-9._\-+/]{8,}|Bearer\s+[A-Za-z0-9._~+/=-]{16,}|-----BEGIN [A-Z ]*PRIVATE KEY/g;
export const shown = (value: unknown): string => {
  if (value === undefined) return "(none)";
  const text = (typeof value === "string" ? JSON.stringify(value) : JSON.stringify(value) ?? "(none)").replace(CREDENTIAL, "(hidden)");
  return safeLine(text, 100);
};
export const changeLine = (c: Change): string => `${safeLine(c.path, 80)}: ${shown(c.before)} -> ${shown(c.after)}`;
const HINT: Record<string, string> = {
  adopt_needed: "an agent of this name exists without a key; apply --adopt binds the file to it",
  drift: "the version was saved after the last apply; --force writes the file over it",
};
function issueLine(i: Issue): string {
  const named = [...(i.paths ?? []), ...(i.names ?? []), ...(i.bindings ?? []).map((b) => `${b.kind} ${b.state}${b.grant ? ", with a grant" : ""}`.trim())];
  const hint = HINT[i.code] ? `; ${HINT[i.code]}` : "";
  return `${i.path ? `${safeLine(i.path, 80)}: ` : ""}${i.message}${named.length ? ` (${named.slice(0, 10).join(", ")})` : ""}${i.code && i.code !== "problem" ? ` [${i.code}]` : ""}${hint}`;
}

/** The word for what the plan of a file says. */
export function verdict(entry: Entry): string {
  if (entry.problems.length > 0 || !entry.plan) return "problem";
  if (entry.plan.adopts) return "adopt";
  return entry.plan.action;
}

/** What `--allow-live` does for a version that runs live, in one sentence. */
function allowLiveNote(plan: NonNullable<Entry["plan"]>): string {
  const { requested, permitted } = plan.allowLive;
  if (requested && permitted) return "--allow-live lifts the refusal for this file (low risk tier)";
  if (requested) return "--allow-live is refused for this file: above the low risk tier, or a webhook holds a grant";
  if (permitted) return "apply is refused without --allow-live; this agent is at the low risk tier";
  return "apply is refused, and --allow-live would not lift it here: above the low risk tier, or a webhook holds a grant";
}

export function printCheck(io: Io, checked: Checked, options: { diff: boolean }): void {
  for (const entry of checked.entries) {
    const word = verdict(entry);
    io.out(`${word.padEnd(12)} ${safeLine(entry.file.path, 120)}${entry.key && options.diff ? `  [${entry.key}${entry.plan?.derived ? ", key derived" : ""}]` : ""}\n`);
    for (const problem of entry.problems) io.out(`    problem: ${issueLine(problem)}\n`);
    for (const warning of entry.warnings) io.out(`    warning: ${issueLine(warning)}\n`);
    if (options.diff && entry.plan) {
      for (const c of entry.plan.changes) io.out(`    ${changeLine(c)}\n`);
      if (entry.plan.changedOutsideGit) io.out("    changed outside Git: the version was saved after the last apply\n");
      for (const b of entry.plan.bindings) io.out(`    runs live: ${safeLine(b.kind, 40)} (${safeLine(b.state, 40)})${b.grant ? ", with a grant to run without asking" : ""}\n`);
      if (entry.plan.bindings.length > 0) io.out(`    ${allowLiveNote(entry.plan)}\n`);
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
      name: e.plan?.name ?? null,
      version: e.plan?.version ?? null,
      key_derived: e.plan?.derived ?? false,
      action: e.plan?.action ?? null,
      adopt: e.plan?.adopts ?? false,
      risk_tier: e.plan?.riskTier ?? null,
      changes: e.plan?.changes ?? [],
      changed_outside_git: e.plan?.changedOutsideGit ?? false,
      live_bindings: e.plan?.bindings ?? [],
      allow_live: e.plan?.allowLive ?? { requested: false, permitted: false },
      problems: e.problems,
      warnings: e.warnings,
    })),
    not_read: checked.skipped,
    on_server_only: checked.serverOnly,
    problems: checked.problemCount,
  });
}
