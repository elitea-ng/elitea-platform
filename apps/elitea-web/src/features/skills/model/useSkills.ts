import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import type { SkillImportRequest, SkillListPage, SkillRecord } from './types';
import {
  createSkill,
  createSkillVersion,
  deleteSkill,
  deleteSkillVersion,
  fetchSkill,
  fetchSkills,
  generateSkillDraft,
  importSkill,
  restoreSkillVersion,
  setDefaultSkillVersion,
  updateSkill,
} from '../api/skillsApi';
import type { VersionId } from '@elitea/client-core/ids';

export const skillQueryKeys = {
  all: (projectId: string) => ['skills', projectId] as const,
  list: (projectId: string, query: string) => ['skills', projectId, 'list', query] as const,
  detail: (projectId: string, skillId: string, versionId?: string) =>
    ['skills', projectId, 'detail', skillId, versionId ?? 'default'] as const,
};

interface UpdateSkillMutationArgs {
  readonly skillId: string;
  readonly input: Parameters<typeof updateSkill>[2];
  readonly versionId?: string;
}

/** The skills page size of the list, and the server's largest (what "load all" reads). */
const LIST_PAGE_SIZE = 20;
const LARGEST_PAGE_SIZE = 100;
/** The most skills "load all" reads; past it a caller says so. */
const SKILLS_LOAD_ALL_MAX = 500;

/**
 * The project's skills, a page at a time: `fetchNextPage` ADDS the next page to
 * the ones read, a new `query` starts again at the first, and a failed later
 * page leaves the pages already read in `data` (#3778's defect class: a list
 * that stopped at its first page). Under `skillQueryKeys.all`, so every save
 * and delete refetches it.
 */
export function useSkills(projectId: string | undefined, query: string) {
  return useInfiniteQuery({
    queryKey: [...skillQueryKeys.list(projectId ?? '', query), 'pages'] as const,
    initialPageParam: 1,
    queryFn: ({ pageParam }) =>
      fetchSkills(projectId ?? '', { query, page: pageParam, pageSize: LIST_PAGE_SIZE, sortBy: 'created_at', sortOrder: 'desc' }),
    getNextPageParam: (last: SkillListPage) => (last.page < last.totalPages ? last.page + 1 : undefined),
    enabled: projectId !== undefined,
  });
}

/** The skills of every page read so far, each once (a skill created meanwhile can move a row onto the next page). */
export function flattenSkillPages(pages: readonly SkillListPage[] | undefined): SkillRecord[] {
  const seen = new Set<string>();
  return (pages ?? []).flatMap((page) => page.items).filter((skill) => !seen.has(skill.id) && Boolean(seen.add(skill.id)));
}

export interface AllSkills {
  readonly items: readonly SkillRecord[];
  /** The project has more skills than {@link SKILLS_LOAD_ALL_MAX}: `items` stops there. */
  readonly truncated: boolean;
}

/**
 * Every skill of the project, for a picker that must offer them all (the
 * Marketplace install binds a requirement to one). It reads pages of 100 up
 * to {@link SKILLS_LOAD_ALL_MAX} and says when it stopped there.
 */
export function useAllSkills(projectId: string | undefined) {
  return useQuery({
    queryKey: [...skillQueryKeys.all(projectId ?? ''), 'all'] as const,
    queryFn: async (): Promise<AllSkills> => {
      const items: SkillRecord[] = [];
      let more = true;
      for (let page = 1; more && items.length < SKILLS_LOAD_ALL_MAX; page += 1) {
        const read = await fetchSkills(projectId ?? '', { page, pageSize: LARGEST_PAGE_SIZE, sortBy: 'created_at', sortOrder: 'desc' });
        items.push(...read.items);
        more = read.page < read.totalPages && read.items.length > 0;
      }
      return { items: items.slice(0, SKILLS_LOAD_ALL_MAX), truncated: more || items.length > SKILLS_LOAD_ALL_MAX };
    },
    enabled: projectId !== undefined,
  });
}

export function useSkill(projectId: string | undefined, skillId: string | undefined, versionId?: string) {
  return useQuery({
    queryKey: skillQueryKeys.detail(projectId ?? '', skillId ?? '', versionId),
    queryFn: () => fetchSkill(projectId ?? '', skillId ?? '', versionId),
    enabled: projectId !== undefined && skillId !== undefined,
  });
}

export function useSkillMutations(projectId: string | undefined) {
  const queryClient = useQueryClient();
  const invalidate = async (): Promise<void> => {
    if (projectId) await queryClient.invalidateQueries({ queryKey: skillQueryKeys.all(projectId) });
  };

  return {
    create: useMutation({
      mutationFn: (input: Parameters<typeof createSkill>[1]) => createSkill(projectId ?? '', input),
      onSuccess: invalidate,
    }),
    update: useMutation({
      mutationFn: (args: UpdateSkillMutationArgs) =>
        updateSkill(projectId ?? '', args.skillId, args.input, args.versionId),
      onSuccess: invalidate,
    }),
    createVersion: useMutation({
      mutationFn: (args: {
        readonly skillId: string;
        readonly input: Parameters<typeof createSkillVersion>[2];
      }) => createSkillVersion(projectId ?? '', args.skillId, args.input),
      onSuccess: invalidate,
    }),
    remove: useMutation({
      mutationFn: (args: { readonly skillId: string; readonly versionId?: string }) =>
        deleteSkill(projectId ?? '', args.skillId, args.versionId),
      onSuccess: invalidate,
    }),
    setDefault: useMutation({
      mutationFn: (args: { readonly skillId: string; readonly versionId: VersionId }) =>
        setDefaultSkillVersion(projectId ?? '', args.skillId, args.versionId),
      onSuccess: invalidate,
    }),
    restoreVersion: useMutation({
      mutationFn: (args: { readonly skillId: string; readonly versionId: VersionId }) =>
        restoreSkillVersion(projectId ?? '', args.skillId, args.versionId),
      onSuccess: invalidate,
    }),
    deleteVersion: useMutation({
      mutationFn: (args: { readonly skillId: string; readonly versionId: string }) =>
        deleteSkillVersion(projectId ?? '', args.skillId, args.versionId),
      onSuccess: invalidate,
    }),
    generate: useMutation({
      mutationFn: (description: string) => generateSkillDraft(projectId ?? '', description),
    }),
    importFile: useMutation({
      mutationFn: (request: SkillImportRequest) => importSkill(projectId ?? '', request),
      onSuccess: invalidate,
    }),
  };
}
