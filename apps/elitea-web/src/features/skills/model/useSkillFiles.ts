import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import {
  deleteSkillFile,
  listSkillFiles,
  putSkillFile,
  renameSkillFile,
} from '../api/skillsApi';
import { skillQueryKeys } from './useSkills';

export const skillFileQueryKeys = {
  list: (projectId: string, skillId: string, versionId: string) =>
    ['skills', projectId, 'files', skillId, versionId] as const,
};

export function useSkillFiles(
  projectId: string | undefined,
  skillId: string | undefined,
  versionId: string | undefined,
) {
  const queryClient = useQueryClient();
  const enabled = Boolean(projectId && skillId && versionId);

  const list = useQuery({
    queryKey: skillFileQueryKeys.list(projectId ?? '', skillId ?? '', versionId ?? ''),
    queryFn: () => listSkillFiles(projectId ?? '', skillId ?? '', versionId ?? ''),
    enabled,
  });

  const invalidate = async (): Promise<void> => {
    if (!projectId) return;
    await queryClient.invalidateQueries({ queryKey: skillQueryKeys.all(projectId) });
    if (skillId && versionId) {
      await queryClient.invalidateQueries({
        queryKey: skillFileQueryKeys.list(projectId, skillId, versionId),
      });
    }
  };

  const put = useMutation({
    mutationFn: (args: { readonly path: string; readonly payload: File | string }) =>
      putSkillFile(projectId ?? '', skillId ?? '', versionId ?? '', args.path, args.payload),
    onSuccess: invalidate,
  });

  const rename = useMutation({
    mutationFn: (args: { readonly oldPath: string; readonly newPath: string }) =>
      renameSkillFile(projectId ?? '', skillId ?? '', versionId ?? '', args.oldPath, args.newPath),
    onSuccess: invalidate,
  });

  const remove = useMutation({
    mutationFn: (path: string) =>
      deleteSkillFile(projectId ?? '', skillId ?? '', versionId ?? '', path),
    onSuccess: invalidate,
  });

  return { list, put, rename, remove };
}
