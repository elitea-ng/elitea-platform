import { useMemo } from 'react';

import { usePermissionList } from '@/shared/api/generated/auth/auth';
import { useUserList } from '@/shared/api/generated/admin/admin';
import type { Permission } from '@/shared/api/generated/model';
import { PERMISSIONS } from '@/shared/lib/permissions';

/**
 * Whether the caller manages every member's webhooks in the project. The
 * server decides what a list holds; this only decides whether the owner
 * column, the owner filter and the project switch are worth drawing. A
 * member who somehow saw them would get the member's list and a 403.
 */
export function useCanManageWebhooks(project: string | undefined): boolean {
  const query = usePermissionList(project ?? '', { query: { enabled: project !== undefined } });
  return useMemo(() => {
    const permissions = query.data?.data as Permission[] | undefined;
    return permissions?.some((permission) => permission.enabled && permission.name === PERMISSIONS.inboundWebhooks.manage) === true;
  }, [query.data]);
}

export interface OwnerChoice {
  readonly id: string;
  readonly name: string;
}

/** The members of the project by id, for the owner column and the filter; empty until asked and loaded. */
export function useOwnerNames(project: string | undefined, enabled: boolean): { readonly names: ReadonlyMap<string, string>; readonly choices: readonly OwnerChoice[] } {
  const query = useUserList(project ?? '', { limit: 1000, offset: 0 }, { query: { enabled: enabled && project !== undefined, retry: false } });
  return useMemo(() => {
    const rows = (query.data?.data as { rows?: readonly { id: number | string; name?: string; email?: string }[] } | undefined)?.rows ?? [];
    const choices = rows.map((row) => ({ id: String(row.id), name: row.name ?? row.email ?? String(row.id) }));
    return { names: new Map(choices.map((choice) => [choice.id, choice.name])), choices };
  }, [query.data]);
}
