/**
 * The project's own skills, for the "~" menu's "Project skills" section: every
 * skill of the conversation's project (`listSkills`, page by page), read when
 * an agent's composer mounts and cached 30 s. Read up front, not when the menu
 * opens: a `~Name` typed or pasted without opening the menu must still resolve
 * to its id at send. The chat request names a picked
 * one by id; elitea-main reads it again itself under the caller's permissions,
 * so a skill listed here and gone (or hidden) by the send is refused there
 * (`project_skill_unknown`), never applied from this list's text.
 */
import { useCallback, useMemo } from 'react';

import { useQuery, useQueryClient } from '@tanstack/react-query';

import { getListSkillsQueryKey, listSkills } from '@/shared/api/generated/skills/skills';
import { unwrapListPage } from '@/shared/api/unwrap';

interface SkillRow {
  id?: unknown;
  name?: unknown;
  description?: unknown;
  /** `{foreign, state}` (client contract 1.63): what the project trusts of the skill's text. */
  trust?: { state?: unknown } | null;
  /** Client contract 1.134: `false` when the skill's frontmatter says `user-invocable: false`. */
  user_invocable?: unknown;
  /** Client contract 1.134: the skill's `argument-hint` frontmatter. */
  argument_hint?: unknown;
}

/** One project skill the menu offers. */
export interface ProjectSkillEntry {
  readonly id: string;
  readonly name: string;
  readonly description?: string | undefined;
  /** The skill was written in another project and this one has not trusted its text (`trust.state`, client contract 1.63). */
  readonly untrusted?: boolean;
  /** `false` when the skill's frontmatter says `user-invocable: false` (client contract 1.134): the menus do not offer it. Absent is true, all a server before 1.134 says. */
  readonly userInvocable?: boolean;
  /** The skill's `argument-hint` (client contract 1.134), shown beside it in the menus. */
  readonly argumentHint?: string;
}

/** One page of the project's skills (the server's largest). */
const PAGE_SIZE = 100;
/** The most of the project's skills read, in pages: past it the rest are not offered. */
const MAX_SKILLS = 1000;

async function readProjectSkills(projectId: string): Promise<SkillRow[]> {
  const rows: SkillRow[] = [];
  for (let page = 1; rows.length < MAX_SKILLS; page += 1) {
    const read = unwrapListPage<SkillRow>(await listSkills(projectId, { page, page_size: PAGE_SIZE }), 'chatInput.projectSkills');
    rows.push(...read.rows);
    if (read.rows.length < PAGE_SIZE || rows.length >= read.total) break;
  }
  return rows.slice(0, MAX_SKILLS);
}

/** The row's invocation fields (client contract 1.134): only a plain `false` hides a skill, and a blank hint is none. */
function invocationOf(row: SkillRow): Pick<ProjectSkillEntry, 'userInvocable' | 'argumentHint'> {
  const hint = typeof row.argument_hint === 'string' ? row.argument_hint.trim() : '';
  return { ...(row.user_invocable === false ? { userInvocable: false } : {}), ...(hint !== '' ? { argumentHint: hint } : {}) };
}

/**
 * The project's skills a person may invoke (client contract 1.134, issue 3895): a skill whose frontmatter says
 * `user-invocable: false` is not offered by the "~" menu or the "+" menu, and a typed `~Name` of one is not sent by
 * id. One already pinned to the conversation stays in the "+" menu (`keepIds`), so it can still be switched off.
 */
export function invocableEntries(project: readonly ProjectSkillEntry[], keepIds: ReadonlySet<string> = new Set()): readonly ProjectSkillEntry[] {
  return project.filter((entry) => entry.userInvocable !== false || keepIds.has(entry.id));
}

function toEntries(rows: readonly SkillRow[]): readonly ProjectSkillEntry[] {
  return rows.flatMap((row): ProjectSkillEntry[] =>
    typeof row.name === 'string' && row.name.trim() !== '' && (typeof row.id === 'number' || typeof row.id === 'string')
      ? [
          {
            id: String(row.id),
            name: row.name,
            ...(typeof row.description === 'string' && row.description !== '' ? { description: row.description } : {}),
            ...(row.trust?.state === 'untrusted' ? { untrusted: true } : {}),
            ...invocationOf(row),
          },
        ]
      : [],
  );
}

export interface ProjectSkillList {
  /** `[]` while `enabled` is false, while the read is in flight and when it fails. */
  readonly entries: readonly ProjectSkillEntry[];
  /** Whether `entries` is the project's list (always true without a project: there is nothing to read). */
  readonly ready: boolean;
  /** The list, read now if it is not cached; rejects when the read fails. */
  readonly resolve: () => Promise<readonly ProjectSkillEntry[]>;
}

export function useProjectSkillList(projectId: string | undefined, enabled: boolean): ProjectSkillList {
  const usable = projectId !== undefined && projectId !== '';
  const queryClient = useQueryClient();
  const options = useMemo(
    () => ({
      queryKey: [...getListSkillsQueryKey(projectId ?? ''), 'chatInput.all'] as const,
      queryFn: () => readProjectSkills(projectId ?? ''),
      staleTime: 30_000,
    }),
    [projectId],
  );
  const query = useQuery({ ...options, enabled: usable && enabled });
  const entries = useMemo(() => (usable ? toEntries(query.data ?? []) : []), [usable, query.data]);
  const resolve = useCallback(async () => (usable ? toEntries(await queryClient.query(options)) : []), [usable, queryClient, options]);
  return { entries, ready: !usable || query.isSuccess, resolve };
}
