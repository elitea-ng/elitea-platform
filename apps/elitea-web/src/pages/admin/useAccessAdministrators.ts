/**
 * The state of the Administrators tab of Access (ADR-0059 decision 6; R3.9b,
 * issue 2615): every holder of an administration role, from
 * `GET /admin/access/roles` (R0.10b), and the change of one person's whole
 * set through the contract of R0.8b (`set_admin_role` with `role_names`).
 *
 * A role change is `critical`: it waits for the dangerous-action dialog of
 * R3.8b and goes out with its reason. The write runs through the read-only
 * wrapper's guard of the Access item, and its control is disabled for a
 * caller who lacks `admin.auth.users`, the permission the write is gated on.
 * Whether a role may be given or taken is the server's answer, from the role
 * definitions (`./accessAssignment`); a refusal the server still sends is
 * shown in its own words.
 */
import { useCallback, useState } from 'react';

import { useQueryClient } from '@tanstack/react-query';

import {
  getListAdministrationRoleHoldersQueryKey,
  useGetAccessRoleDefinitions,
  useListAdministrationRoleHolders,
} from '@/shared/api/generated/admin/admin';
import type { AccessRoleDefinition, AdministrationRoleHolder } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import type { AdminReason } from './adminDangerousAction';
import { ADMIN_ACTION_PERMISSION, ADMIN_ITEM } from './adminItemIds';
import { useAdminActionControl, useAdminWritable, type AdminWriteControlState } from './adminWriteAccess';
import { permissionMatrixFailureReason } from './api/adminRolesApi';
import { useSetAdminRoles } from './api/adminUsersApi';

export interface PendingRoleChange {
  readonly holder: AdministrationRoleHolder;
  readonly roleNames: readonly string[];
  /**
   * A role a SCIM group gives that this change also grants directly (issue
   * 2622); the set is then the person's set unchanged.
   */
  readonly directRole?: string;
}

export interface AccessAdministratorsState {
  readonly holders: readonly AdministrationRoleHolder[] | undefined;
  /** Either read is still in flight. */
  readonly reading: boolean;
  /** The first failed read, holders first. */
  readonly readError: unknown;
  readonly definitions: readonly AccessRoleDefinition[] | undefined;
  /** The control state of a role change: view only, or a caller without `admin.auth.users`. */
  readonly control: AdminWriteControlState;
  /** The person whose change is in flight. */
  readonly savingUserId: number | undefined;
  readonly pending: PendingRoleChange | undefined;
  readonly error: string;
  readonly onRequest: (holder: AdministrationRoleHolder, roleNames: readonly string[]) => void;
  /** Asks for a direct grant of a role a SCIM group gives the holder. */
  readonly onRequestDirect: (holder: AdministrationRoleHolder, roleName: string) => void;
  readonly onCancel: () => void;
  readonly onConfirm: (reason: AdminReason) => void;
  readonly onDismissError: () => void;
}

export function useAccessAdministrators(): AccessAdministratorsState {
  const queryClient = useQueryClient();
  const holdersQuery = useListAdministrationRoleHolders({
    query: { select: (response) => (response.status === 200 ? response.data.rows : undefined) },
  });
  const definitionsQuery = useGetAccessRoleDefinitions({
    query: { select: (response) => (response.status === 200 ? response.data.roles : undefined) },
  });
  const access = useAdminWritable(ADMIN_ITEM.access);
  const setRoles = access.guard(useSetAdminRoles());
  const control = useAdminActionControl(ADMIN_ACTION_PERMISSION.usersManage);
  const [pending, setPending] = useState<PendingRoleChange | undefined>(undefined);
  const [error, setError] = useState('');

  const onConfirm = useCallback(
    (reason: AdminReason) => {
      const change = pending;
      setPending(undefined);
      if (change === undefined) return;
      setError('');
      setRoles.mutate(
        {
          userId: change.holder.user_id,
          roleNames: change.roleNames,
          ...(change.directRole === undefined ? {} : { directRoleNames: [change.directRole] }),
          reason,
        },
        {
          onSettled: () => {
            void queryClient.invalidateQueries({ queryKey: getListAdministrationRoleHoldersQueryKey() });
          },
          onError: (failure) =>
            setError(
              permissionMatrixFailureReason(failure) ??
                t('pages.admin.users.error.roles', 'Failed to change the administration roles.'),
            ),
        },
      );
    },
    [pending, setRoles, queryClient],
  );

  const savingUserId = setRoles.isPending ? setRoles.variables?.userId : undefined;

  return {
    holders: holdersQuery.data,
    reading: holdersQuery.isPending || definitionsQuery.isPending,
    readError: holdersQuery.error ?? definitionsQuery.error,
    definitions: definitionsQuery.data,
    control,
    savingUserId,
    pending,
    error,
    onRequest: useCallback(
      (holder: AdministrationRoleHolder, roleNames: readonly string[]) => setPending({ holder, roleNames }),
      [],
    ),
    onRequestDirect: useCallback(
      (holder: AdministrationRoleHolder, roleName: string) =>
        setPending({ holder, roleNames: holder.roles.map((role) => role.name), directRole: roleName }),
      [],
    ),
    onCancel: useCallback(() => setPending(undefined), []),
    onConfirm,
    onDismissError: useCallback(() => setError(''), []),
  };
}
