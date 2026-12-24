/**
 * The OWNER-FACING half of "share a conversation by link": listing the links on
 * a conversation, publishing a new one, and revoking one.
 *
 * The anonymous half — the page a link-holder actually opens — is
 * `@/shared/api/sharedChatView`, and it is a separate module on purpose: these
 * three calls ride the app's authenticated client and its re-auth behaviour,
 * and that one must not.
 *
 * Loosely typed for the same reason `./conversationApi.ts` is: no OpenAPI
 * schema exists for this resource.
 */
import { useMutation, useQuery, type UseMutationResult, type UseQueryResult } from '@tanstack/react-query';

import { useGetPlatformSettings } from '@/shared/api/generated/admin/admin';
import type { PlatformSettings } from '@/shared/api/generated/model';
import { eliteaFetch } from '@/shared/api/generated/mutator';
import type { ChatId, ProjectId } from '@elitea/client-core/ids';

async function fetchData<T>(url: string, options?: RequestInit): Promise<T> {
  const envelope = await eliteaFetch<{ data: T }>(url, options);
  return envelope.data;
}

/**
 * One share link, as its owner sees it.
 *
 * THERE IS NO `token` FIELD, and its absence is deliberate rather than an
 * omission: the server stores only SHA-256 of the token
 * (`migrations/shared/0100_shared_chat_links.sql`), so the plaintext exists in
 * exactly one response — the create call's — and can never be listed again.
 * A UI that re-renders a copyable URL from a listing is therefore impossible
 * here by construction, which is the point.
 */
export interface SharedChatLink {
  readonly id: number;
  readonly scope: string;
  readonly has_password: boolean;
  readonly created_by?: string;
  readonly created_at: string;
  /** `null` for a link that never expires, which only a "never" platform setting allows (issue 3749). */
  readonly expires_at: string | null;
  readonly revoked_at?: string;
  readonly access_count: number;
  readonly last_accessed_at?: string;
  /** Server-derived: neither revoked nor past its expiry. */
  readonly active: boolean;
}

/** The create response, and the ONLY place a token ever appears. */
export interface SharedChatLinkCreated extends SharedChatLink {
  readonly token: string;
}

export const SHARED_CHAT_LINKS_QUERY_KEY = 'shared-chat-links';

export interface ListShareLinksParams {
  readonly projectId: ProjectId;
  readonly conversationId: ChatId;
}

// The three raw fetchers are module-private on purpose: the HOOKS below are
// this module's public surface, and every caller goes through them. Exporting
// both invites a second call path that skips the query-key invalidation the
// hooks own.
async function listShareLinks(params: ListShareLinksParams): Promise<readonly SharedChatLink[]> {
  const { projectId, conversationId } = params;
  return fetchData<readonly SharedChatLink[]>(`/elitea_core/shared_chat_links/prompt_lib/${String(projectId)}/${String(conversationId)}`);
}

export function useShareLinksQuery(params: ListShareLinksParams, enabled: boolean): UseQueryResult<readonly SharedChatLink[], unknown> {
  return useQuery({
    queryKey: [SHARED_CHAT_LINKS_QUERY_KEY, String(params.projectId), String(params.conversationId)],
    queryFn: () => listShareLinks(params),
    enabled,
  });
}

/**
 * `expiry` is one of the values the server admits, and the server also refuses
 * one longer than the platform's "Longest share-link lifetime" (issue 3749):
 * it refuses an unknown or too-long value rather than defaulting, so an option
 * this client invents becomes a 400 rather than a silently long-lived link.
 * `never` is admitted only while the setting is `never`.
 */
export type ShareLinkExpiry = '1h' | '1d' | '7d' | '30d' | '90d' | '1y' | 'never';

/** The platform setting `share_link_max_lifetime`. */
export type ShareLinkMaxLifetime = '1d' | '7d' | '30d' | '90d' | '1y' | 'never';

const EXPIRY_ORDER: readonly ShareLinkExpiry[] = ['1h', '1d', '7d', '30d', '90d', '1y', 'never'];

/** Reads the setting; a value this client does not know is the 30-day default. */
function parseShareLinkMaxLifetime(raw: unknown): ShareLinkMaxLifetime {
  return raw === '1d' || raw === '7d' || raw === '30d' || raw === '90d' || raw === '1y' || raw === 'never' ? raw : '30d';
}

/** The expiries a link may be created with under the setting: everything up to it, "never" only for `never`. */
export function shareLinkExpiriesWithin(max: ShareLinkMaxLifetime): readonly ShareLinkExpiry[] {
  return max === 'never' ? EXPIRY_ORDER : EXPIRY_ORDER.slice(0, EXPIRY_ORDER.indexOf(max) + 1);
}

/** The longest share-link lifetime of the platform settings; the 30-day default until they load. */
export function useShareLinkMaxLifetime(enabled: boolean): ShareLinkMaxLifetime {
  const query = useGetPlatformSettings({ query: { enabled } });
  // `.data.data`'s declared type includes the error envelope, which `eliteaFetch` throws instead of resolving.
  const settings = query.data?.data as PlatformSettings | undefined;
  return parseShareLinkMaxLifetime(settings?.share_link_max_lifetime);
}

export interface CreateShareLinkParams {
  readonly projectId: ProjectId;
  readonly conversationId: ChatId;
  readonly expiry: ShareLinkExpiry;
  readonly scope?: 'all' | 'partial';
  readonly password?: string;
  readonly message_group_ids?: readonly number[];
}

async function createShareLink(params: CreateShareLinkParams): Promise<SharedChatLinkCreated> {
  const { projectId, conversationId, ...body } = params;
  return fetchData<SharedChatLinkCreated>(`/elitea_core/shared_chat_links/prompt_lib/${String(projectId)}/${String(conversationId)}`, {
    method: 'POST',
    body: JSON.stringify(body),
    headers: { 'Content-Type': 'application/json' },
  });
}

export function useCreateShareLinkMutation(): UseMutationResult<SharedChatLinkCreated, unknown, CreateShareLinkParams> {
  return useMutation({ mutationFn: createShareLink });
}

export interface RevokeShareLinkParams {
  readonly projectId: ProjectId;
  readonly conversationId: ChatId;
  readonly linkId: number;
}

/**
 * Revoke is addressed by the link's ROW ID, not by its token — the client no
 * longer holds the token once the create response is gone, and the server
 * could not match a plaintext token against a stored hash-only row anyway.
 *
 * `eliteaFetch` is called directly rather than through `fetchData`: the route
 * answers 204 with no body, so unwrapping a `{data}` envelope would fail on
 * success.
 */
async function revokeShareLink(params: RevokeShareLinkParams): Promise<void> {
  const { projectId, conversationId, linkId } = params;
  await eliteaFetch<unknown>(`/elitea_core/shared_chat_link/prompt_lib/${String(projectId)}/${String(conversationId)}/${String(linkId)}`, { method: 'DELETE' });
}

export function useRevokeShareLinkMutation(): UseMutationResult<void, unknown, RevokeShareLinkParams> {
  return useMutation({ mutationFn: revokeShareLink });
}
