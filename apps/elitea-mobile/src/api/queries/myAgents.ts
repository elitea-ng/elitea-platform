import { useQuery, useQueryClient } from '@tanstack/react-query';
import { z } from 'zod';

import { sessionApiClient, type ApiClient } from '@/api/client';
import { unwrap } from '@/api/errors';
import { type ObjectId, objectIdSchema, requireId } from '@/api/ids';
import { queryKeys } from '@/api/queries/keys';

/**
 * "My agents": the agents of the active project that the caller wrote, and the edit of one.
 *
 * The list route has no author filter, so the rows are narrowed here by `authors`. Pipelines are
 * left out (their text is a graph, not something to edit in a field), and so are agents installed
 * from the Marketplace, whose definition is read-only.
 */

/** The right the server asks for on the update route. */
export const AGENT_UPDATE_PERMISSION = 'models.applications.application.update';

const PAGE = 100;
/** A bound on the reads for one list: 1,000 agents of one project. */
const MAX_PAGES = 10;

const Row = z.looseObject({
  id: objectIdSchema,
  name: z.string().max(500).nullish(),
  description: z.string().nullish(),
  status: z.string().nullish().catch(null),
  authors: z.array(z.looseObject({ id: z.string() })).nullish().catch(null),
  meta: z
    .looseObject({ origin_kind: z.string().nullish().catch(null), icon_meta: z.looseObject({ url: z.string().max(2000).nullish() }).nullish().catch(null) })
    .nullish()
    .catch(null),
});

export interface MyAgent {
  id: ObjectId;
  name: string;
  description: string;
  published: boolean;
  iconPath: string | null;
}

export async function fetchMyAgents(projectId: ObjectId, userId: ObjectId, client: ApiClient = sessionApiClient(), signal?: AbortSignal): Promise<MyAgent[]> {
  const mine = new Map<ObjectId, MyAgent>();
  for (let page = 0; page < MAX_PAGES; page += 1) {
    const body = await unwrap(
      client.GET('/elitea_core/applications/prompt_lib/{project_id}', {
        params: { path: { project_id: projectId }, query: { limit: PAGE, offset: page * PAGE, agents_type: 'classic', sort_by: 'updated_at', sort_order: 'desc' } },
        signal,
      }),
    );
    const rows: unknown[] = Array.isArray(body?.rows) ? body.rows : [];
    for (const raw of rows) {
      const row = Row.safeParse(raw);
      if (!row.success || row.data.meta?.origin_kind === 'installed') continue;
      if (!(row.data.authors ?? []).some((author) => author.id.toLowerCase() === userId)) continue;
      mine.set(row.data.id, {
        id: row.data.id,
        name: row.data.name?.trim() || 'Agent',
        description: row.data.description?.trim() ?? '',
        published: row.data.status === 'published',
        iconPath: row.data.meta?.icon_meta?.url?.trim() || null,
      });
    }
    if (rows.length < PAGE) break;
  }
  return [...mine.values()];
}

export function useMyAgents(projectId: ObjectId | null, userId: ObjectId | null, enabled: boolean) {
  return useQuery({
    queryKey: [...queryKeys.agents(projectId), 'mine', userId],
    enabled: enabled && projectId !== null && userId !== null,
    queryFn: ({ signal }) => fetchMyAgents(requireId(projectId), requireId(userId), sessionApiClient(), signal),
  });
}

/** What a person edits on the phone. */
export interface AgentText {
  name: string;
  description: string;
  instructions: string;
}

export interface EditableAgent extends AgentText {
  versionId: ObjectId;
  /** Null when it can be edited; else why not. */
  readOnly: 'published' | 'installed' | 'pipeline' | null;
}

const Detail = z.looseObject({
  name: z.string(),
  description: z.string().nullish(),
  version_details: z.looseObject({
    id: objectIdSchema,
    instructions: z.string().nullish(),
    status: z.string().nullish().catch(null),
    agent_type: z.string().nullish().catch(null),
    meta: z.looseObject({ origin_kind: z.string().nullish().catch(null) }).nullish().catch(null),
  }),
});

export async function fetchEditableAgent(projectId: ObjectId, agentId: ObjectId, client: ApiClient = sessionApiClient(), signal?: AbortSignal): Promise<EditableAgent> {
  const body = await unwrap(
    client.GET('/elitea_core/application/prompt_lib/{project_id}/{application_id}', {
      params: { path: { project_id: projectId, application_id: agentId } },
      signal,
    }),
  );
  const { name, description, version_details: version } = Detail.parse(body);
  const locked = version.status === 'published' || version.status === 'embedded';
  return {
    name,
    description: description ?? '',
    instructions: version.instructions ?? '',
    versionId: version.id,
    readOnly: version.meta?.origin_kind === 'installed' ? 'installed' : version.agent_type === 'pipeline' ? 'pipeline' : locked ? 'published' : null,
  };
}

export function useEditableAgent(projectId: ObjectId | null, agentId: ObjectId | null) {
  return useQuery({
    queryKey: [...queryKeys.agents(projectId), 'edit', agentId],
    enabled: projectId !== null && agentId !== null,
    // The form is filled once: a refetch under it must not move the text a person is writing.
    staleTime: Infinity,
    gcTime: 0,
    queryFn: ({ signal }) => fetchEditableAgent(requireId(projectId), requireId(agentId), sessionApiClient(), signal),
  });
}

/** The agent was changed elsewhere after this device read it: nothing was saved. */
export class AgentChangedError extends Error {
  constructor() {
    super('the agent changed since it was read');
    this.name = 'AgentChangedError';
  }
}

/**
 * Saves the name, the description and the instructions in one request, which the server applies
 * whole or not at all. Everything else on the agent (model, tools, starters) is not sent and stays
 * as it is. The agent is read again first, so an edit made on the web meanwhile is not overwritten.
 */
export async function saveAgentText(projectId: ObjectId, agentId: ObjectId, base: EditableAgent, next: AgentText, client: ApiClient = sessionApiClient()): Promise<void> {
  const now = await fetchEditableAgent(projectId, agentId, client);
  if (now.versionId !== base.versionId || now.name !== base.name || now.description !== base.description || now.instructions !== base.instructions || now.readOnly !== null) {
    throw new AgentChangedError();
  }
  await unwrap(
    client.PUT('/elitea_core/application/prompt_lib/{project_id}/{id}', {
      params: { path: { project_id: projectId, id: agentId } },
      body: { name: next.name.trim(), description: next.description.trim(), version: { id: base.versionId, instructions: next.instructions } },
    }),
  );
}

/** Reads every list of agents again (My agents, New chat, the default version a chat starts with). */
export function useRefreshAgents(projectId: ObjectId | null): () => Promise<void> {
  const client = useQueryClient();
  return () => client.invalidateQueries({ queryKey: queryKeys.agents(projectId) });
}
