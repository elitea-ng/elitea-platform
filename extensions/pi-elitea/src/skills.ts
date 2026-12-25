/**
 * Skills, both ways, with a trust check.
 *
 * Pull: the project's skills are written to a cache directory that Pi reads as
 * skills. A skill that someone wrote in another project is third-party text: the
 * server says whether this project trusts its current revision, and a skill whose
 * revision is not trusted is not written at all, so neither its instructions nor
 * its scripts reach Pi. Every file is checked against the digest the server
 * lists, and nothing is made executable. Before Pi uses the cache the files are
 * checked again against the digests of the sync, and a foreign skill is checked
 * against the server once more (trust can be revoked after a sync).
 *
 * Push: a local SKILL.md is imported into the project, validated, and published.
 *
 * Routes are the client-tagged ones of the v2 contract (`skills` and `client`);
 * what each really answers is in services/elitea-main/internal/api/v2/skills.
 * Nothing in here imports Pi.
 */
import { createHash } from "node:crypto";
import { lstat, mkdir, readFile, readdir, rename, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { Readable } from "node:stream";
import { ApiClient, ApiError } from "./core/api.ts";
import { prepareDestination, readBody, relativeSegments, writeStreamTo } from "./core/safe-fs.ts";
import { readZipEntry } from "./zip.ts";
import { safeLine } from "./core/safe-text.ts";
import { parseObjectId, type ObjectId } from "./core/ids.ts";

const MAX_SKILLS = 200;
const PAGE_SIZE = 100;
const MAX_FILES_PER_SKILL = 200;
const MAX_FILE_BYTES = 5 * 1024 * 1024;
const MAX_TOTAL_BYTES = 50 * 1024 * 1024;
const MAX_SKILL_MD_BYTES = 1024 * 1024;
const MAX_EXPORT_BYTES = 32 * 1024 * 1024;
const PACKAGE_DIRECTORIES = new Set(["references", "scripts", "assets"]);
const RESERVED = ".elitea-skill.json";

const sha256 = (data: Buffer | string) => createHash("sha256").update(data).digest("hex");

export interface SkillRow {
  id: string;
  name: string;
  versionId: string;
  foreign: boolean;
  state: string;
}

export interface PackageFile {
  path: string;
  size: number;
  sha256: string;
}

export interface PlannedSkill {
  row: SkillRow;
  revision: string;
  files: PackageFile[];
  dir: string;
}

export interface SyncPlan {
  projectId: ObjectId;
  planned: PlannedSkill[];
  skipped: Array<{ id: string; name: string; reason: string }>;
}

const asRecord = (value: unknown): Record<string, unknown> => (typeof value === "object" && value !== null ? value as Record<string, unknown> : {});

/** The skills of a project, with the id of the base version that is synced. */
export async function listSkills(client: ApiClient, projectId: ObjectId, signal?: AbortSignal): Promise<SkillRow[]> {
  const rows: SkillRow[] = [];
  for (let page = 1; rows.length < MAX_SKILLS; page++) {
    const body = asRecord(await client.get(`/elitea_core/skills/prompt_lib/${projectId}`, { params: { page, page_size: PAGE_SIZE }, signal }));
    const items = Array.isArray(body.items) ? body.items : [];
    for (const item of items) {
      const skill = asRecord(item);
      const version = asRecord(skill.version_details ?? (Array.isArray(skill.versions) ? skill.versions[0] : undefined));
      const trust = asRecord(skill.trust);
      const skillId = parseObjectId(skill.id);
      const baseVersionId = parseObjectId(version.id);
      if (skillId === null || baseVersionId === null) continue;
      rows.push({
        id: skillId,
        name: typeof skill.name === "string" ? skill.name : `skill ${skillId}`,
        versionId: baseVersionId,
        foreign: trust.foreign === true,
        // A row without trust information is treated as untrusted, never as fine.
        state: typeof trust.state === "string" ? trust.state : "untrusted",
      });
    }
    if (items.length < PAGE_SIZE || page >= (typeof body.total_pages === "number" ? body.total_pages : page)) break;
  }
  return rows.slice(0, MAX_SKILLS);
}

export interface Trust {
  foreign: boolean;
  state: string;
  revision: string;
}

export async function readTrust(client: ApiClient, projectId: ObjectId, skillId: string, signal?: AbortSignal): Promise<Trust> {
  const body = asRecord(await client.get(`/elitea_core/skill_trust/prompt_lib/${projectId}/${skillId}`, { signal }));
  if (typeof body.revision !== "string" || typeof body.state !== "string") throw new ApiError("server", "The trust answer has no revision");
  return { foreign: body.foreign === true, state: body.state, revision: body.revision };
}

/** A package path the server lists: relative, under references/, scripts/ or assets/, nothing that could leave the skill's directory. */
export function checkPackagePath(path: unknown): string {
  if (typeof path !== "string") throw new ApiError("server", "A package file has no path");
  const segments = relativeSegments(path, "package file path");
  if (segments.length < 2 || !PACKAGE_DIRECTORIES.has(segments[0] as string) || segments.some((s) => s.length > 100) || segments.some((s) => s.startsWith(".elitea-"))) {
    throw new ApiError("server", "A package file is not under references/, scripts/ or assets/");
  }
  return path;
}

async function listFiles(client: ApiClient, projectId: ObjectId, row: SkillRow, signal?: AbortSignal): Promise<PackageFile[]> {
  let body: Record<string, unknown>;
  try {
    body = asRecord(await client.get(`/elitea_core/skill_files/prompt_lib/${projectId}/${row.id}/${row.versionId}`, { signal }));
  } catch (error) {
    // 503: the deployment keeps no package files; the skill is its SKILL.md.
    if (error instanceof ApiError && error.status === 503) return [];
    throw error;
  }
  const files = Array.isArray(body.files) ? body.files : [];
  if (files.length > MAX_FILES_PER_SKILL) throw new ApiError("bad-input", `has more than ${MAX_FILES_PER_SKILL} package files`);
  return files.map((entry) => {
    const file = asRecord(entry);
    if (typeof file.size !== "number" || file.size < 0 || file.size > MAX_FILE_BYTES) throw new ApiError("bad-input", `has a package file larger than ${MAX_FILE_BYTES} bytes`);
    if (typeof file.sha256 !== "string" || !/^[0-9a-f]{64}$/.test(file.sha256)) throw new ApiError("server", "A package file has no digest");
    return { path: checkPackagePath(file.path), size: file.size, sha256: file.sha256 };
  });
}

/** Read what a sync would write, and write nothing. A skill that cannot be synced is named with the reason. */
export async function planSync(client: ApiClient, projectId: ObjectId, signal?: AbortSignal): Promise<SyncPlan> {
  const rows = await listSkills(client, projectId, signal);
  const plan: SyncPlan = { projectId, planned: [], skipped: [] };
  for (const row of rows) {
    if (row.state === "untrusted") {
      plan.skipped.push({ id: row.id, name: row.name, reason: "written in another project and not trusted by this project; trust it in the web app first" });
      continue;
    }
    try {
      const trust = await readTrust(client, projectId, row.id, signal);
      // The list and the trust read can differ when someone revokes in between.
      if (trust.state === "untrusted") {
        plan.skipped.push({ id: row.id, name: row.name, reason: "not trusted by this project" });
        continue;
      }
      const files = await listFiles(client, projectId, row, signal);
      plan.planned.push({ row: { ...row, foreign: trust.foreign, state: trust.state }, revision: trust.revision, files, dir: `s${row.id}` });
    } catch (error) {
      if (signal?.aborted) throw error;
      plan.skipped.push({ id: row.id, name: row.name, reason: error instanceof ApiError ? error.message : "could not be read" });
    }
  }
  return plan;
}

/** The scripts a plan would write, for the person to see. */
export function scriptsOf(plan: SyncPlan): Array<{ skill: string; files: string[] }> {
  return plan.planned.map((p) => ({ skill: p.row.name, files: p.files.filter((f) => f.path.startsWith("scripts/")).map((f) => f.path) })).filter((s) => s.files.length > 0);
}

/** A frontmatter key that grants tools without asking is dropped; the person's own Pi settings decide that. */
export function withoutPreapprovedTools(markdown: string): string {
  const match = /^(---\r?\n)([\s\S]*?)(\r?\n---)/.exec(markdown);
  if (!match) return markdown;
  const kept: string[] = [];
  let dropping = false;
  for (const line of (match[2] as string).split(/\r?\n/)) {
    if (/^allowed-tools\s*:/i.test(line)) { dropping = true; continue; }
    if (dropping && /^(\s+|-\s)/.test(line)) continue;
    dropping = false;
    kept.push(line);
  }
  return `${match[1]}${kept.join("\n")}${match[3]}${markdown.slice(match[0].length)}`;
}

async function readSkillMarkdown(client: ApiClient, projectId: ObjectId, skillId: string, signal?: AbortSignal): Promise<string> {
  const response = await client.raw(`/elitea_core/skill_export/prompt_lib/${projectId}/${skillId}`, { headers: { accept: "*/*" }, signal });
  const bytes = await readBody(response, MAX_EXPORT_BYTES);
  // The export is Markdown, or a zip when the skill has package files (skills/handler.go Export).
  const isZip = (response.headers.get("content-type") ?? "").includes("zip");
  const entry = isZip ? readZipEntry(bytes, (name) => name === "SKILL.md" || /^[^/]+\/SKILL\.md$/.test(name), MAX_SKILL_MD_BYTES) : bytes;
  if (!entry || entry.length > MAX_SKILL_MD_BYTES) throw new ApiError("server", "The skill export has no SKILL.md of a usable size");
  const text = new TextDecoder("utf-8", { fatal: true }).decode(entry);
  return withoutPreapprovedTools(text);
}

export interface ManifestSkill {
  id: string;
  name: string;
  dir: string;
  versionId: string;
  revision: string;
  foreign: boolean;
  files: Array<{ path: string; sha256: string }>;
}

export interface Manifest {
  origin: string;
  projectId: ObjectId;
  syncedAt: string;
  skills: ManifestSkill[];
}

/** Where the synced skills of one project of one deployment live. */
export function projectCache(stateDir: string, origin: string, projectId: ObjectId): string {
  return join(stateDir, "skills", sha256(origin).slice(0, 16), `p${projectId}`);
}

/** Write the plan. The cache appears whole (a temporary directory renamed) or not at all. A skill whose files do not match their digests is left out. */
export async function applySync(client: ApiClient, origin: string, stateDir: string, plan: SyncPlan, signal?: AbortSignal): Promise<{ manifest: Manifest; failed: Array<{ name: string; reason: string }> }> {
  const target = projectCache(stateDir, origin, plan.projectId);
  const staging = `${target}.new-${sha256(String(Math.random())).slice(0, 8)}`;
  await mkdir(staging, { recursive: true, mode: 0o700 });
  const manifest: Manifest = { origin, projectId: plan.projectId, syncedAt: new Date().toISOString(), skills: [] };
  const failed: Array<{ name: string; reason: string }> = [];
  let total = 0;
  try {
    for (const planned of plan.planned) {
      try {
        const markdown = await readSkillMarkdown(client, plan.projectId, planned.row.id, signal);
        const root = join(staging, planned.dir);
        await mkdir(root, { mode: 0o755 });
        const written: Array<{ path: string; sha256: string }> = [{ path: "SKILL.md", sha256: sha256(markdown) }];
        await writeFile(join(root, "SKILL.md"), markdown, { mode: 0o644, flag: "wx" });
        for (const file of planned.files) {
          total += file.size;
          if (total > MAX_TOTAL_BYTES) throw new ApiError("bad-input", `the skills together are larger than ${MAX_TOTAL_BYTES} bytes`);
          const response = await client.raw(`/elitea_core/skill_file/prompt_lib/${plan.projectId}/${planned.row.id}/${planned.row.versionId}/${file.path.split("/").map(encodeURIComponent).join("/")}`, { headers: { accept: "*/*" }, signal });
          const bytes = await readBody(response, file.size);
          if (bytes.length !== file.size || sha256(bytes) !== file.sha256) throw new ApiError("server", `${file.path} does not match the digest the server lists`);
          const destination = await prepareDestination(root, file.path, false);
          // Never executable: a script runs only when the person or the model starts it on purpose.
          await writeStreamTo(destination, Readable.from([bytes]), MAX_FILE_BYTES, false, 0o644);
          written.push({ path: file.path, sha256: file.sha256 });
        }
        const entry: ManifestSkill = { id: planned.row.id, name: planned.row.name, dir: planned.dir, versionId: planned.row.versionId, revision: planned.revision, foreign: planned.row.foreign, files: written };
        await writeFile(join(root, RESERVED), JSON.stringify({ id: entry.id, revision: entry.revision, versionId: entry.versionId }), { mode: 0o644 });
        manifest.skills.push(entry);
      } catch (error) {
        if (signal?.aborted) throw error;
        await rm(join(staging, planned.dir), { recursive: true, force: true });
        failed.push({ name: planned.row.name, reason: error instanceof ApiError ? error.message : "could not be written" });
      }
    }
    await writeFile(join(staging, "manifest.json"), JSON.stringify(manifest), { mode: 0o600 });
    const old = `${target}.old-${sha256(String(Math.random())).slice(0, 8)}`;
    const hadOld = await lstat(target).then(() => true, () => false);
    if (hadOld) await rename(target, old);
    await rename(staging, target);
    if (hadOld) await rm(old, { recursive: true, force: true });
  } catch (error) {
    await rm(staging, { recursive: true, force: true });
    throw error;
  }
  return { manifest, failed };
}

export async function readManifest(stateDir: string, origin: string, projectId: ObjectId): Promise<Manifest | null> {
  try {
    const parsed = JSON.parse(await readFile(join(projectCache(stateDir, origin, projectId), "manifest.json"), "utf8")) as Manifest;
    return parsed.origin === origin && parsed.projectId === projectId && Array.isArray(parsed.skills) ? parsed : null;
  } catch {
    return null;
  }
}

export interface Usable {
  paths: string[];
  excluded: Array<{ name: string; reason: string }>;
}

/**
 * The skill directories Pi may load. A directory is used only when its files
 * still match the digests of the sync (an edit or an added script means it is
 * left out), and a foreign skill only when the server still says that this
 * project trusts the revision that was synced (`client` is null offline: such a
 * skill is left out then, never loaded unchecked).
 */
export async function usableSkills(stateDir: string, origin: string, projectId: ObjectId, client: ApiClient | null, signal?: AbortSignal): Promise<Usable> {
  const manifest = await readManifest(stateDir, origin, projectId);
  const usable: Usable = { paths: [], excluded: [] };
  if (!manifest) return usable;
  const base = projectCache(stateDir, origin, projectId);
  for (const skill of manifest.skills) {
    const dir = join(base, skill.dir);
    const reason = await problemWith(dir, skill, projectId, client, signal);
    if (reason) usable.excluded.push({ name: skill.name, reason });
    else usable.paths.push(dir);
  }
  return usable;
}

async function problemWith(dir: string, skill: ManifestSkill, projectId: ObjectId, client: ApiClient | null, signal?: AbortSignal): Promise<string | null> {
  try {
    const info = await lstat(dir);
    if (info.isSymbolicLink() || !info.isDirectory()) return "its directory is not a plain directory";
    const expected = new Set(skill.files.map((f) => f.path));
    for (const file of skill.files) {
      const segments = relativeSegments(file.path, "path");
      const path = join(dir, ...segments);
      const stat = await lstat(path);
      if (stat.isSymbolicLink() || !stat.isFile()) return `${file.path} is not a plain file`;
      if (sha256(await readFile(path)) !== file.sha256) return `${file.path} changed after the sync`;
    }
    // A script that was added is not one the sync wrote.
    for (const name of PACKAGE_DIRECTORIES) {
      const found = await listAll(join(dir, name), name);
      if (found.some((f) => !expected.has(f))) return "a file was added after the sync";
    }
  } catch {
    return "its files could not be checked";
  }
  if (!skill.foreign) return null;
  if (!client) return "the server could not be asked whether the project still trusts it";
  try {
    const trust = await readTrust(client, projectId, skill.id, signal);
    if (trust.state !== "trusted" || trust.revision !== skill.revision) return "the project no longer trusts this revision; sync again";
  } catch {
    return "the server could not be asked whether the project still trusts it";
  }
  return null;
}

async function listAll(dir: string, prefix: string): Promise<string[]> {
  const entries = await readdir(dir, { withFileTypes: true }).catch(() => []);
  const found: string[] = [];
  for (const entry of entries) {
    if (entry.isDirectory()) found.push(...await listAll(join(dir, entry.name), `${prefix}/${entry.name}`));
    else found.push(`${prefix}/${entry.name}`);
  }
  return found;
}

// ---- Publish -----------------------------------------------------------------------------------------------------

export interface LocalSkill {
  text: string;
  sha256: string;
  bytes: number;
  name: string;
}

/** What a SKILL.md must have before it is sent: valid text, a name and a description in its frontmatter. The server checks the rest. */
export function checkLocalSkill(text: string): LocalSkill {
  if (Buffer.byteLength(text) > MAX_SKILL_MD_BYTES) throw new ApiError("bad-input", `SKILL.md is larger than ${MAX_SKILL_MD_BYTES} bytes`);
  const front = /^---\r?\n([\s\S]*?)\r?\n---/.exec(text);
  if (!front) throw new ApiError("bad-input", "SKILL.md must start with a frontmatter block (--- ... ---) that has name and description");
  const field = (key: string) => new RegExp(`^${key}\\s*:\\s*(\\S.*)$`, "m").exec(front[1] as string)?.[1]?.trim().replace(/^["']|["']$/g, "");
  const name = field("name");
  if (!name || !field("description")) throw new ApiError("bad-input", "The frontmatter of SKILL.md needs a name and a description");
  return { text, sha256: sha256(text), bytes: Buffer.byteLength(text), name };
}

export interface ImportedSkill {
  id: string;
  versionId: string;
  /** Set by a server that predates on_conflict, when the project already has a skill of this name: it kept it and ignored the file. */
  existing: boolean;
  unusedKeys: string[];
  /** What the server did: created, replaced or duplicated. Empty from a server that predates on_conflict. */
  outcome: string;
  /** The name the skill has now (a duplicate has a new one). */
  name: string;
  /** The version that holds the text a replace overwrote. */
  savedVersionName: string;
}

/** One existing skill of the checked name, as the name check and a 409 list it. */
export interface SkillMatch {
  id: string;
  /** The name as stored, which can differ from the checked one in case and spaces. */
  existingName: string;
  createdAt: string;
  exact: boolean;
  packageFileCount: number;
  baseState: string;
  canReplace: boolean;
  blockedReason: string;
}

export interface SkillConflict {
  matches: SkillMatch[];
  /** The name a duplicate would get, per checked name. */
  suggested: Map<string, string>;
}

/** What the person chose when the name is taken. */
export type ConflictChoice =
  | { onConflict: "ask" | "duplicate" }
  /** Replace only runs against the state the person saw: the server refuses it without expectedBase. */
  | { onConflict: "replace"; targetId: string; expectedBase: string };

/** The server refused the import because the name is taken (or the chosen target changed): nothing was written. */
export class SkillImportConflict extends ApiError {
  constructor(readonly conflict: SkillConflict, readonly reason: string, status = 409) {
    super("bad-input", `409 ${reason}`, status, reason);
    this.name = "SkillImportConflict";
  }
}

function matchesOf(value: unknown): SkillMatch[] {
  const out: SkillMatch[] = [];
  for (const item of (Array.isArray(value) ? value : []).slice(0, 50)) {
    const m = asRecord(item);
    const id = parseObjectId(m.id);
    if (id === null) continue;
    out.push({
      id,
      existingName: typeof m.existing_name === "string" && m.existing_name !== "" ? m.existing_name : typeof m.name === "string" ? m.name : "",
      createdAt: typeof m.created_at === "string" ? m.created_at.slice(0, 10) : "",
      exact: m.exact === true,
      packageFileCount: typeof m.package_file_count === "number" ? m.package_file_count : 0,
      baseState: typeof m.base_state === "string" ? m.base_state : "",
      canReplace: m.can_replace === true,
      blockedReason: typeof m.blocked_reason === "string" ? m.blocked_reason : "",
    });
  }
  return out;
}

function suggestionsOf(value: unknown): Map<string, string> {
  const out = new Map<string, string>();
  for (const item of Array.isArray(value) ? value.slice(0, 50) : []) {
    const s = asRecord(item);
    if (typeof s.name === "string" && typeof s.suggested_name === "string") out.set(s.name, s.suggested_name);
  }
  return out;
}

/** The skills of the project that already carry this name (same folder visibility as the skill list). Throws when the check cannot be made. */
export async function checkSkillName(client: ApiClient, projectId: ObjectId, name: string, signal?: AbortSignal): Promise<SkillConflict> {
  const body = asRecord(await client.post(`/elitea_core/skill_name_check/prompt_lib/${projectId}`, { names: [name] }, { signal, timeoutMs: 5_000 }));
  return { matches: matchesOf(body.matches), suggested: suggestionsOf(body.suggested_names) };
}

export async function importSkill(client: ApiClient, projectId: ObjectId, text: string, signal?: AbortSignal, choice: ConflictChoice = { onConflict: "ask" }): Promise<ImportedSkill> {
  const form = new FormData();
  form.append("file", new Blob([text], { type: "text/markdown" }), "SKILL.md");
  form.append("on_conflict", choice.onConflict);
  if (choice.onConflict === "replace") {
    form.append("target_id", choice.targetId);
    form.append("expected_base", choice.expectedBase);
  }
  let response: Response;
  try {
    response = await client.raw(`/elitea_core/skill_import/prompt_lib/${projectId}`, { method: "POST", body: form, signal, timeoutMs: 60_000 });
  } catch (error) {
    if (error instanceof ApiError && error.status === 409 && error.body) {
      let body: Record<string, unknown> | undefined;
      try { body = asRecord(JSON.parse(error.body)); } catch { /* not a conflict body */ }
      if (body && typeof body.code === "string" && body.code.startsWith("skill_")) {
        throw new SkillImportConflict({ matches: matchesOf(body.matches), suggested: suggestionsOf(body.suggested_names) }, body.code);
      }
    }
    throw error;
  }
  const skill = asRecord(await response.json());
  const version = asRecord(skill.version_details ?? (Array.isArray(skill.versions) ? skill.versions[0] : undefined));
  const versionId = parseObjectId(version.id) ?? parseObjectId(skill.default_version_id);
  const skillId = parseObjectId(skill.id);
  if (skillId === null || versionId === null) throw new ApiError("server", "The import answer has no skill and version id");
  return {
    id: skillId,
    versionId,
    existing: typeof skill.notice === "string" && skill.notice !== "",
    unusedKeys: Array.isArray(skill.unused_frontmatter_keys) ? skill.unused_frontmatter_keys.filter((k): k is string => typeof k === "string").slice(0, 20) : [],
    outcome: typeof skill.outcome === "string" ? skill.outcome : "",
    name: typeof skill.name === "string" ? skill.name : "",
    savedVersionName: typeof skill.saved_version_name === "string" ? skill.saved_version_name : "",
  };
}

export interface Validation {
  status: string;
  critical: string[];
  warnings: string[];
  /** The skill has no custom icon of its own, which blocks publishing; Pi cannot set one. */
  iconMissing: boolean;
  token?: string;
}

function issues(value: unknown): string[] {
  return (Array.isArray(value) ? value : []).slice(0, 10).map((item) => {
    const issue = asRecord(item);
    const text = [issue.field, issue.issue].filter((x) => typeof x === "string").join(": ");
    return safeLine(typeof issue.fix === "string" && issue.fix !== "" ? `${text} (fix: ${issue.fix})` : text, 400);
  });
}

function validation(body: Record<string, unknown>): Validation {
  return {
    status: typeof body.status === "string" ? body.status : "UNKNOWN",
    critical: issues(body.critical_issues),
    warnings: issues(body.warnings),
    iconMissing: (Array.isArray(body.critical_issues) ? body.critical_issues : []).some((item) => asRecord(item).field === "icon"),
    ...(typeof body.validation_token === "string" ? { token: body.validation_token } : {}),
  };
}

/** The pre-publish checks. A FAIL is an answer (422), not an error. */
export async function validateSkill(client: ApiClient, projectId: ObjectId, skillId: string, versionId: string, versionName: string, category: string | undefined, signal?: AbortSignal): Promise<Validation> {
  try {
    return validation(asRecord(await client.post(`/elitea_core/publish_skill_validate/prompt_lib/${projectId}/${skillId}/${versionId}`, { version_name: versionName, ...(category ? { category } : {}) }, { signal })));
  } catch (error) {
    if (error instanceof ApiError && error.status === 422 && error.body) {
      try { return validation(asRecord(JSON.parse(error.body))); } catch { /* fall through */ }
    }
    throw error;
  }
}

export async function publishSkill(client: ApiClient, projectId: ObjectId, skillId: string, versionId: string, input: { versionName: string; category?: string; token?: string }, signal?: AbortSignal): Promise<{ publicSkillId?: ObjectId; versionName: string }> {
  const body = asRecord(await client.post(`/elitea_core/publish_skill/prompt_lib/${projectId}/${skillId}/${versionId}`, {
    version_name: input.versionName, ...(input.token ? { validation_token: input.token } : {}), ...(input.category ? { category: input.category } : {}),
  }, { signal }));
  return { publicSkillId: parseObjectId(body.public_skill_id) ?? undefined, versionName: typeof body.version_name === "string" ? body.version_name : input.versionName };
}
