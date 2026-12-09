import { HttpResponse, http } from 'msw';
import type { HttpResponseResolver } from 'msw';

const LIST_PATH = '/api/v2/elitea_core/tools/prompt_lib/:projectId';
const DETAIL_PATH = '/api/v2/elitea_core/tool/prompt_lib/:projectId/:toolkitId';

function rowsOf(body: unknown): readonly Record<string, unknown>[] {
  if (typeof body !== 'object' || body === null) return [];
  const rows = (body as { readonly rows?: unknown }).rows;
  return Array.isArray(rows) ? (rows as Record<string, unknown>[]) : [];
}

/**
 * The toolkit list AND the single-toolkit read, from one list resolver.
 *
 * The editor reads its toolkit through `GET /tool/prompt_lib/{projectId}/{toolkitId}`
 * (issue 3390), the list page through the list. A test that seeds the list
 * serves the same rows to the single read: the row whose id matches, or the
 * server's 404 when none does. Spread it into `server.use(...)`.
 */
export function toolkitReads(resolver: HttpResponseResolver) {
  return [
    http.get(LIST_PATH, resolver),
    http.get(DETAIL_PATH, async (info) => {
      // The detail request carries the list's `projectId` param too, so the list resolver can answer it.
      const listed = await resolver(info as Parameters<HttpResponseResolver>[0]);
      const body: unknown = listed instanceof Response ? await listed.clone().json() : undefined;
      const row = rowsOf(body).find((item) => String(item['id']) === String(info.params['toolkitId']));
      return row === undefined ? HttpResponse.json({ error: 'not found' }, { status: 404 }) : HttpResponse.json(row);
    }),
  ];
}
