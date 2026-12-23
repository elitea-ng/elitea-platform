/**
 * REST client of the governed agent pages of the admin console (ADR-0039,
 * issue 4133): agent identity bindings, credential use grants and mandates,
 * and the two reads their create forms choose from. Every call is a
 * generated fetcher; this module peels the envelope and holds the keys.
 *
 * The three lists return no total. Each page asks for the newest
 * `GOVERNANCE_LIST_LIMIT` rows, the server's maximum, and says so when it
 * gets that many (`GovernanceList`): a pager needs a total.
 *
 * All records are references: no field holds a token, a secret or a key.
 */
import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';

import {
  approveAgentIdentityBinding,
  approveCredentialUseGrant,
  approveMandate,
  createAgentIdentityBinding,
  createMandate,
  listAgentIdentityBindings,
  listCredentialReferences,
  listCredentialUseGrants,
  listExternalAgentIdentities,
  listMandates,
  proposeCredentialUseGrant,
  repinAgentIdentityBinding,
  revokeAgentIdentityBinding,
  revokeCredentialUseGrant,
  revokeMandate,
  suspendAgentIdentityBinding,
  suspendCredentialUseGrant,
  suspendMandate,
} from '@/shared/api/generated/admin/admin';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import type {
  AgentIdentityBinding,
  AgentIdentityBindingCreate,
  CredentialReference,
  CredentialUseGrant,
  CredentialUseGrantCreate,
  ExternalAgentIdentity,
  Mandate,
  MandateCreate,
} from '@/shared/api/generated/model';
import { unwrapList } from '@/shared/api/unwrap';
import { wireId, type AgentId, type ProjectId } from '@elitea/client-core/ids';

export type {
  AgentIdentityBinding,
  AgentIdentityBindingCreate,
  CredentialUseGrant,
  CredentialUseGrantCreate,
  ExternalAgentIdentity,
  Mandate,
  MandateCreate,
};

/** The most rows one list call returns (`limit` in the contract). */
export const GOVERNANCE_LIST_LIMIT = 200;

const KEY = ['admin', 'agent-governance'] as const;

/** A transition of a binding, a grant or a mandate; only a binding is re-pinned. */
export type GovernanceAction = 'approve' | 'suspend' | 'revoke' | 'repin';

/** The project and state a list is narrowed to; an empty state is every state. */
export interface GovernanceFilter {
  readonly projectId: ProjectId | undefined;
  readonly state: string;
}

/**
 * Why a list did not load. `off`: the routes answer 404 because credential
 * governance is not enabled on the deployment. `forbidden`: the caller does
 * not hold the list's permission.
 */
export type GovernanceFailure = 'off' | 'forbidden' | 'error';

export function governanceFailure(error: unknown): GovernanceFailure | undefined {
  if (error === null || error === undefined) return undefined;
  if (!(error instanceof EliteaApiError) || error.failure.kind !== 'http') return 'error';
  if (error.failure.status === 404) return 'off';
  return error.failure.status === 403 ? 'forbidden' : 'error';
}

function stateParam(state: string): { state?: string } {
  return state === '' ? {} : { state };
}

function projectParam(projectId: ProjectId | undefined): { tenant_project_id?: number } {
  return projectId === undefined ? {} : { tenant_project_id: wireId(projectId) };
}

/**
 * One change can move other records (a binding stops its mandates), so all
 * three lists reload. They reload after a failure too: a refusal can mean the
 * row is out of date, and a lost answer can hide a change that was made.
 */
function refresh(queryClient: QueryClient): Promise<void> {
  return queryClient.invalidateQueries({ queryKey: KEY });
}

/* ── agent identities ──────────────────────────────────────────────────── */

export function useAgentIdentities(filter: GovernanceFilter, enabled = true) {
  return useQuery({
    queryKey: [...KEY, 'identities', filter.projectId ?? 0, filter.state],
    enabled,
    queryFn: async (): Promise<AgentIdentityBinding[]> =>
      unwrapList(
        await listAgentIdentityBindings({
          ...projectParam(filter.projectId),
          ...stateParam(filter.state),
          limit: GOVERNANCE_LIST_LIMIT,
        }),
        'listAgentIdentityBindings',
      ),
  });
}

export function useCreateAgentIdentity() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: AgentIdentityBindingCreate) => createAgentIdentityBinding(body),
    onSettled: () => refresh(queryClient),
  });
}

const BINDING_CALLS = {
  approve: approveAgentIdentityBinding,
  suspend: suspendAgentIdentityBinding,
  revoke: revokeAgentIdentityBinding,
  repin: repinAgentIdentityBinding,
} as const;

export function useAgentIdentityAction() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ action, row }: { readonly action: GovernanceAction; readonly row: AgentIdentityBinding }): Promise<unknown> =>
      BINDING_CALLS[action](row.id),
    onSettled: () => refresh(queryClient),
  });
}

/** The external identities of one agent, for the create form. */
export function useExternalIdentityChoices(projectId: ProjectId | undefined, applicationId: AgentId | undefined) {
  return useQuery({
    queryKey: [...KEY, 'external', projectId ?? 0, applicationId ?? 0],
    enabled: projectId !== undefined && applicationId !== undefined,
    queryFn: async (): Promise<ExternalAgentIdentity[]> =>
      unwrapList(
        await listExternalAgentIdentities({
          ...projectParam(projectId),
          ...(applicationId === undefined ? {} : { application_id: wireId(applicationId) }),
          limit: GOVERNANCE_LIST_LIMIT,
        }),
        'listExternalAgentIdentities',
      ),
  });
}

/* ── credential use grants ─────────────────────────────────────────────── */

/** The grants of ONE project: the route has no cross-project list. */
export function useCredentialGrants(filter: GovernanceFilter) {
  return useQuery({
    queryKey: [...KEY, 'grants', filter.projectId ?? 0, filter.state],
    enabled: filter.projectId !== undefined,
    queryFn: async (): Promise<CredentialUseGrant[]> =>
      unwrapList(
        await listCredentialUseGrants(String(filter.projectId), { ...stateParam(filter.state), limit: GOVERNANCE_LIST_LIMIT }),
        'listCredentialUseGrants',
      ),
  });
}

export function useProposeCredentialGrant() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ projectId, body }: { readonly projectId: ProjectId; readonly body: CredentialUseGrantCreate }) =>
      proposeCredentialUseGrant(String(projectId), body),
    onSettled: () => refresh(queryClient),
  });
}

const GRANT_CALLS = {
  approve: approveCredentialUseGrant,
  suspend: suspendCredentialUseGrant,
  revoke: revokeCredentialUseGrant,
} as const;

export function useCredentialGrantAction() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ action, row }: { readonly action: Exclude<GovernanceAction, 'repin'>; readonly row: CredentialUseGrant }): Promise<unknown> =>
      GRANT_CALLS[action](String(row.tenant_project_id), row.id),
    onSettled: () => refresh(queryClient),
  });
}

/** What the grant form needs of a credential reference. */
export type CredentialReferenceChoice = Pick<
  CredentialReference,
  'id' | 'provider_type' | 'target_identity' | 'target_binding_id' | 'state'
>;

/**
 * The credential references of one project, for the grant form. Where a
 * credential is stored (its locator) is dropped here, so it never reaches the
 * query cache.
 */
export function useCredentialReferenceChoices(projectId: ProjectId) {
  return useQuery({
    queryKey: [...KEY, 'references', projectId],
    queryFn: async (): Promise<CredentialReferenceChoice[]> =>
      unwrapList<CredentialReference>(
        await listCredentialReferences({ project_id: wireId(projectId), limit: GOVERNANCE_LIST_LIMIT }),
        'listCredentialReferences',
      ).map(({ id, provider_type, target_identity, target_binding_id, state }) => ({
        id,
        provider_type,
        target_identity,
        target_binding_id,
        state,
      })),
  });
}

/* ── mandates ──────────────────────────────────────────────────────────── */

export function useMandates(filter: GovernanceFilter) {
  return useQuery({
    queryKey: [...KEY, 'mandates', filter.projectId ?? 0, filter.state],
    queryFn: async (): Promise<Mandate[]> =>
      unwrapList(
        await listMandates({ ...projectParam(filter.projectId), ...stateParam(filter.state), limit: GOVERNANCE_LIST_LIMIT }),
        'listMandates',
      ),
  });
}

export function useCreateMandate() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: MandateCreate) => createMandate(body),
    onSettled: () => refresh(queryClient),
  });
}

const MANDATE_CALLS = { approve: approveMandate, suspend: suspendMandate, revoke: revokeMandate } as const;

export function useMandateAction() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ action, row }: { readonly action: Exclude<GovernanceAction, 'repin'>; readonly row: Mandate }): Promise<unknown> =>
      MANDATE_CALLS[action](row.id),
    onSettled: () => refresh(queryClient),
  });
}
