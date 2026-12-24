import { eliteaFetch } from '@/shared/api/generated/mutator';
import { idOrNone, wireId, type SkillId, type VersionId, parseObjectId, type ObjectId } from '@elitea/client-core/ids';

/**
 * The agent↔skill link, as the Go service already serves it.
 *
 * Three routes, all of them live in `internal/api/router.go` today:
 *
 *  - `GET /elitea_core/application_skills/prompt_lib/{project}/{appVersionID}`
 *    — the skills attached to ONE agent version. Production calls exactly this
 *    URL from its own SKILLS section.
 *  - `GET /elitea_core/skills/prompt_lib/{project}` — the picker's list.
 *    Production calls it with
 *    `?sort_by=created_at&sort_order=desc&query=&limit=20&offset=0` when the
 *    "+ Skill" menu opens (measured read-only on next.elitea.ai 2026-09-06).
 *  - `PATCH /elitea_core/skill/prompt_lib/{project}/{skillID}` with a
 *    `has_relation` key — attach (201) or detach (200).
 *
 * The attach/detach route has no generated client: `has_relation` selects a
 * second operation inside the same handler
 * (`internal/api/v2/skills/handler.go` `updateSkillRelation`), which one
 * OpenAPI operation cannot express, so `v2.yaml` describes only the update. It
 * goes through `eliteaFetch` the way `features/skills` already reaches its own
 * un-spec'd routes, and carries its own hand-written manifest entry.
 */

interface Envelope<T> {
  readonly data: T;
}

function body<T>(envelope: unknown): T {
  return (envelope as Envelope<T>).data;
}

/** One skill, in the shape both read routes return. */
export interface AgentSkill {
  readonly id: SkillId;
  readonly name: string;
  readonly description?: string;
  readonly version_id?: VersionId;
  readonly version_name?: string;
  readonly versions?: readonly { readonly id: VersionId; readonly name: string }[];
}

/** The attached-skill half of the list envelope: which version each skill is attached at. */
interface AttachedVersionRow {
  readonly skill_id?: SkillId;
  readonly version_id?: VersionId | null;
  readonly version_name?: string;
}

interface SkillListEnvelope {
  readonly items?: readonly AgentSkill[];
  /** The agent's attachments, one row per skill, with the attached version. */
  readonly skills?: readonly AttachedVersionRow[];
  readonly total?: number;
}

/**
 * The skills attached to one agent version, out of the RAW
 * `listApplicationSkills` envelope.
 *
 * NOTE(#367): this route pointed at the project-wide skills List handler until
 * #367 and answered with EVERY skill in the project, at 200, in the same
 * envelope — so no caller could tell. It reads the attachment now.
 *
 * The query cache must hold the envelope, not this array: the generated
 * `useListApplicationSkills` (the instructions `/skill` mention, mounted in
 * the same agent editor) shares the query key, so caching the array here made
 * whichever query landed second read the other's shape — `attached.map is
 * not a function` on opening an agent. Callers pass this as `select`.
 */
export function selectAttachedSkills(envelope: unknown): readonly AgentSkill[] {
  const data = body<SkillListEnvelope | undefined>(envelope);
  const items = data?.items;
  if (!Array.isArray(items)) return [];
  // `items` describe the skills; the version each one is attached at is only in
  // the `skills` half of the same body (#4374).
  const attachedAt = new Map<ObjectId, AttachedVersionRow>();
  const attachments: readonly AttachedVersionRow[] = data?.skills ?? [];
  for (const row of attachments) {
    const skillId = parseObjectId(row.skill_id);
    if (skillId !== null) attachedAt.set(skillId, row);
  }
  return (items as readonly AgentSkill[]).map((item) => {
    // The server writes the id as a string; the picker and the cards compare it in one form.
    const id = parseObjectId(item.id);
    if (id === null) return item;
    const row = attachedAt.get(id);
    if (row === undefined) return { ...item, id };
    const versionId = idOrNone(row.version_id);
    return {
      ...item,
      id,
      ...(versionId !== undefined ? { version_id: versionId } : {}),
      ...(typeof row.version_name === 'string' ? { version_name: row.version_name } : {}),
    };
  });
}

/** One version of a skill, as the skill's detail lists it. */
export interface SkillVersionOption {
  readonly id: VersionId;
  readonly name: string;
}

/** The versions a skill has, for the attached card's version list. */
export async function fetchSkillVersions(projectId: string, skillId: SkillId): Promise<readonly SkillVersionOption[]> {
  // The server writes a version's id as a string; the attached row's version id has one form.
  const envelope = await eliteaFetch<
    Envelope<{ readonly versions?: readonly { readonly id: number | string; readonly name: string }[] }>
  >(`/elitea_core/skill/prompt_lib/${projectId}/${String(skillId)}`, { method: 'GET' });
  return (envelope.data.versions ?? [])
    .flatMap((version) => {
      const id = parseObjectId(version.id);
      return id === null ? [] : [{ id, name: version.name }];
    });
}

/**
 * The picker's list — the project's skills, newest first, as production asks
 * for them.
 *
 * `sort_by`/`sort_order`/`query` are NOT in the generated `ListSkillsParams`:
 * `v2.yaml` documents only `page` and `page_size` for this operation, while
 * the handler reads all five (`internal/api/v2/skills/handler.go`). The URL is
 * therefore built here rather than through the generated params type, which
 * would silently drop the three keys that make the picker searchable. The spec
 * gap is real and belongs to whoever owns `v2.yaml`; narrowing the request to
 * match the spec would make the search box do nothing.
 */
export async function fetchProjectSkills(projectId: string, query: string): Promise<readonly AgentSkill[]> {
  const params = new URLSearchParams({
    sort_by: 'created_at',
    sort_order: 'desc',
    limit: '20',
    offset: '0',
  });
  if (query !== '') params.set('query', query);
  const envelope = await eliteaFetch<Envelope<SkillListEnvelope>>(
    `/elitea_core/skills/prompt_lib/${projectId}?${params.toString()}`,
    { method: 'GET' },
  );
  return envelope.data.items ?? [];
}

export interface SkillAttachment {
  readonly skill_id: SkillId;
  readonly skill_version_id: VersionId;
  readonly skill_name: string;
  readonly version_name: string;
}

/**
 * Attaches one skill to one agent version.
 *
 * `skill_version_id` is REQUIRED by the server, and it is not optional in
 * practice either: both readers of the row LEFT JOIN `skill_versions` through
 * it and serve `COALESCE(instructions, '')`, and the run-time registry then
 * DROPS a skill whose instructions are blank. An attachment with no skill
 * version is a row the agent cannot see.
 */
export async function attachSkill(
  projectId: string,
  skillId: SkillId,
  entityVersionId: VersionId,
  skillVersionId: VersionId,
): Promise<SkillAttachment> {
  const envelope = await eliteaFetch<Envelope<SkillAttachment>>(
    `/elitea_core/skill/prompt_lib/${projectId}/${String(skillId)}`,
    {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        has_relation: true,
        entity_version_id: wireId(entityVersionId),
        entity_type: 'agent',
        skill_version_id: wireId(skillVersionId),
      }),
    },
  );
  return envelope.data;
}

export async function detachSkill(projectId: string, skillId: SkillId, entityVersionId: VersionId): Promise<void> {
  await eliteaFetch<Envelope<{ readonly ok: boolean }>>(
    `/elitea_core/skill/prompt_lib/${projectId}/${String(skillId)}`,
    {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      // `entity_type` rides along on the detach too: it is part of the row's
      // key `(entity_version_id, skill_id, entity_type)`, so omitting it
      // deletes nothing while answering 200.
      body: JSON.stringify({ has_relation: false, entity_version_id: wireId(entityVersionId), entity_type: 'agent' }),
    },
  );
}

/** A version switch detached the skill and could not attach it again, nor restore it. */
export class SkillDetachedError extends Error {
  constructor() {
    super('The skill was detached and could not be attached again. Add it from + Skill.');
  }
}

/**
 * Moves an attached skill to another of its versions.
 *
 * The server refuses a second attach of the same skill (409), so a switch is a
 * detach followed by an attach, the same two calls the old app's version
 * selector makes. If the attach fails the original attachment is put back, so
 * a refused switch does not leave the agent without the skill.
 */
export async function switchSkillVersion(
  projectId: string,
  skillId: SkillId,
  entityVersionId: VersionId,
  fromVersionId: VersionId | undefined,
  toVersionId: VersionId,
): Promise<void> {
  // Without the version it is attached at, a failed attach could not be undone and the agent
  // would lose the skill, so nothing is detached.
  if (fromVersionId === undefined) throw new Error('The skill version is not known, so it cannot be switched safely.');
  await detachSkill(projectId, skillId, entityVersionId);
  try {
    await attachSkill(projectId, skillId, entityVersionId, toVersionId);
  } catch (error) {
    // Put the original attachment back. If that fails too the skill is off the
    // agent, and the user is told so instead of seeing the old version again.
    const restored = await attachSkill(projectId, skillId, entityVersionId, fromVersionId).then(
      () => true,
      () => false,
    );
    if (!restored) throw new SkillDetachedError();
    throw error;
  }
}

/**
 * The cap the server enforces on the write side
 * (`MaxSkillsPerEntityVersion`, `internal/api/v2/skills/handler.go`) and the
 * number the panel renders as "n/50 skills added" (raised from 5, #2023).
 */
export const MAX_SKILLS_PER_AGENT = 50;
