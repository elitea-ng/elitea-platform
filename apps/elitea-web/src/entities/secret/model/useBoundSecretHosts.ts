/**
 * The secrets of the selected project that carry a list of allowed hosts, by
 * name (issue 4105). The toolkit editor reads it at Save to warn about a
 * toolkit that points such a secret at another host.
 *
 * Same gate as `useSecretFieldOptions`: the list is asked for only when the
 * caller holds the list permission, so a person who cannot list secrets gets no
 * request and no warning (the server still refuses the reference at run time).
 */
import { useMemo } from 'react';

import { usePermissionList } from '@/shared/api/generated/auth/auth';
import type { Permission } from '@/shared/api/generated/model';
import { readPersistedProject } from '@/shared/lib/selectedProjectPersistence';

import { useListSecretsQuery } from '../api/secretApi';
import { readSecretFieldGrants } from './useSecretFieldOptions';

export function useBoundSecretHosts(): ReadonlyMap<string, readonly string[]> {
  const projectId = readPersistedProject()?.id ?? '';
  const permissionQuery = usePermissionList(projectId, { query: { enabled: projectId !== '' } });
  const { canList } = readSecretFieldGrants(permissionQuery.data?.data as Permission[] | undefined);
  const listQuery = useListSecretsQuery(projectId, { enabled: projectId !== '' && canList });
  const secrets = listQuery.data;
  return useMemo(
    () => new Map((secrets ?? []).filter((secret) => secret.allowedHosts.length > 0).map((secret) => [secret.name, secret.allowedHosts])),
    [secrets],
  );
}
