/** `elitea agents apply <dir>`: writes drafts, in dependency order, and never goes further than the server allows. */
import { safeLine } from "../core/safe-text.ts";
import { EXIT, Refused, failureOf } from "../failure.ts";
import type { Runtime } from "../io.ts";
import { json } from "../output.ts";
import { UsageError } from "../paths.ts";
import { prepare, type CheckOptions } from "./check.ts";
import type { Entry } from "./plan.ts";
import { checkJson, printCheck } from "./report.ts";
import { applyFile, type Applied } from "./routes.ts";

export interface ApplyOptions extends CheckOptions {
  dryRun: boolean;
  adopt: boolean;
  force: boolean;
  yes: boolean;
}

/** `--allow-live` is read from the command line and from nowhere else: not from a file, not from the environment, not from --yes or --force. */
export async function apply(rt: Runtime, options: ApplyOptions): Promise<number> {
  const { connection, project, checked } = await prepare(rt, options, { withServerList: false });
  const jsonOut = (extra: Record<string, unknown>) => rt.io.out(`${json({ ...JSON.parse(checkJson(project.id, checked)) as object, dry_run: options.dryRun, ...extra })}\n`);
  if (!options.json) printCheck(rt.io, checked, { diff: true });

  const unadopted = checked.entries.filter((e) => e.plan?.adoptNeeded && !options.adopt);
  if (checked.problemCount > 0 || unadopted.length > 0) {
    if (options.json) jsonOut({ applied: [], refused: null });
    for (const e of unadopted) rt.io.err(`Not applied: ${safeLine(e.file.path, 120)} has no key on the server, and an agent of the same name exists. Run with --adopt to bind it.\n`);
    return refuse(rt, options, checked.problemCount > 0 ? `${checked.problemCount} problem${checked.problemCount === 1 ? "" : "s"} in the files. Nothing was written.` : "Nothing was written.");
  }

  const writes = checked.order.filter((e) => e.plan && (e.plan.action !== "noop" || (options.adopt && e.plan.adoptNeeded)));
  if (options.dryRun) {
    if (options.json) jsonOut({ applied: [], refused: null });
    rt.io.err(`Dry run: ${writes.length} draft${writes.length === 1 ? "" : "s"} would be written. Nothing was written.\n`);
    return EXIT.ok;
  }
  if (writes.length === 0) {
    if (options.json) jsonOut({ applied: [], refused: null });
    rt.io.err("Nothing to apply: the drafts already match the files.\n");
    return EXIT.ok;
  }
  if (!(await confirm(rt, options, writes.length, safeLine(project.name, 80)))) return refuse(rt, options, "Not confirmed. Nothing was written.");

  const applied: Array<{ path: string; result: Applied }> = [];
  for (const entry of writes) {
    try {
      const result = await applyFile(connection.api, project.id, entry.file, {
        expectedRevision: entry.plan?.revision ?? null,
        adopt: options.adopt && entry.plan?.adoptNeeded === true,
        force: options.force,
        allowLive: options.allowLive,
      }, rt.signal);
      applied.push({ path: entry.file.path, result });
      if (!options.json) rt.io.out(`applied      ${safeLine(entry.file.path, 120)}  (${result.action})\n`);
    } catch (error) {
      const refusal = error instanceof Refused ? error.message : null;
      report(rt, options, applied, entry, refusal, jsonOut);
      // The one document of --json is already written; the exit code and a line on standard error say the rest.
      if (!options.json) throw error;
      const failure = failureOf(error);
      rt.io.err(`elitea: ${failure.message}\n`);
      return failure.code;
    }
  }
  if (options.json) jsonOut({ applied: applied.map(summary), refused: null });
  rt.io.err(`Applied ${applied.length} draft${applied.length === 1 ? "" : "s"}. Nothing was published, and nothing was deleted.\n`);
  return EXIT.ok;
}

const summary = (a: { path: string; result: Applied }) => ({ path: a.path, key: a.result.key, action: a.result.action, revision: a.result.revision });

/** What was written before the stop, and what stopped it. A rerun goes on from here. */
function report(rt: Runtime, options: ApplyOptions, applied: Array<{ path: string; result: Applied }>, stopped: Entry, refusal: string | null, jsonOut: (extra: Record<string, unknown>) => void): void {
  if (options.json) {
    jsonOut({ applied: applied.map(summary), refused: { path: stopped.file.path, key: stopped.key, message: refusal ?? "the request failed" } });
    return;
  }
  rt.io.err(`${refusal === null ? "Stopped" : "Refused"}: ${safeLine(stopped.file.path, 120)}${refusal === null ? "" : `: ${refusal}`}\n`);
  rt.io.err(`${applied.length} draft${applied.length === 1 ? " was" : "s were"} written before this. The files after it were not tried. Fix the cause and run the same command again: it continues.\n`);
}

/** Outside a terminal `--yes` is needed; in one the person is asked. */
async function confirm(rt: Runtime, options: ApplyOptions, count: number, project: string): Promise<boolean> {
  if (options.yes) return true;
  if (!rt.io.stdinIsTTY) throw new UsageError("elitea agents apply writes drafts and asks first. Outside a terminal, pass --yes to confirm, or --dry-run to see the plan only.");
  rt.io.err(`Write ${count} draft${count === 1 ? "" : "s"} to ${project}? Nothing is published. [y/N] `);
  const answer = ((await rt.io.readLine(rt.signal)) ?? "").trim().toLowerCase();
  return answer === "y" || answer === "yes";
}

/** A refusal: an error for the text form, and for --json (whose one document is written) a line on standard error. */
function refuse(rt: Runtime, options: ApplyOptions, message: string): number {
  if (!options.json) throw new Refused(message);
  rt.io.err(`elitea: ${message}\n`);
  return EXIT.refused;
}
