/**
 * Project resolution for the Elitea resource tools.
 *
 * Contract 1.2 (client-tagged): read GET /social/author for the caller's
 * personal_project_id, list the accessible projects via
 * GET /projects/project/default/{public_project_id} (literal segment "1"),
 * then resolve the user's selection -> personal -> first non-suspended.
 * The selection persists in an extension state file scoped by deployment and
 * identity, and is re-validated when the session starts.
 */
import { readFile, writeFile, mkdir } from "node:fs/promises";
import { dirname, join } from "node:path";
import { ApiClient } from "./api.ts";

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
    ? record.name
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
    await mkdir(dirname(stateFilePath(stateDir)), { recursive: true });
    await writeFile(stateFilePath(stateDir), JSON.stringify(state, null, 2), "utf8");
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

export class ProjectResolver {
  private cached: ProjectInfo | null = null;

  constructor(
    private readonly clientFor: () => ApiClient,
    private readonly stateDir: string,
    private readonly origin: string,
  ) {}

  /** Clear the in-process cache (session start, after a project switch). */
  resetCache(): void {
    this.cached = null;
  }

  async resolve(signal?: AbortSignal): Promise<Resolution> {
    const client = this.clientFor();
    const list = await this.listProjects(client, signal);
    const personalProjectId = await this.personalProjectId(client, signal);
    const persisted = await loadStateFile(this.stateDir);
    const userId = await this.currentUserId(client, signal);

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
      return { project: selected, projects: list, personalProjectId, selected: true };
    }
    const personal = list.find((p) => p.id === personalProjectId && !p.suspended) ?? null;
    if (personal) {
      this.cached = personal;
      await saveStateFile(this.stateDir, { origin: this.origin, userId: userId ?? "", selectedProjectId: personal.id });
      return { project: personal, projects: list, personalProjectId, selected: false };
    }
    const first = list.find((p) => !p.suspended) ?? null;
    this.cached = first;
    if (first) await saveStateFile(this.stateDir, { origin: this.origin, userId: userId ?? "", selectedProjectId: first.id });
    return { project: first, projects: list, personalProjectId, selected: false };
  }

  async current(signal?: AbortSignal): Promise<Resolution> {
    if (this.cached) {
      // Revalidate against a fresh list — a suspended or lost project must not go stale silently.
      const client = this.clientFor();
      const list = await this.listProjects(client, signal);
      if (list.some((p) => p.id === this.cached?.id && !p.suspended)) {
        const personalProjectId = await this.personalProjectId(client, signal);
        return { project: this.cached, projects: list, personalProjectId, selected: true };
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
    const userId = await this.currentUserId(client, signal);
    await saveStateFile(this.stateDir, { origin: this.origin, userId: userId ?? "", selectedProjectId: match.id });
    this.cached = match;
    return match;
  }

  private async listProjects(client: ApiClient, signal?: AbortSignal): Promise<ProjectInfo[]> {
    const rows = await client.get<unknown>("/projects/project/default/1", { auth: true, signal });
    const list = Array.isArray(rows) ? rows : [];
    return list.map(parseProject).filter((p): p is ProjectInfo => p !== null);
  }

  private async currentUserId(client: ApiClient, signal?: AbortSignal): Promise<string | null> {
    try {
      const raw = await client.get<SelfAuthorProfile>("/social/author", { auth: true, signal });
      const id = raw?.id;
      return isNonEmptyString(id) ? id : null;
    } catch {
      return null;
    }
  }

  private async personalProjectId(client: ApiClient, signal?: AbortSignal): Promise<number | null> {
    for (let attempt = 0; attempt < MAX_PROVISIONING_TRIES; attempt++) {
      if (signal?.aborted) return null;
      let raw: SelfAuthorProfile | undefined;
      try {
        raw = await client.get<SelfAuthorProfile>("/social/author", { auth: true, signal });
      } catch {
        return null;
      }
      const value = raw?.personal_project_id;
      if (isNonEmptyString(value)) {
        const id = Number(value);
        if (Number.isSafeInteger(id) && id > 0) return id;
      }
      if (attempt < MAX_PROVISIONING_TRIES - 1) {
        const delay = FIRST_RETRY_DELAY_MS * (attempt + 1);
        await new Promise((resolve) => setTimeout(resolve, delay));
      }
    }
    return null;
  }
}
