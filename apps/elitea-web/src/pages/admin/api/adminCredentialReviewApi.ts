/**
 * REST client for `Console › Credential inventory` and `Console › Permission
 * trimming` (ADR-0044 decision 5, #1501). The orval operations come from the
 * spec; this module holds the envelope peel, the filters and the two
 * one-click actions (revoke a credential, remove an unused permission), each
 * audited server-side.
 */
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import {
  listAdminPermissionTrimming,
  listCredentialInventory,
  removeAdminPermissionTrimmingItem,
  revokeInventoryCredential,
} from '@/shared/api/generated/admin/admin';
import type {
  CredentialInventoryList,
  CredentialKind,
  CredentialRevokeRequest,
  CredentialRevokeResult,
  ListAdminPermissionTrimmingParams,
  ListCredentialInventoryParams,
  PermissionTrimmingRemoveRequest,
  PermissionTrimmingRemoveResult,
  PermissionTrimmingReport,
} from '@/shared/api/generated/model';
import { unwrapBody } from '@/shared/api/unwrap';

import { reasonFields, type AdminReason } from '../adminDangerousAction';
import { parseObjectId } from '@elitea/client-core/ids';


/** The inventory filters as typed; blank means "any". */
export type InventoryFilters = {
  readonly kind: CredentialKind | '';
  readonly projectId: string;
  readonly stale: 'any' | 'stale' | 'fresh';
};

export const EMPTY_INVENTORY_FILTERS: InventoryFilters = {
  kind: '',
  projectId: '',
  stale: 'any',
};

function adminProjectId(value: string): string | undefined {
  return parseObjectId(value.trim()) ?? undefined;
}

/** A whole number of days as typed, or `undefined`. */
function adminDays(value: string): number | undefined {
  const trimmed = value.trim();
  if (!/^[1-9]\d*$/.test(trimmed)) return undefined;
  const days = Number(trimmed);
  return Number.isSafeInteger(days) ? days : undefined;
}

/** The query parameters of a filter set; a project id that is not a GUID is left out. */
function inventoryParams(filters: InventoryFilters): ListCredentialInventoryParams {
  const projectId = adminProjectId(filters.projectId);
  return {
    ...(filters.kind === '' ? {} : { kind: filters.kind }),
    ...(projectId === undefined ? {} : { project_id: projectId }),
    ...(filters.stale === 'any' ? {} : { stale: filters.stale === 'stale' }),
  };
}

function inventoryBody(response: unknown): CredentialInventoryList {
  const body = unwrapBody(response);
  if (typeof body === 'object' && body !== null && Array.isArray((body as { rows?: unknown }).rows)) {
    return body as CredentialInventoryList;
  }
  throw new Error('credential inventory: the server answered with an unrecognised body');
}

const INVENTORY_KEY = ['admin', 'credential-inventory'] as const;
const TRIMMING_KEY = ['admin', 'permission-trimming'] as const;

export function useCredentialInventory(filters: InventoryFilters, page: { readonly limit: number; readonly offset: number }) {
  return useQuery({
    queryKey: [...INVENTORY_KEY, filters, page],
    queryFn: async () =>
      inventoryBody(
        await listCredentialInventory({
          ...inventoryParams(filters),
          ...page,
        }),
      ),
    placeholderData: keepPreviousData,
  });
}

/** A revocation: a dangerous action whose reason is the one the audit event records (ADR-0059 R3.8b). */
export interface AdminCredentialRevoke {
  readonly kind: CredentialRevokeRequest['kind'];
  readonly credentialId: string;
  readonly reason: AdminReason;
}

export function useRevokeCredential() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async ({ kind, credentialId, reason }: AdminCredentialRevoke) =>
      unwrapBody(
        await revokeInventoryCredential({
          kind,
          credential_id: credentialId,
          ...reasonFields('POST /api/v2/console/credential_inventory/revoke', reason),
        }),
      ) as CredentialRevokeResult,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: INVENTORY_KEY }),
  });
}

/** The trimming filters as typed; blank means "any" (the window: the policy's). */
export interface AdminTrimmingFilters {
  readonly projectId: string;
  readonly windowDays: string;
  readonly candidatesOnly: boolean;
}

export const EMPTY_TRIMMING_FILTERS: AdminTrimmingFilters = {
  projectId: '',
  windowDays: '',
  candidatesOnly: true,
};

function trimmingParams(filters: AdminTrimmingFilters): ListAdminPermissionTrimmingParams {
  const projectId = adminProjectId(filters.projectId);
  const window = adminDays(filters.windowDays);
  return {
    ...(projectId === undefined ? {} : { project_id: projectId }),
    ...(window === undefined || window > 365 ? {} : { window_days: window }),
    candidates_only: filters.candidatesOnly,
  };
}

function reportBody(response: unknown): PermissionTrimmingReport {
  const body = unwrapBody(response);
  if (typeof body === 'object' && body !== null && Array.isArray((body as { items?: unknown }).items)) {
    return body as PermissionTrimmingReport;
  }
  throw new Error('permission trimming: the server answered with an unrecognised body');
}

export function useAdminPermissionTrimming(filters: AdminTrimmingFilters) {
  return useQuery({
    queryKey: [...TRIMMING_KEY, filters],
    queryFn: async () => reportBody(await listAdminPermissionTrimming(trimmingParams(filters))),
    placeholderData: keepPreviousData,
  });
}

export function useRemoveAdminTrimmingItem() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (body: PermissionTrimmingRemoveRequest) =>
      unwrapBody(await removeAdminPermissionTrimmingItem(body)) as PermissionTrimmingRemoveResult,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: TRIMMING_KEY }),
  });
}
