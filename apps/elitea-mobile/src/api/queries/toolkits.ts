import { useQuery } from '@tanstack/react-query';

import { sessionApiClient, type ApiClient } from '@/api/client';
import { queryKeys } from '@/api/queries/keys';
import { ParticipantError, addParticipants, participantFailureOf, type Participant } from '@/api/queries/participants';
import { isObjectId, parseObjectId, requireId, type ObjectId } from '@/api/ids';

/** The project's toolkits, to add one to a conversation. Making and changing a toolkit is done on the web. */
export interface ToolkitRow {
  id: ObjectId;
  name: string;
  /** The toolkit's type key ("github", "web"). */
  type: string;
  description: string;
}

const PAGE = 50;
/** The server refuses a longer search text. */
const MAX_QUERY = 128;

const text = (value: unknown): string => (typeof value === 'string' ? value.trim() : '');

/** The first page of the project's toolkits whose name or description has `search` in it, by name, MCP servers included. */
export async function fetchToolkits(projectId: ObjectId, search: string, client: ApiClient = sessionApiClient(), signal?: AbortSignal): Promise<ToolkitRow[]> {
  const query = search.trim().slice(0, MAX_QUERY);
  const { data, response } = await client.GET('/elitea_core/tools/prompt_lib/{project_id}', {
    params: { path: { project_id: projectId }, query: { limit: PAGE, offset: 0, ...(query === '' ? {} : { query }) } },
    signal,
  });
  if (!response.ok) throw participantFailureOf(response.status);
  const rows = Array.isArray(data?.rows) ? data.rows : [];
  return rows.flatMap((row) => {
    const id = parseObjectId(row?.id);
    const type = text(row?.type);
    // An agent used as a tool is added as an agent.
    if (id === null || type === 'application') return [];
    return [{ id, type, name: text(row.name) || type || 'Toolkit', description: text(row.description) }];
  });
}

export function useToolkits(projectId: ObjectId | null, search: string) {
  return useQuery({
    queryKey: [...queryKeys.toolkits(projectId), search],
    enabled: projectId !== null,
    queryFn: ({ signal }) => fetchToolkits(requireId(projectId), search, sessionApiClient(), signal),
  });
}

/** Adds a toolkit of this project; the server answers the existing row when it is already there. */
export async function addToolkitParticipant(
  projectId: ObjectId,
  conversationId: string,
  toolkitId: ObjectId,
  client: ApiClient = sessionApiClient(),
): Promise<Participant> {
  if (!isObjectId(toolkitId)) throw new ParticipantError('invalid');
  const [row] = await addParticipants(projectId, conversationId, [{ entity_name: 'toolkit', entity_meta: { id: toolkitId, project_id: projectId } }], client);
  if (!row) throw new ParticipantError('failed');
  return row;
}
