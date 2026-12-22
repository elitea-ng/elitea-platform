/**
 * Edit user roles and delete mutations.
 *
 * The generated admin hooks (`useUserUpdate`, `useUserDelete`, etc.) are all
 * `useQuery`-based, because orval emits a query hook per operation. To perform
 * mutations we wrap the raw fetcher functions (`userUpdate`, `userDelete`)
 * with `useMutation` from `@tanstack/react-query`.
 *
 * These used to carry a "the Go handlers are live no-ops — they always return
 * the user list regardless of HTTP method" note. That was true and is no
 * longer (#130): PUT and DELETE now reach real handlers
 * (services/elitea-main/internal/api/v2/eliteacore/users_write.go). The bodies
 * below are unchanged — the server was aligned to what this file already sent,
 * `{userId, roles}` with role NAMES and a comma-joined id list for a batch —
 * so if you change either shape, change both.
 *
 * Ported from `apps/elitea-ui/src/[fsd]/features/settings/lib/hooks/useEditUser.hooks.js`.
 */
import { useCallback } from 'react';

import { useMutation, useQueryClient } from '@tanstack/react-query';

import { userDelete, userList, userUpdate, getUserListQueryKey } from '@/shared/api/generated/admin/admin';
import type { UserRecord } from '@/shared/api/generated/model';
import { unwrapListPage } from '@/shared/api/unwrap';
import { t } from '@/shared/i18n';

export interface UseEditUserOptions {
  projectId: string | null;
  onSuccess: () => void;
  onError: (error: unknown) => void;
}

/** Hook for editing a single user's roles. */
export function useEditUser({ projectId, onSuccess, onError }: UseEditUserOptions) {
  const queryClient = useQueryClient();

  const mutation = useMutation({
    mutationFn: ({ userId, roles }: { userId: string; roles: string[] }) =>
      userUpdate(projectId ?? '', { userId, roles }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: getUserListQueryKey(projectId ?? '') });
      onSuccess();
    },
    onError: (error: unknown) => {
      onError(error);
    },
  });

  // `mutation.mutate` is reference-stable across renders (react-query v5); the
  // whole `mutation` object is not. Depending on the object made `saveUser` a
  // fresh function every render, which propagated all the way to
  // `EditUserRolesDialog`'s `originalRoles` prop identity.
  const { mutate } = mutation;
  const saveUser = useCallback(
    (userId: string, roles: string[]) => {
      mutate({ userId, roles });
    },
    [mutate],
  );

  return { saveUser, isLoading: mutation.isPending };
}

/** Page through the member list until every wanted id is found or the list ends (1000 is the most a page holds). */
async function readMembers(project: string, wanted: readonly string[]): Promise<Map<string, UserRecord>> {
  const byId = new Map<string, UserRecord>();
  for (let offset = 0; wanted.some((id) => !byId.has(id)); offset += 1000) {
    const page = unwrapListPage<UserRecord>(await userList(project, { limit: 1000, offset }), 'userList');
    for (const member of page.rows) byId.set(String(member.id), member);
    if (page.rows.length === 0 || offset + page.rows.length >= page.total) break;
  }
  return byId;
}

/** A batch role edit that changed some members and not others; the message names both. */
export class BatchRoleEditError extends Error {
  readonly changed: readonly string[];
  readonly failed: readonly string[];

  constructor(changed: readonly string[], failed: readonly string[], reason?: string) {
    super(
      [
        changed.length > 0
          ? t('entities.user.batchChanged', 'Roles were changed for: {{names}}.', { names: changed.join(', ') })
          : '',
        t('entities.user.batchFailed', 'Roles were NOT changed for: {{names}}.', { names: failed.join(', ') }),
        reason ?? '',
      ]
        .filter((part) => part !== '')
        .join(' '),
    );
    this.name = 'BatchRoleEditError';
    this.changed = changed;
    this.failed = failed;
  }
}

/** Hook for editing roles of multiple users at once (batch edit). */
export function useBatchEditUsers({
  userIds,
  projectId,
  onSuccess,
  onError,
}: UseEditUserOptions & { userIds: string[] }) {
  const queryClient = useQueryClient();

  const mutation = useMutation({
    // The server REPLACES a user's role set and has no version or If-Match on the write, so the roles
    // each member holds NOW are read right before the save, and the ones the dialog does not offer (the
    // internal `system` role) are sent back with the chosen ones. Members that keep the same extra roles
    // go in one request. If some requests fail, the admin is told who was changed and who was not.
    mutationFn: async ({ roles, offered }: { roles: string[]; offered: readonly string[] }) => {
      const project = projectId ?? '';
      const byId = await readMembers(project, userIds);
      const label = (id: string): string => byId.get(id)?.name || byId.get(id)?.email || id;
      const gone = userIds.filter((id) => !byId.has(id));
      const groups = new Map<string, { ids: string[]; extra: string[] }>();
      for (const id of userIds) {
        const member = byId.get(id);
        if (member === undefined) continue;
        const extra = [...new Set(member.roles ?? [])].filter((role) => !offered.includes(role) && !roles.includes(role)).sort();
        const key = extra.join('\u0000');
        const group = groups.get(key) ?? { ids: [], extra };
        group.ids.push(id);
        groups.set(key, group);
      }
      const batches = [...groups.values()];
      const results = await Promise.allSettled(
        batches.map((group) =>
          userUpdate(project, { userId: group.ids.join(','), roles: [...roles, ...group.extra] }),
        ),
      );
      const changed = batches.filter((_, index) => results[index]?.status === 'fulfilled').flatMap((group) => group.ids);
      const failed = [...batches.filter((_, index) => results[index]?.status === 'rejected').flatMap((group) => group.ids), ...gone];
      if (failed.length === 0) return changed;
      const firstFailure = results.find((result): result is PromiseRejectedResult => result.status === 'rejected');
      throw new BatchRoleEditError(
        changed.map(label),
        failed.map(label),
        firstFailure?.reason instanceof Error ? firstFailure.reason.message : undefined,
      );
    },
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: getUserListQueryKey(projectId ?? '') });
      onSuccess();
    },
    onError: (error: unknown) => {
      // A partial batch changed some members: the list must show it.
      void queryClient.invalidateQueries({ queryKey: getUserListQueryKey(projectId ?? '') });
      onError(error);
    },
  });

  const { mutate } = mutation;
  const saveUsers = useCallback(
    (roles: string[], offered: readonly string[]) => {
      mutate({ roles, offered });
    },
    [mutate],
  );

  return { saveUsers, isLoading: mutation.isPending };
}

/** Hook for deleting users. */
export function useDeleteUsers({
  projectId,
  onSuccess,
  onError,
}: UseEditUserOptions & { userIds: string[] }) {
  const queryClient = useQueryClient();

  const mutation = useMutation({
    mutationFn: ({ ids }: { ids: number[] }) =>
      userDelete(projectId ?? '', { 'id[]': ids }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: getUserListQueryKey(projectId ?? '') });
      onSuccess();
    },
    onError: (error: unknown) => {
      onError(error);
    },
  });

  const { mutate } = mutation;
  const deleteUserIds = useCallback(
    (ids: number[]) => {
      mutate({ ids });
    },
    [mutate],
  );

  return { deleteUserIds, isLoading: mutation.isPending };
}
