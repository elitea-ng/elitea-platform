import { useQuery } from '@tanstack/react-query';
import { defaultPathSerializer } from 'openapi-fetch';
import {
  artifactMatchesRepo,
  filterManifestsByRepo,
  getCodeToolkitReference,
  getConfiguredRepoIdentity,
  wikiPageObjectKey,
  type RepositoryIdentity,
  type Toolkit,
  type ToolkitSettings,
  type WikiManifest,
} from '@elitea/client-core/wiki';

import { sessionApiClient, type ApiClient } from '@/api/client';
import { queryKeys } from '@/api/queries/keys';
import { type ObjectId, wireId, parseObjectId } from '@/api/ids';

/**
 * DeepWiki reading (#3994 L9): the project's wiki toolkits, one wiki's
 * versions and the bodies of its pages. The same reads the web reader makes
 * (`entities/wiki`, `features/wiki-browser`): a toolkit is the wiki's address,
 * its settings name the repository, and the project's `wiki-artifacts` bucket
 * holds every version's manifest (`wiki_manifest_*.json`) and page bodies. The
 * repository filter is the shared one (`@elitea/client-core/wiki`), so a
 * project never sees a neighbour's wiki here either. Read only, online only.
 */

/** The bucket the DeepWiki provider writes into. */
export const WIKI_BUCKET = 'wiki-artifacts';
/** The toolkit type of a wiki (the provider's `Wikis` toolkit, lower-cased). */
export const WIKI_TOOLKIT_TYPE = 'wikis';
/** A manifest object key, e.g. `acme--repo--main/wiki_manifest_2026….json`. */
const MANIFEST_KEY = /(^|\/)wiki_manifest[^/]*\.json$/;
/** The most listing pages one read follows: a cursor that never ends is a server fault. */
const MAX_LIST_PAGES = 200;
/** The most toolkit listing pages (100 rows each). */
const MAX_TOOLKIT_PAGES = 20;

export class WikiReadError extends Error {
  constructor(readonly status: number) {
    super(`wiki read: HTTP ${status}`);
    this.name = 'WikiReadError';
  }
}

export interface WikiToolkitSummary {
  id: ObjectId;
  name: string;
  description: string;
}

const record = (value: unknown): Record<string, unknown> | null =>
  value !== null && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : null;

/** The project's wiki toolkits, by name (the listing's order). */
export async function fetchWikiToolkits(projectId: ObjectId, client: ApiClient = sessionApiClient(), signal?: AbortSignal): Promise<WikiToolkitSummary[]> {
  const out: WikiToolkitSummary[] = [];
  for (let page = 0; page < MAX_TOOLKIT_PAGES; page += 1) {
    const { data, response } = await client.GET('/elitea_core/tools/prompt_lib/{project_id}', {
      params: { path: { project_id: String(projectId) }, query: { type: [WIKI_TOOLKIT_TYPE], limit: 100, offset: page * 100 } },
      signal,
    });
    if (!response.ok) throw new WikiReadError(response.status);
    const rows = Array.isArray(data?.rows) ? data.rows : [];
    for (const row of rows) {
      // An older server ignores `type`: keep the wiki rows only.
      if (String(row?.type ?? '').toLowerCase() !== WIKI_TOOLKIT_TYPE) continue;
      const id = parseObjectId(row.id);
      if (id === null) continue;
      const name = typeof row.name === 'string' && row.name.trim() !== '' ? row.name.trim() : `Wiki ${id}`;
      out.push({ id, name, description: typeof row.description === 'string' ? row.description.trim() : '' });
    }
    const total = typeof data?.total === 'number' ? data.total : 0;
    if (rows.length < 100 || (page + 1) * 100 >= total) break;
  }
  return out;
}

/** One toolkit row (its settings), or null when it is gone. */
export async function fetchToolkitRecord(
  projectId: ObjectId,
  toolkitId: ObjectId,
  client: ApiClient = sessionApiClient(),
  signal?: AbortSignal,
): Promise<Record<string, unknown> | null> {
  const { data, response } = await client.GET('/elitea_core/tool/prompt_lib/{project_id}/{tool_id}', {
    params: { path: { project_id: String(projectId), tool_id: wireId(toolkitId) } },
    signal,
  });
  if (response.status === 404) return null;
  if (!response.ok) throw new WikiReadError(response.status);
  return record(data);
}

/** `settings`, then `toolkit_config`: the order every reader takes them in. */
export function toolkitSettingsOf(toolkit: Record<string, unknown> | null): ToolkitSettings {
  return record(toolkit?.settings) ?? record(toolkit?.toolkit_config) ?? {};
}

/**
 * The repository a wiki toolkit is configured for. `code_toolkit` in its
 * settings names another toolkit (the code host one) whose repository wins;
 * a reference that cannot be followed falls back to the wiki toolkit's own
 * settings, as the web reader does.
 */
export async function wikiIdentity(
  projectId: ObjectId,
  toolkit: Record<string, unknown>,
  client: ApiClient = sessionApiClient(),
  signal?: AbortSignal,
): Promise<RepositoryIdentity | null> {
  const settings = toolkitSettingsOf(toolkit);
  let referenced: RepositoryIdentity | null = null;
  const reference = getCodeToolkitReference(settings);
  const referenceId = reference === null || reference === '' ? null : parseObjectId(reference);
  if (referenceId !== null) {
    try {
      const code = await fetchToolkitRecord(projectId, referenceId, client, signal);
      if (code !== null) referenced = getConfiguredRepoIdentity(code as Toolkit, toolkitSettingsOf(code), null);
    } catch {
      referenced = null;
    }
  }
  return getConfiguredRepoIdentity(toolkit as Toolkit, settings, referenced);
}

export interface ListedObject {
  key: string;
  size_bytes: number;
}

/** Every object in the project's wiki bucket, following the cursor to the end. */
export async function listWikiObjects(projectId: ObjectId, client: ApiClient = sessionApiClient(), signal?: AbortSignal): Promise<ListedObject[]> {
  const objects: ListedObject[] = [];
  let cursor: string | undefined;
  for (let page = 0; page < MAX_LIST_PAGES; page += 1) {
    const { data, response } = await client.GET('/artifacts/objects/{projectID}/{bucket}', {
      params: { path: { projectID: wireId(projectId), bucket: WIKI_BUCKET }, query: cursor === undefined ? {} : { cursor } },
      signal,
    });
    // No bucket yet: the project has generated no wiki.
    if (response.status === 404) return objects;
    if (!response.ok) throw new WikiReadError(response.status);
    for (const object of Array.isArray(data?.objects) ? data.objects : []) {
      if (typeof object?.key === 'string' && object.key !== '') objects.push({ key: object.key, size_bytes: Number(object.size_bytes) || 0 });
    }
    const next = data?.next_cursor;
    if (typeof next !== 'string' || next === '') return objects;
    cursor = next;
  }
  throw new Error('The wiki bucket listing did not end.');
}

/**
 * The key is a PATH (`wiki_id/wiki_pages/section/page.md`): each segment is
 * encoded on its own, or its slashes would become `%2F` and name an object
 * nobody wrote.
 */
const keyPathSerializer = (pathname: string, params: Record<string, unknown>): string => {
  const { key, ...rest } = params;
  const encodedKey = String(key ?? '')
    .split('/')
    .map(encodeURIComponent)
    .join('/');
  return defaultPathSerializer(pathname, rest).replace('{key}', encodedKey);
};

/** One object of the wiki bucket as text, or null when it is not there. */
export async function readWikiObject(projectId: ObjectId, key: string, client: ApiClient = sessionApiClient(), signal?: AbortSignal): Promise<string | null> {
  const { data, response } = await client.GET('/artifacts/objects/{projectID}/{bucket}/{key}', {
    params: { path: { projectID: wireId(projectId), bucket: WIKI_BUCKET, key } },
    pathSerializer: keyPathSerializer,
    parseAs: 'text',
    signal,
  });
  if (response.status === 404) return null;
  if (!response.ok) throw new WikiReadError(response.status);
  return typeof data === 'string' ? data : null;
}

/** A manifest object, or undefined when it is not a manifest this reader understands. */
export function parseManifest(text: string | null): WikiManifest | undefined {
  if (text === null) return undefined;
  try {
    const value = record(JSON.parse(text) as unknown);
    return value !== null && typeof value.wiki_id === 'string' ? (value as WikiManifest) : undefined;
  } catch {
    return undefined;
  }
}

export interface WikiRead {
  toolkit: { id: ObjectId; name: string };
  identity: RepositoryIdentity | null;
  /** Every version of the toolkit's wiki (one manifest each), in listing order. */
  versions: WikiManifest[];
  /** Whether the bucket holds wikis that belong to other repositories (an empty state says so). */
  otherWikis: boolean;
  /** The bucket listing: the tree reads object sizes from it (an empty object is a failed page). */
  objects: ListedObject[];
}

/** One wiki toolkit, read whole: its repository, then the bucket's manifests that belong to it. */
export async function fetchWiki(projectId: ObjectId, toolkitId: ObjectId, client: ApiClient = sessionApiClient(), signal?: AbortSignal): Promise<WikiRead | null> {
  const toolkit = await fetchToolkitRecord(projectId, toolkitId, client, signal);
  if (toolkit === null) return null;
  const name = typeof toolkit.name === 'string' && toolkit.name.trim() !== '' ? toolkit.name.trim() : `Wiki ${toolkitId}`;
  const identity = await wikiIdentity(projectId, toolkit, client, signal);
  const objects = await listWikiObjects(projectId, client, signal);
  const keys = objects.map((object) => object.key).filter((key) => MANIFEST_KEY.test(key));
  if (identity === null) return { toolkit: { id: toolkitId, name }, identity, versions: [], otherWikis: keys.length > 0, objects };
  // The bucket holds every wiki of the project: read the manifests stored under this repository's
  // wiki id first. Only when none is (a toolkit configured by a bare repository name, which the
  // filter's leaf rescue matches by the manifest's own fields) is every manifest read.
  const own = keys.filter((key) => artifactMatchesRepo(key, identity));
  const read = await readManifests(projectId, own.length > 0 ? own : keys, client, signal);
  const versions = filterManifestsByRepo(read, identity);
  return { toolkit: { id: toolkitId, name }, identity, versions, otherWikis: keys.length > versions.length, objects };
}

/** The most manifests read at once. */
const MANIFEST_READS_AT_ONCE = 4;

/** The manifests under `keys`, read a few at a time; an unreadable one is left out. */
async function readManifests(projectId: ObjectId, keys: readonly string[], client: ApiClient, signal?: AbortSignal): Promise<WikiManifest[]> {
  const out: WikiManifest[] = [];
  for (let start = 0; start < keys.length; start += MANIFEST_READS_AT_ONCE) {
    const batch = await Promise.all(keys.slice(start, start + MANIFEST_READS_AT_ONCE).map((key) => readWikiObject(projectId, key, client, signal).then(parseManifest)));
    for (const manifest of batch) if (manifest !== undefined) out.push(manifest);
  }
  return out;
}


/** One page's Markdown: the manifest's entry joined to the wiki id, as the provider writes it. */
export function fetchWikiPage(projectId: ObjectId, wikiId: string, page: string, client: ApiClient = sessionApiClient(), signal?: AbortSignal): Promise<string | null> {
  return readWikiObject(projectId, wikiPageObjectKey(wikiId, page), client, signal);
}

export function useWikiToolkits(projectId: ObjectId | null, enabled: boolean) {
  return useQuery({
    queryKey: [...queryKeys.projectRoot(projectId ?? 0), 'wikis'],
    enabled: enabled && projectId !== null,
    retry: false,
    queryFn: ({ signal }) => fetchWikiToolkits(projectId as number, sessionApiClient(), signal),
  });
}

export function useWiki(projectId: ObjectId | null, toolkitId: ObjectId | null, enabled: boolean) {
  return useQuery({
    queryKey: [...queryKeys.projectRoot(projectId ?? 0), 'wiki', toolkitId ?? 0],
    enabled: enabled && projectId !== null && toolkitId !== null,
    retry: false,
    // The tree and every page screen read this one listing: moving between pages does not list
    // the bucket again. Pull to refresh on the wiki screen reads it now.
    staleTime: 5 * 60_000,
    queryFn: ({ signal }) => fetchWiki(projectId as number, toolkitId as number, sessionApiClient(), signal),
  });
}

export function useWikiPage(projectId: ObjectId | null, wikiId: string, page: string, enabled: boolean) {
  return useQuery({
    queryKey: [...queryKeys.projectRoot(projectId ?? 0), 'wiki-page', wikiId, page],
    enabled: enabled && projectId !== null && wikiId !== '' && page !== '',
    retry: false,
    // A version's page is written once under its key.
    staleTime: 10 * 60_000,
    queryFn: async ({ signal }) => ({ text: await fetchWikiPage(projectId as number, wikiId, page, sessionApiClient(), signal) }),
  });
}
