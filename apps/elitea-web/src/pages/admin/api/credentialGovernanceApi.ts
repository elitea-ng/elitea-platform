/**
 * REST client of the credential governance Overview (ADR-0039 Amendment 2,
 * issue 4133): the runtime mode, its preflight, the history of changes and the
 * would-deny events. Every call is a generated fetcher; this module peels the
 * envelope and holds the query keys.
 *
 * The routes exist only while credential governance is on (404 otherwise) and
 * need `models.credential_governance.mode.manage` or `.approve`; the server
 * decides every call. A mode change needs a signed-in console session.
 */
import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';

import {
  cancelCredentialGovernanceChange,
  confirmCredentialGovernanceChange,
  declineCredentialGovernanceChange,
  getAgentDefinitionDigest,
  getCredentialGovernance,
  getCredentialGovernancePreflight,
  listCredentialGovernanceChanges,
  listCredentialGovernanceWouldDeny,
  proposeCredentialGovernanceChange,
} from '@/shared/api/generated/admin/admin';
import type {
  CredentialGovernanceChange,
  CredentialGovernanceChangeList,
  CredentialGovernanceChangeRequest,
  CredentialGovernancePreflight,
  CredentialGovernanceProposed,
  CredentialGovernanceState,
  CredentialGovernanceWouldDenyList,
} from '@/shared/api/generated/model';
import { unwrapBody } from '@/shared/api/unwrap';

import { reasonHeaders, type AdminReason } from '../adminDangerousAction';
import { wireId, type AgentId, type ProjectId, type VersionId } from '@elitea/client-core/ids';

export type {
  CredentialGovernanceChange,
  CredentialGovernanceChangeList,
  CredentialGovernancePreflight,
  CredentialGovernanceProposed,
  CredentialGovernanceState,
  CredentialGovernanceWouldDenyList,
};

/** The three modes, lowest first. */
export const GOVERNANCE_MODES = ['off', 'audit', 'enforce'] as const;
export type GovernanceMode = (typeof GOVERNANCE_MODES)[number];

/** Rows of the history and of the would-deny list shown at once. */
export const OVERVIEW_PAGE_SIZE = 10;

const KEY = ['admin', 'credential-governance'] as const;

/** Reads the body of an object answer out of the envelope or the bare body. */
function body<T>(response: unknown, context: string): T {
  const value = unwrapBody(response);
  if (typeof value !== 'object' || value === null) {
    throw new Error(`${context}: the server answered with an unrecognised body`);
  }
  return value as T;
}

/** Every change can move the state, the preflight, the history and the would-deny counts. */
function refresh(queryClient: QueryClient): Promise<void> {
  return queryClient.invalidateQueries({ queryKey: KEY });
}

export function useCredentialGovernanceState() {
  return useQuery({
    queryKey: [...KEY, 'state'],
    queryFn: async (): Promise<CredentialGovernanceState> =>
      body(await getCredentialGovernance(), 'getCredentialGovernance'),
  });
}

/** The checks of a move to `target`; not asked while no target is chosen. */
export function useCredentialGovernancePreflight(target: GovernanceMode | undefined) {
  return useQuery({
    queryKey: [...KEY, 'preflight', target ?? ''],
    enabled: target !== undefined,
    // A preflight is a reading of now: never reuse one for a decision.
    gcTime: 0,
    staleTime: 0,
    queryFn: async (): Promise<CredentialGovernancePreflight> =>
      body(
        await getCredentialGovernancePreflight({ target_mode: target ?? 'enforce' }),
        'getCredentialGovernancePreflight',
      ),
  });
}

export function useCredentialGovernanceChanges(offset: number) {
  return useQuery({
    queryKey: [...KEY, 'changes', offset],
    queryFn: async (): Promise<CredentialGovernanceChangeList> =>
      body(
        await listCredentialGovernanceChanges({ limit: OVERVIEW_PAGE_SIZE, offset }),
        'listCredentialGovernanceChanges',
      ),
  });
}

export function useCredentialGovernanceWouldDeny(offset: number, reason: string) {
  return useQuery({
    queryKey: [...KEY, 'would-deny', offset, reason],
    queryFn: async (): Promise<CredentialGovernanceWouldDenyList> =>
      body(
        await listCredentialGovernanceWouldDeny({
          limit: OVERVIEW_PAGE_SIZE,
          offset,
          ...(reason === '' ? {} : { reason }),
        }),
        'listCredentialGovernanceWouldDeny',
      ),
  });
}

export function useProposeCredentialGovernanceChange() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async ({
      request,
      reason,
    }: {
      readonly request: CredentialGovernanceChangeRequest;
      readonly reason: AdminReason;
    }): Promise<CredentialGovernanceProposed> =>
      body(
        await proposeCredentialGovernanceChange(
          request,
          reasonHeaders('POST /api/v2/admin/credential_governance/changes', reason),
        ),
        'proposeCredentialGovernanceChange',
      ),
    onSettled: () => refresh(queryClient),
  });
}

export type PendingDecision = 'confirm' | 'decline' | 'cancel';

export function useDecideCredentialGovernanceChange() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async ({
      decision,
      id,
      acknowledged,
      reason,
    }: {
      readonly decision: PendingDecision;
      readonly id: string;
      readonly acknowledged?: number;
      readonly reason: AdminReason;
    }): Promise<CredentialGovernanceChange> => {
      switch (decision) {
        case 'confirm':
          return body(
            await confirmCredentialGovernanceChange(
              id,
              acknowledged === undefined ? {} : { acknowledged_would_deny_count: acknowledged },
              reasonHeaders('POST /api/v2/admin/credential_governance/changes/{id}:confirm', reason),
            ),
            'confirmCredentialGovernanceChange',
          );
        case 'decline':
          return body(
            await declineCredentialGovernanceChange(
              id,
              reasonHeaders('POST /api/v2/admin/credential_governance/changes/{id}:decline', reason),
            ),
            'declineCredentialGovernanceChange',
          );
        case 'cancel':
          return body(
            await cancelCredentialGovernanceChange(
              id,
              reasonHeaders('POST /api/v2/admin/credential_governance/changes/{id}:cancel', reason),
            ),
            'cancelCredentialGovernanceChange',
          );
      }
    },
    onSettled: () => refresh(queryClient),
  });
}

/** The definition digest of an agent version, for the identity form. */
export async function fetchDefinitionDigest(
  projectId: ProjectId,
  applicationId: AgentId,
  versionId: VersionId,
): Promise<string> {
  const answer = body<{ digest?: unknown }>(
    await getAgentDefinitionDigest({ project_id: wireId(projectId), application_id: wireId(applicationId), version_id: wireId(versionId) }),
    'getAgentDefinitionDigest',
  );
  if (typeof answer.digest !== 'string' || answer.digest === '') {
    throw new Error('getAgentDefinitionDigest: the server answered with no digest');
  }
  return answer.digest;
}
