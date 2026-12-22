/**
 * Project resolution for the Elitea resource tools.
 *
 * Contract 1.2 (client-tagged): read GET /social/author for the caller's
 * personal_project_id, list the accessible projects via
 * GET /projects/project/default/{public_project_id} (literal segment "1"),
 * then resolve the user's selection -> personal -> first non-suspended.
 * The selection persists in an extension state file scoped by deployment and
 * identity, and is re-validated when the session starts. Only a selection the
 * person made is saved, never the default.
 */
import { readFile, writeFile, mkdir, chmod } from "node:fs/promises";
import { dirname, join } from "node:path";
import { ApiClient, ApiError } from "./api.ts";
import { safeLine } from "./safe-text.ts";

export interface ProjectInfo {
  id: number;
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
  selectedProjectId: number | null;
}

const MAX_PROVISIONING_TRIES = 5;
const FIRST_RETRY_DELAY_MS = 1500;

function isNonEmptyString(value: unknown): value is string {
  return typeof value === "string" && value.trim().length > 0;
}

function parseProject(entry: unknown): ProjectInfo | null {
  if (typeof entry !== "object" || entry === null) return null;
  const record = entry as Record<string, unknown>;
  const id = typeof record.id === "number" ? record.id : typeof record.id === "string" ? Number(record.id) : NaN;
  if (!Number.isSafeInteger(id) || id <= 0) return null;
  const name = typeof record.name === "string" && record.name.trim().length > 0
    ? safeLine(record.name, 120)
    : `Project ${id}`;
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
      selectedProjectId: typeof parsed.selectedProjectId === "number" ? parsed.selectedProjectId : null,
    };
  } catch {
    return null;
  }
}

async function saveStateFile(stateDir: string, state: ProjectState): Promise<void> {
  try {
    await mkdir(dirname(stateFilePath(stateDir)), { recursive: true, mode: 0o700 });
    await writeFile(stateFilePath(stateDir), JSON.stringify(state, null, 2), { encoding: "utf8", mode: 0o600 });
    // `mode` applies only when the file is created; tighten an existing one.
    await chmod(stateFilePath(stateDir), 0o600);
  } catch {
    // Persistence is best-effort; the in-process resolution still works.
  }
}

export interface Resolution {
  project: ProjectInfo | null;
  projects: ProjectInfo[];
  personalProjectId: number | null;
  selected: boolean;
}

/** How long a resolution is reused before the project list is re-read. */
export const RESOLUTION_TTL_MS = 45_000;

export interface ResolverOptions {
  ttlMs?: number;
  now?: () => number;
  /** Delay between provisioning polls (tests shorten it). */
  retryDelayMs?: number;
}

/** A 401/403 means "not signed in / not allowed", never "no usable project". */
function isAuthFailure(error: unknown): boolean {
  return error instanceof ApiError && (error.kind === "unauthenticated" || error.kind === "permission");
}

export class ProjectResolver {
  private cached: ProjectInfo | null = null;
  private fresh: { at: number; value: Resolution } | null = null;
  /** Bumped by every reset or switch; a resolution that started before it is stale and not remembered. */
  private generation = 0;
  private readonly ttlMs: number;
  private readonly now: () => number;
  private readonly retryDelayMs: number;

  constructor(
    private readonly clientFor: () => ApiClient,
    private readonly stateDir: string,
    private readonly origin: string,
    options: ResolverOptions = {},
  ) {
    this.ttlMs = options.ttlMs ?? RESOLUTION_TTL_MS;
    this.now = options.now ?? Date.now;
    this.retryDelayMs = options.retryDelayMs ?? FIRST_RETRY_DELAY_MS;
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
    const userId = isNonEmptyString(profile?.id) ? profile.id : null;
    const persisted = await loadStateFile(this.stateDir);

    const canMatch = (entry: ProjectState | null): entry is ProjectState =>
      entry !== null &&
      entry.origin === this.origin &&
      entry.userId === userId &&
      list.some((p) => p.id === entry.selectedProjectId && !p.suspended);

    const selected = canMatch(persisted)
      ? list.find((p) => p.id === persisted.selectedProjectId) ?? null
      : null;
    if (selected) {
      this.cached = selected;
      return this.remember({ project: selected, projects: list, personalProjectId, selected: true }, startedAt, profile !== null);
    }
    const personal = list.find((p) => p.id === personalProjectId && !p.suspended) ?? null;
    if (personal) {
      // Not saved: only a choice of the person is. A saved default would hide the
      // personal project from an account whose project was still being made.
      this.cached = personal;
      return this.remember({ project: personal, projects: list, personalProjectId, selected: false }, startedAt, profile !== null);
    }
    const first = list.find((p) => !p.suspended) ?? null;
    this.cached = first;
    return this.remember({ project: first, projects: list, personalProjectId, selected: false }, startedAt, profile !== null);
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
        const value = { project: this.cached, projects: list, personalProjectId: personalIdOf(profile), selected: true };
        // A failed profile read says nothing: show the answer, do not keep it.
        return this.remember(value, startedAt, profile !== null);
      }
      this.cached = null;
    }
    return this.resolve(signal);
  }

  async switch(projectId: number, signal?: AbortSignal): Promise<ProjectInfo | null> {
    const client = this.clientFor();
    const list = await this.listProjects(client, signal);
    const match = list.find((p) => p.id === projectId);
    if (!match || match.suspended) return null;
    const profile = await this.fetchProfile(client, signal);
    const userId = isNonEmptyString(profile?.id) ? profile.id : null;
    // Without the account id the choice cannot be saved for the right person; it still applies to this session.
    if (userId !== null) await saveStateFile(this.stateDir, { origin: this.origin, userId, selectedProjectId: match.id });
    this.cached = match;
    this.fresh = null;
    this.generation++;
    return match;
  }

  private async listProjects(client: ApiClient, signal?: AbortSignal): Promise<ProjectInfo[]> {
    const rows = await client.get<unknown>("/projects/project/default/1", { auth: true, signal });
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

function personalIdOf(profile: SelfAuthorProfile | null): number | null {
  const value = profile?.personal_project_id;
  if (!isNonEmptyString(value)) return null;
  const id = Number(value);
  return Number.isSafeInteger(id) && id > 0 ? id : null;
}
