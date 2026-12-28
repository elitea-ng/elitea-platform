/**
 * REST client for the admin "Search and web providers" panel —
 * `/api/v2/console/web-providers` (#4199).
 *
 * A web search provider key (`tavily`, `firecrawl`, `brave_search`) is a
 * per-project credential that agents resolve at run freeze: the project's own,
 * else a shared one in the public project. This surface sets the shared one,
 * so an administrator does not have to switch to the public project to do it.
 * Which providers are ON is the Configuration section `web_search`
 * (`enabled_providers`), written through `adminConfigurationApi`, not here.
 *
 * The key is never on the wire more than once and never on the way back: the
 * listing says whether a key is SET and whether it is SEALED in the vault, and
 * a write answers the same report. Nothing is pre-filled, because nothing is
 * sent.
 *
 * Not generated: `orval` builds from `v2.yaml`, which does not describe the
 * admin-panel routes.
 */
import {
  useMutation,
  useQuery,
  useQueryClient,
  type UseMutationResult,
  type UseQueryResult,
} from '@tanstack/react-query';

import { EliteaApiError, eliteaFetch } from '@/shared/api/generated/mutator';
import { unwrapBody } from '@/shared/api/unwrap';

import { reasonFields, reasonHeaders, type Reasoned } from '../adminDangerousAction';
import type { ProjectId } from '@elitea/client-core/ids';

const WEB_PROVIDERS_URL = '/console/web-providers';

/** The action table keys of the two marked writes. */
export const WEB_PROVIDER_SET_ACTION = 'PUT /api/v2/console/web-providers/{provider}';
export const WEB_PROVIDER_DELETE_ACTION = 'DELETE /api/v2/console/web-providers/{provider}';

export interface WebProvider {
  /** The configuration type that holds the key, and the `{provider}` of the write routes. */
  readonly type: string;
  /** The id `web_search.enabled_providers` knows the provider by (`brave` for `brave_search`). */
  readonly provider_id: string;
  readonly label: string;
  /** Shodan: its terms allow a project's own key only, so no platform key can be set. */
  readonly per_project_only: boolean;
  /** DuckDuckGo instant answers: only an enable switch, no key. */
  readonly keyless: boolean;
  readonly key_set: boolean;
  /** False for a stored key that is not in the vault — a finding. */
  readonly sealed: boolean;
  readonly status_ok: boolean;
  readonly config_id?: string;
  readonly updated_at?: string;
}

export interface WebProviderList {
  readonly items: readonly WebProvider[];
  readonly public_project_id: ProjectId;
}

const webProviderKeys = { all: ['admin', 'webProviders'] as const };

/** `GET /console/web-providers`. */
export function useAdminWebProviders(): UseQueryResult<WebProviderList, Error> {
  return useQuery({
    queryKey: webProviderKeys.all,
    queryFn: async (): Promise<WebProviderList> => {
      const body = unwrapBody(await eliteaFetch<unknown>(WEB_PROVIDERS_URL)) as
        | { items?: WebProvider[]; public_project_id?: ProjectId }
        | undefined;
      return { items: body?.items ?? [], public_project_id: body?.public_project_id ?? '' };
    },
  });
}

export interface WebProviderKeyWrite {
  readonly type: string;
  readonly apiKey: string;
}

/**
 * `PUT /console/web-providers/{type}` — set or replace the platform key.
 *
 * A critical action: the reason travels in the body beside the key, which the
 * server takes out before it reads the rest.
 */
export function useSetAdminWebProviderKey(): UseMutationResult<void, Error, Reasoned<WebProviderKeyWrite>> {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async ({ type, apiKey, reason }) => {
      await eliteaFetch<unknown>(`${WEB_PROVIDERS_URL}/${encodeURIComponent(type)}`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ api_key: apiKey, ...reasonFields(WEB_PROVIDER_SET_ACTION, reason) }),
      });
    },
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: webProviderKeys.all });
    },
  });
}

/** `DELETE /console/web-providers/{type}` — withdraw the platform key. A project's own credential stays. */
export function useDeleteAdminWebProviderKey(): UseMutationResult<void, Error, Reasoned<{ type: string }>> {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async ({ type, reason }) => {
      await eliteaFetch<unknown>(`${WEB_PROVIDERS_URL}/${encodeURIComponent(type)}`, {
        method: 'DELETE',
        ...reasonHeaders(WEB_PROVIDER_DELETE_ACTION, reason),
      });
    },
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: webProviderKeys.all });
    },
  });
}

/** One verdict of the connection test; `message` is the server's own closed wording. */
export interface WebProviderTestResult {
  readonly success: boolean;
  readonly message: string;
}

function asTestResult(body: unknown): WebProviderTestResult | undefined {
  if (typeof body !== 'object' || body === null) return undefined;
  const record = body as Record<string, unknown>;
  if (typeof record['success'] !== 'boolean') return undefined;
  return { success: record['success'], message: typeof record['message'] === 'string' ? record['message'] : '' };
}

/**
 * `POST /console/web-providers/{type}/test` — a real round trip with the stored
 * key, which the server reads itself. The route answers its own 400 and 404 as
 * `{success:false,message}`; those resolve here, and anything else rejects.
 */
export function useTestAdminWebProviderKey(): UseMutationResult<WebProviderTestResult, Error, string> {
  return useMutation({
    mutationFn: async (type: string): Promise<WebProviderTestResult> => {
      try {
        const result = asTestResult(
          unwrapBody(await eliteaFetch<unknown>(`${WEB_PROVIDERS_URL}/${encodeURIComponent(type)}/test`, { method: 'POST' })),
        );
        if (result !== undefined) return result;
      } catch (error) {
        if (error instanceof EliteaApiError && error.failure.kind === 'http') {
          const result = asTestResult(error.failure.body);
          if (result !== undefined) return result;
        }
        throw error;
      }
      throw new Error(`admin web provider test: unrecognised response for ${type}`);
    },
  });
}
