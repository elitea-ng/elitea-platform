import type { QueryClient } from '@tanstack/react-query';

import { sessionApiClient, type ApiClient } from '@/api/client';
import { unwrap } from '@/api/errors';
import { queryKeys } from '@/api/queries/keys';
import { parseObjectId, type ObjectId } from '@/api/ids';

/** The person's own choice (`personalization`, the web's Default Modules): Web search in every new chat. Absent is off. */
const DEFAULT_SEARCH_KEY = 'default_web_search_enabled';
/** The toolkit types that search the web; the platform's own first. */
const SEARCH_TYPES = ['web', 'tavily'];
/** A new chat never waits longer than this for the answer: it then starts without search. */
const PATIENCE_MS = 3000;

/** The toolkit a new model chat starts with: the project's web search, when the person turned it on; else null. */
export async function fetchDefaultSearchToolkit(projectId: ObjectId, client: ApiClient = sessionApiClient(), signal?: AbortSignal): Promise<ObjectId | null> {
  const profile: unknown = await unwrap(client.GET('/social/author', { signal }));
  const choices = (profile as { personalization?: unknown } | null)?.personalization;
  if ((choices as Record<string, unknown> | null | undefined)?.[DEFAULT_SEARCH_KEY] !== true) return null;
  const { data, response } = await client.GET('/elitea_core/tools/prompt_lib/{project_id}', {
    params: { path: { project_id: projectId }, query: { type: SEARCH_TYPES, limit: 100, offset: 0 } },
    signal,
  });
  if (!response.ok) return null;
  const rows = Array.isArray(data?.rows) ? data.rows : [];
  for (const type of SEARCH_TYPES) {
    const id = parseObjectId(rows.find((row) => row?.type === type)?.id);
    if (id !== null) return id;
  }
  return null;
}

const options = (projectId: ObjectId) => ({
  queryKey: queryKeys.defaultSearch(projectId),
  queryFn: ({ signal }: { signal: AbortSignal }) => fetchDefaultSearchToolkit(projectId, sessionApiClient(), signal),
  staleTime: 60_000,
  retry: false,
});

/** Reads it while the person types, so that Send does not wait. */
export function prefetchDefaultSearch(queryClient: QueryClient, projectId: ObjectId): void {
  void queryClient.prefetchQuery(options(projectId));
}

/** The answer for Send: null when it cannot be read in time. A chat always starts, with or without search. */
export async function defaultSearchToolkit(queryClient: QueryClient, projectId: ObjectId): Promise<ObjectId | null> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const late = new Promise<null>((resolve) => {
    timer = setTimeout(() => resolve(null), PATIENCE_MS);
  });
  try {
    return await Promise.race([queryClient.fetchQuery(options(projectId)), late]);
  } catch {
    return null;
  } finally {
    clearTimeout(timer);
  }
}
