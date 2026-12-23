/**
 * `/elitea-skill` and the skills that Pi loads from the synced cache.
 *
 *   /elitea-skill sync                 write the project's skills to the cache (asks first, shows scripts)
 *   /elitea-skill status               what was synced, and what was left out and why
 *   /elitea-skill publish <path>       import a local SKILL.md, validate it, publish it (asks twice)
 *
 * Sync and publish change a disk or a project, so both need the person's
 * confirmation, and refuse in a mode that cannot ask. `resources_discover`
 * returns only the cache directories whose files are unchanged and, for a skill
 * from another project, still trusted.
 */
import { readFile, readdir, realpath, stat } from "node:fs/promises";
import { join, resolve } from "node:path";
import type { ExtensionAPI, ExtensionCommandContext, ExtensionContext } from "@earendil-works/pi-coding-agent";
import { ApiClient, ApiError, errorText } from "./core/api.ts";
import { getToken } from "./credential.ts";
import { resolveSource } from "./core/safe-fs.ts";
import { safeLine, safeText } from "./core/safe-text.ts";
import { applySync, checkLocalSkill, importSkill, planSync, projectCache, publishSkill, readManifest, scriptsOf, usableSkills, validateSkill } from "./skills.ts";
import type { EliteaSession } from "./tools.ts";

const USAGE = "Usage: /elitea-skill sync | status | publish <path> [--public [--version <name>] [--category <name>]]";
const VERBS = ["sync", "status", "publish"];
const DISCOVER_WAIT_MS = 4_000;
const VERSION_NAME = /^[a-zA-Z0-9._-]{1,50}$/;

async function timeout<T>(promise: Promise<T>, ms: number): Promise<T | undefined> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    return await Promise.race([promise, new Promise<undefined>((resolve) => { timer = setTimeout(() => resolve(undefined), ms); })]);
  } finally {
    clearTimeout(timer);
  }
}

/** `publish` arguments: a path (quotes allowed); `--public` (with optional `--version`, `--category`) is the only way to the public catalog. */
export function parsePublish(args: string): { path: string; public: boolean; version: string; category?: string } {
  const tokens = [...args.matchAll(/"([^"]*)"|'([^']*)'|(\S+)/g)].map((m) => m[1] ?? m[2] ?? m[3] ?? "");
  let version = "1.0.0";
  let category: string | undefined;
  let isPublic = false;
  let tuned = false;
  const rest: string[] = [];
  for (let i = 0; i < tokens.length; i++) {
    if (tokens[i] === "--public") isPublic = true;
    else if (tokens[i] === "--version") { version = tokens[++i] ?? ""; tuned = true; }
    else if (tokens[i] === "--category") { category = tokens[++i]; tuned = true; }
    else rest.push(tokens[i] as string);
  }
  if (rest.length !== 1 || !VERSION_NAME.test(version) || (tuned && !isPublic)) throw new ApiError("bad-input", USAGE);
  return { path: rest[0] as string, public: isPublic, version, category };
}

/** Completions for a path typed after `publish `: directories, and Markdown files, of the working directory. */
export async function pathCompletions(cwd: string, typed: string): Promise<Array<{ value: string; label: string }>> {
  // Only the working directory is listed.
  if (typed.startsWith("/") || typed.split("/").includes("..") || typed.includes("\\")) return [];
  const cut = typed.lastIndexOf("/") + 1;
  const dirPart = typed.slice(0, cut);
  const name = typed.slice(cut);
  try {
    const root = await realpath(cwd);
    const entries = await readdir(join(root, dirPart), { withFileTypes: true });
    return entries
      .filter((e) => e.name.startsWith(name) && !e.name.startsWith(".git") && (e.isDirectory() || /\.md$/i.test(e.name)))
      .sort((a, b) => a.name.localeCompare(b.name))
      .slice(0, 40)
      .map((e) => ({ value: `publish ${dirPart}${e.name}${e.isDirectory() ? "/" : ""}`, label: `${e.name}${e.isDirectory() ? "/" : ""}` }));
  } catch {
    return [];
  }
}

export function registerSkills(pi: ExtensionAPI, session: EliteaSession, getAgentDir: () => string): void {
  const stateDir = () => join(getAgentDir(), "extensions", "pi-elitea");
  const clientFor = async (ctx: ExtensionContext) => {
    const token = await getToken(ctx);
    return new ApiClient(await session.origin(ctx), async () => token);
  };

  pi.on("resources_discover", async (_event, ctx) => {
    try {
      const resolved = await timeout(session.project(ctx), DISCOVER_WAIT_MS);
      if (!resolved) return undefined;
      const origin = await session.origin(ctx);
      const client = await clientFor(ctx).catch(() => null);
      const found = await usableSkills(stateDir(), origin, resolved.id, client, AbortSignal.timeout(DISCOVER_WAIT_MS));
      if (found.excluded.length > 0) {
        ctx.ui.notify(`Elitea skills left out: ${found.excluded.map((e) => `${safeLine(e.name, 60)} (${e.reason})`).join("; ")}. Run /elitea-skill sync.`, "warning");
      }
      return found.paths.length > 0 ? { skillPaths: found.paths } : undefined;
    } catch {
      // No project or no sign-in yet: Pi starts without the synced skills.
      return undefined;
    }
  });

  async function sync(ctx: ExtensionCommandContext): Promise<void> {
    if (!ctx.hasUI) throw new ApiError("permission", "Syncing writes files and needs your confirmation, and this mode cannot ask. Run it in the interactive UI.");
    const project = await session.project(ctx, ctx.signal);
    const client = await clientFor(ctx);
    const origin = await session.origin(ctx);
    const plan = await planSync(client, project.id, ctx.signal);
    const scripts = scriptsOf(plan);
    const files = plan.planned.reduce((n, p) => n + p.files.length, 0);
    const lines = [
      `Write ${plan.planned.length} skill(s) of project ${safeLine(project.name, 80)} (#${project.id}) to ${projectCache(stateDir(), origin, project.id)}, replacing the previous sync.`,
      `${files} package file(s), none made executable.`,
      ...(scripts.length > 0 ? [`\nSCRIPTS that would be on disk (they run only if you or the model start them):`, ...scripts.map((s) => `  ${safeLine(s.skill, 60)}: ${s.files.slice(0, 6).map((f) => safeLine(f, 80)).join(", ")}${s.files.length > 6 ? `, +${s.files.length - 6} more` : ""}`)] : []),
      ...(plan.skipped.length > 0 ? [`\nNOT written (${plan.skipped.length}):`, ...plan.skipped.slice(0, 8).map((s) => `  ${safeLine(s.name, 60)}: ${safeLine(s.reason, 140)}`)] : []),
    ];
    if (plan.planned.length === 0 && plan.skipped.length === 0) {
      ctx.ui.notify("The project has no skills.", "info");
      return;
    }
    if (!(await ctx.ui.confirm("Sync Elitea skills to this machine?", lines.join("\n"), { signal: ctx.signal }))) {
      ctx.ui.notify("Nothing was written.", "info");
      return;
    }
    const { manifest, failed } = await applySync(client, origin, stateDir(), plan, ctx.signal);
    ctx.ui.notify(`Synced ${manifest.skills.length} skill(s).${failed.length > 0 ? ` Left out: ${failed.map((f) => `${safeLine(f.name, 60)} (${safeLine(f.reason, 100)})`).join("; ")}.` : ""} Reloading.`, failed.length > 0 ? "warning" : "info");
    await ctx.reload();
  }

  async function status(ctx: ExtensionContext): Promise<string> {
    const project = await session.project(ctx, ctx.signal);
    const manifest = await readManifest(stateDir(), await session.origin(ctx), project.id);
    if (!manifest) return `No Elitea skills are synced for project ${safeLine(project.name, 80)}. Run /elitea-skill sync.`;
    const found = await usableSkills(stateDir(), manifest.origin, project.id, await clientFor(ctx).catch(() => null), ctx.signal);
    return `Synced ${manifest.syncedAt}: ${manifest.skills.map((s) => `${safeLine(s.name, 60)} (revision ${s.revision.slice(0, 8)}${s.foreign ? ", from another project" : ""})`).join(", ") || "none"}.` +
      (found.excluded.length > 0 ? `\nNot loaded: ${found.excluded.map((e) => `${safeLine(e.name, 60)}: ${e.reason}`).join("; ")}.` : "");
  }

  async function publish(ctx: ExtensionCommandContext, args: string): Promise<void> {
    const request = parsePublish(args);
    if (!ctx.hasUI) throw new ApiError("permission", "Publishing sends a file and needs your confirmation, and this mode cannot ask. Run it in the interactive UI.");
    let given = request.path;
    const info = await stat(resolve(ctx.cwd, given)).catch(() => null);
    if (info?.isDirectory()) given = join(given, "SKILL.md");
    const source = await resolveSource(ctx.cwd, given);
    if (source.size > 1024 * 1024) throw new ApiError("bad-input", "SKILL.md is larger than 1 MiB");
    const skill = checkLocalSkill(new TextDecoder("utf-8", { fatal: true }).decode(await readFile(source.real)));
    const project = await session.project(ctx, ctx.signal);
    const origin = await session.origin(ctx);
    const preview = safeText(skill.text.split("\n").slice(0, 25).join("\n"), 1_800);
    const warnings = [
      ...(source.outside ? ["The file is OUTSIDE the working directory."] : []),
      ...(!ctx.isProjectTrusted() ? ["Pi does not trust this project: the file comes from a repository you have not trusted."] : []),
    ];
    const agreed = await ctx.ui.confirm(
      `Send ${safeLine(skill.name, 60)} to Elitea?`,
      `${warnings.join("\n")}${warnings.length > 0 ? "\n\n" : ""}Import ${safeLine(source.given, 120)} (${skill.bytes} bytes, sha256 ${skill.sha256.slice(0, 16)}...) as a new skill in project ${safeLine(project.name, 80)} (#${project.id}) at ${safeLine(origin, 120)}. ${request.public ? "Then it is validated and you are asked again before anything becomes public." : "It stays in this project: nothing is made public."}\n` +
      `Only SKILL.md is sent; scripts/, references/ and assets/ next to it are not.\n\n${preview}`,
      { signal: ctx.signal },
    );
    if (!agreed) {
      ctx.ui.notify("Nothing was sent.", "info");
      return;
    }
    const client = await clientFor(ctx);
    const imported = await importSkill(client, project.id, skill.text, ctx.signal);
    if (imported.existing) {
      ctx.ui.notify(`The project already has a skill named ${safeLine(skill.name, 60)}. The server kept that skill and ignored the file, so nothing was published. Rename the skill in SKILL.md, or change the existing one in the web app.`, "warning");
      return;
    }
    const unused = imported.unusedKeys.length > 0 ? ` The server ignored these frontmatter keys: ${imported.unusedKeys.map((k) => safeLine(k, 40)).join(", ")}.` : "";
    if (!request.public) {
      ctx.ui.notify(`Imported ${safeLine(skill.name, 60)} into project ${safeLine(project.name, 80)} as skill #${imported.id}. It is not public. To publish it to the public catalog, run the command again with --public after renaming it, or publish it in the web app.${unused}`, "info");
      return;
    }
    const checked = await validateSkill(client, project.id, imported.id, imported.versionId, request.version, request.category, ctx.signal);
    if (checked.iconMissing) {
      // Pi cannot upload or bind an icon, so the server's own advice ("add a custom icon") cannot be followed here.
      const others = checked.critical.filter((line) => !line.startsWith("icon:"));
      const page = `${origin.replace(/\/+$/, "")}/app/${project.id}/skills/all/${encodeURIComponent(imported.id)}`;
      ctx.ui.notify(`The skill was imported as #${imported.id} but it is not published: it needs its own icon, and Pi cannot set one. Open ${page} (project ${safeLine(project.name, 80)}), add an icon to the skill, and publish it there.${others.length > 0 ? `\nAlso fix there:\n${others.join("\n")}` : ""}${unused}`, "warning");
      return;
    }
    if (checked.status === "FAIL" || !checked.token) {
      ctx.ui.notify(`The skill was imported as #${imported.id} but is not publishable (validation ${checked.status}):\n${checked.critical.join("\n") || "no detail"}\nFix SKILL.md and import again under another name, or edit the skill in the web app.${unused}`, "warning");
      return;
    }
    const go = await ctx.ui.confirm(
      "Make this skill PUBLIC?",
      `Validation ${checked.status}.${checked.warnings.length > 0 ? `\nWarnings:\n${checked.warnings.join("\n")}` : ""}\n\nPublish skill #${imported.id} as version ${request.version}${request.category ? ` in category ${safeLine(request.category, 40)}` : ""} to the public skill catalog of ${safeLine(origin, 120)}.\nAfter this the skill is visible to everyone on that deployment who can browse the public catalog, in every project, not only to this project. Its text and version name are shown there.`,
      { signal: ctx.signal },
    );
    if (!go) {
      ctx.ui.notify(`Not made public. The skill stays in the project as #${imported.id}.${unused}`, "info");
      return;
    }
    const done = await publishSkill(client, project.id, imported.id, imported.versionId, { versionName: request.version, category: request.category, token: checked.token }, ctx.signal);
    ctx.ui.notify(`Published ${safeLine(skill.name, 60)} as version ${safeLine(done.versionName, 50)}${done.publicSkillId ? ` (public skill #${done.publicSkillId})` : ""}.${unused}`, "info");
  }

  pi.registerCommand("elitea-skill", {
    description: "Elitea skills: /elitea-skill sync | status | publish <path>",
    getArgumentCompletions: async (prefix) => {
      const [verb = "", ...rest] = prefix.trimStart().split(/\s+/);
      if (rest.length === 0) {
        const verbs = VERBS.filter((v) => v.startsWith(verb));
        return verbs.length > 0 ? verbs.map((v) => ({ value: v === "publish" ? "publish " : v, label: v })) : null;
      }
      if (verb !== "publish" || rest.length !== 1) return null;
      const found = await pathCompletions(process.cwd(), rest[0] as string);
      return found.length > 0 ? found : null;
    },
    handler: async (args, ctx) => {
      const trimmed = args.trim();
      const verb = trimmed.split(/\s+/)[0] ?? "";
      try {
        if (verb === "sync") await sync(ctx);
        else if (verb === "status") ctx.ui.notify(await status(ctx), "info");
        else if (verb === "publish") await publish(ctx, trimmed.slice("publish".length));
        else ctx.ui.notify(USAGE, "warning");
      } catch (error) {
        ctx.ui.notify(errorText(error), "warning");
      }
    },
  });
}
