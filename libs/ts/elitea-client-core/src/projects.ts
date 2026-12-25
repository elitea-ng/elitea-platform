/**
 * Project resolution for the Elitea resource tools.
 *
 * Contract 1.2 (client-tagged): read GET /social/author for the caller's
 * personal_project_id, list the accessible projects via
 * GET /projects/project/default/{public_project_id} (the nil GUID segment, which names no project),
 * then resolve the user's selection -> personal -> first non-suspended.
 * The selection persists in an extension state file scoped by deployment and
 * identity, and is re-validated when the session starts. Only a selection the
 * person made is saved, never the default.
 */
import { readFile, writeFile, mkdir, chmod } from "node:fs/promises";
import { dirname, join } from "node:path";
import { ApiClient, ApiError } from "./api.ts";
import { OVERRIDE_CODE } from "./binding.ts";
import { safeLine } from "./safe-text.ts";
import { NIL_OBJECT_ID, isOldNumberId, parseObjectId, type ObjectId } from "./ids.ts";

export interface ProjectInfo {
  id: ObjectId;
  name: string;
  suspended: boolean;
}

interface SelfAuthorProfile {
  id?: unknown;
  personal_project_id?: unknown;
}

interface ProjectState {
  origin: string;
  userId: string;
  selectedProjectId: ObjectId | null;
  /** The saved choice names a project by an old number: it cannot be used and is not replaced silently. */
  staleSelection: boolean;
}

const MAX_PROVISIONING_TRIES = 5;
const FIRST_RETRY_DELAY_MS = 1500;

function isNonEmptyString(value: unknown): value is string {
  return typeof value === "string" && value.trim().length > 0;
}

function parseProject(entry: unknown): ProjectInfo | null {
  if (typeof entry !== "object" || entry === null) return null;
  const record = entry as Record<string, unknown>;
  const id = parseObjectId(record.id);
  if (id === null) return null;
  const name = typeof record.name === "string" && record.name.trim().length > 0
    ? safeLine(record.name, 120)
    : `Project ${id.slice(0, 8)}…`;
  const suspended = record.suspended === true;
  return { id, name, suspended };
}

function stateFilePath(stateDir: string): string {
  return join(stateDir, "projects.json");
}

async function loadStateFile(stateDir: string): Promise<ProjectState | null> {
  try {
    const raw = await readFile(stateFilePath(stateDir), "utf8");
    const parsed = JSON.parse(raw) as Partial<ProjectState>;
    if (typeof parsed?.origin !== "string" || typeof parsed?.userId !== "string") return null;
    return {
      origin: parsed.origin,
      userId: parsed.userId,
      selectedProjectId: parseObjectId(parsed.selectedProjectId),
      staleSelection: parseObjectId(parsed.selectedProjectId) === null && isOldNumberId(parsed.selectedProjectId),
    };
  } catch {
    return null;
  }
}

async function saveStateFile(stateDir: string, state: ProjectState): Promise<void> {
  try {
    await mkdir(dirname(stateFilePath(stateDir)), { recursive: true, mode: 0o700 });
    const { origin, userId, selectedProjectId } = state;
    await writeFile(stateFilePath(stateDir), JSON.stringify({ origin, userId, selectedProjectId }, null, 2), { encoding: "utf8", mode: 0o600 });
    // `mode` applies only when the file is created; tighten an existing one.
    await chmod(stateFilePath(stateDir), 0o600);
  } catch {
    // Persistence is best-effort; the in-process resolution still works.
  }
}

/**
 * Where the project came from, first to last: a choice made in this session,
 * the `--elitea-project` flag, the repository's binding file, the person's
 * saved choice for the deployment, their personal project, the first usable one.
 */
export type ProjectSource = "session" | "flag" | "binding" | "selection" | "personal" | "first";

export interface Resolution {
  project: ProjectInfo | null;
  projects: ProjectInfo[];
  personalProjectId: ObjectId | null;
  /** The person (or the repository they bound) chose the project; it is not a default. */
  selected: boolean;
  source: ProjectSource;
}

/** A project that the flag or the repository names. It is checked against the projects the person can use. */
export interface ProjectOverride {
  projectId: ObjectId;
  source: "flag" | "binding";
  /** What names it, for a refusal. */
  label: string;
}

/** How long a resolution is reused before the project list is re-read. */
export const RESOLUTION_TTL_MS = 45_000;

export interface ResolverOptions {
  ttlMs?: number;
  now?: () => number;
  /** Delay between provisioning polls (tests shorten it). */
  retryDelayMs?: number;
  /** The flag or binding that names a project, read at each resolution; it wins over the saved choice. */
  override?: () => Promise<ProjectOverride | null>;
  /** How the person chooses a project again (shown when the saved choice is an old number). */
  chooseAgain?: string;
}

/** A 401/403 means "not signed in / not allowed", never "no usable project". */
function isAuthFailure(error: unknown): boolean {
  return error instanceof ApiError && (error.kind === "unauthenticated" || error.kind === "permission");
}

export class ProjectResolver {
  private cached: ProjectInfo | null = null;
  private cachedSource: ProjectSource = "selection";
  /** A project that the person switched to in this session while a flag or binding was active; it is not saved. */
  private sessionPick: ProjectInfo | null = null;
  private fresh: { at: number; value: Resolution } | null = null;
  /** Bumped by every reset or switch; a resolution that started before it is stale and not remembered. */
  private generation = 0;
  private readonly ttlMs: number;
  private readonly now: () => number;
  private readonly retryDelayMs: number;
  private readonly override: (() => Promise<ProjectOverride | null>) | undefined;
  private readonly chooseAgain: string;

  constructor(
    private readonly clientFor: () => ApiClient,
    private readonly stateDir: string,
    private readonly origin: string,
    options: ResolverOptions = {},
  ) {
    this.ttlMs = options.ttlMs ?? RESOLUTION_TTL_MS;
    this.now = options.now ?? Date.now;
    this.retryDelayMs = options.retryDelayMs ?? FIRST_RETRY_DELAY_MS;
    this.override = options.override;
    this.chooseAgain = options.chooseAgain ?? "Choose the project again.";
  }

  /**
   * Whether a flag or a binding is in force, so a switch must not rewrite the saved choice. A flag or
   * binding that cannot be used counts as in force: the person is leaving it by switching.
   */
  async hasOverride(): Promise<boolean> {
    try {
      return (await this.override?.()) != null;
    } catch {
      return true;
    }
  }

  /** The projects the person can use, whatever the flag or binding says (for the commands that repair them). */
  async available(signal?: AbortSignal): Promise<ProjectInfo[]> {
    return this.listProjects(this.clientFor(), signal);
  }

  /** Clear the in-process caches (session start, after a project switch). */
  resetCache(): void {
    this.cached = null;
    this.fresh = null;
    this.generation++;
  }

  /**
   * Keep a resolution for the TTL. Not remembered: one with no project (a
   * personal project may be provisioned any moment), and one that began before
   * a switch or reset (it would put the old project back).
   */
  private remember(value: Resolution, startedAt: number, profileKnown = true): Resolution {
    if (value.project !== null && profileKnown && startedAt === this.generation) {
      this.fresh = { at: this.now(), value };
    }
    return value;
  }

  async resolve(signal?: AbortSignal): Promise<Resolution> {
    const startedAt = this.generation;
    const client = this.clientFor();
    const list = await this.listProjects(client, signal);
    const profile = await this.waitForPersonalProject(client, signal);
    const personalProjectId = personalIdOf(profile);
    const userId = parseObjectId(profile?.id);
    const persisted = await loadStateFile(this.stateDir);

    const found = (project: ProjectInfo, source: ProjectSource, selected: boolean): Resolution => {
      this.cached = project;
      this.cachedSource = source;
      return this.remember({ project, projects: list, personalProjectId, selected, source }, startedAt, profile !== null);
    };

    const picked = this.sessionPick ? list.find((p) => p.id === this.sessionPick?.id && !p.suspended) : undefined;
    if (picked) return found(picked, "session", true);

    const override = await this.override?.();
    if (override) {
      const named = list.find((p) => p.id === override.projectId && !p.suspended);
      if (!named) {
        throw new ApiError("not-found", `${override.label} names project ${override.projectId}, which is not one of your projects or is suspended. Fix it, or switch with /elitea-project switch <id> for this session.`, undefined, OVERRIDE_CODE);
      }
      return found(named, override.source, true);
    }

    // A saved choice from a version that used numbers cannot be used. Another project must not stand in for it.
    // Such a version saved the person under an old number too, so that number is not compared with the person of now.
    if (persisted?.staleSelection && persisted.origin === this.origin && (persisted.userId === userId || isOldNumberId(persisted.userId))) {
      throw new ApiError("bad-input", `Your saved project choice names a project by an old number, which the platform no longer accepts. ${this.chooseAgain}`, undefined, OVERRIDE_CODE);
    }

    const canMatch = (entry: ProjectState | null): entry is ProjectState =>
      entry !== null &&
      entry.origin === this.origin &&
      entry.userId === userId &&
      list.some((p) => p.id === entry.selectedProjectId && !p.suspended);

    const selected = canMatch(persisted)
      ? list.find((p) => p.id === persisted.selectedProjectId) ?? null
      : null;
    if (selected) return found(selected, "selection", true);
    const personal = list.find((p) => p.id === personalProjectId && !p.suspended) ?? null;
    // Not saved: only a choice of the person is. A saved default would hide the
    // personal project from an account whose project was still being made.
    if (personal) return found(personal, "personal", false);
    const first = list.find((p) => !p.suspended) ?? null;
    if (first === null) {
      this.cached = null;
      return this.remember({ project: null, projects: list, personalProjectId, selected: false, source: "first" }, startedAt, profile !== null);
    }
    return found(first, "first", false);
  }

  async current(signal?: AbortSignal): Promise<Resolution> {
    const startedAt = this.generation;
    // Within the TTL a tool call costs no request at all; a suspended or lost
    // project is noticed at the next refresh (or a switch / session start).
    if (this.fresh && this.now() - this.fresh.at < this.ttlMs) return this.fresh.value;
    if (this.cached) {
      const client = this.clientFor();
      const list = await this.listProjects(client, signal);
      if (list.some((p) => p.id === this.cached?.id && !p.suspended)) {
        const profile = await this.fetchProfile(client, signal);
        const value: Resolution = { project: this.cached, projects: list, personalProjectId: personalIdOf(profile), selected: this.cachedSource !== "personal" && this.cachedSource !== "first", source: this.cachedSource };
        // A failed profile read says nothing: show the answer, do not keep it.
        return this.remember(value, startedAt, profile !== null);
      }
      this.cached = null;
    }
    return this.resolve(signal);
  }

  async switch(projectId: ObjectId, signal?: AbortSignal): Promise<ProjectInfo | null> {
    const client = this.clientFor();
    const list = await this.listProjects(client, signal);
    const match = list.find((p) => p.id === projectId);
    if (!match || match.suspended) return null;
    const profile = await this.fetchProfile(client, signal);
    const userId = parseObjectId(profile?.id);
    // Without the account id the choice cannot be saved for the right person; it still applies to this session.
    // A flag or a binding is in force: the switch is for this session, and the choice that other terminals share is left alone.
    const forced = await this.hasOverride();
    if (forced) this.sessionPick = match;
    else {
      // A choice made earlier in this session, while a flag or binding was in force, must not outlive this one.
      this.sessionPick = null;
      if (userId !== null) await saveStateFile(this.stateDir, { origin: this.origin, userId, selectedProjectId: match.id, staleSelection: false });
    }
    this.cached = match;
    this.cachedSource = forced ? "session" : "selection";
    this.fresh = null;
    this.generation++;
    return match;
  }

  private async listProjects(client: ApiClient, signal?: AbortSignal): Promise<ProjectInfo[]> {
    const rows = await client.get<unknown>(`/projects/project/default/${NIL_OBJECT_ID}`, { auth: true, signal });
    const list = Array.isArray(rows) ? rows : [];
    return list.map(parseProject).filter((p): p is ProjectInfo => p !== null);
  }

  /** One /social/author read. Auth failures propagate; anything else is "unknown". */
  private async fetchProfile(client: ApiClient, signal?: AbortSignal): Promise<SelfAuthorProfile | null> {
    try {
      return await client.get<SelfAuthorProfile>("/social/author", { auth: true, signal });
    } catch (error) {
      if (isAuthFailure(error) || signal?.aborted) throw error;
      return null;
    }
  }

  /** The personal project is provisioned asynchronously on first sign-in: poll briefly. */
  private async waitForPersonalProject(client: ApiClient, signal?: AbortSignal): Promise<SelfAuthorProfile | null> {
    let profile: SelfAuthorProfile | null = null;
    for (let attempt = 0; attempt < MAX_PROVISIONING_TRIES; attempt++) {
      if (signal?.aborted) return profile;
      profile = await this.fetchProfile(client, signal);
      if (profile === null || personalIdOf(profile) !== null) return profile;
      if (attempt < MAX_PROVISIONING_TRIES - 1) {
        await new Promise((resolve) => setTimeout(resolve, this.retryDelayMs * (attempt + 1)));
      }
    }
    return profile;
  }
}

function personalIdOf(profile: SelfAuthorProfile | null): ObjectId | null {
  const value = profile?.personal_project_id;
  if (!isNonEmptyString(value)) return null;
  return parseObjectId(value);
}
