/**
 * The composer "+" menu's data, in the shape `PlusChatButton` consumes.
 *
 * `useChatEntityBrowser` has existed (with its own tests) since the Wave-2
 * cluster landed, and its module header says a "future widget/feature that
 * renders the actual submenu component composes this hook's plain data with
 * its own click handlers". That composition is this file — it was the missing
 * link between a built data layer and a built menu widget, neither of which
 * had a caller.
 *
 * **Where this lives and why.** `useChatEntityBrowser` is in
 * `processes/chat/model`, and `widgets/` may not import `processes/`
 * (`no-upward-from-widgets`, `.dependency-cruiser.cjs`). So the fetch has to
 * happen at or above `processes/`, and the resolved lists are handed DOWN as
 * a prop — `ChatWithEditors` -> `ChatPage` -> `ChatBox` -> the "+" menu.
 *
 * **The fetch is gated on the menu having been opened** (`enabled`). Four
 * participant queries per chat load, for a menu most sessions never open, is
 * the cost `useChatEntityBrowser`'s own `skip` parameter exists to avoid —
 * and the baseline gates the same fetches behind its own `hasBeenOpenedRef`.
 * Once opened, the gate stays open for the rest of the session so reopening
 * the menu is instant rather than re-showing a spinner.
 *
 * **Per-submenu search reaches the server (#4031).** `PlusChatButton` owns
 * its search box and still narrows the loaded items at once, but it also
 * reports `(submenu, text)` through `onSearch`. The text, debounced, becomes
 * that one bucket's query here, so a project with more entities than the
 * backend's page cap (20/100 rows) still finds an older one by name.
 *
 * **What is NOT wired, stated rather than faked:**
 *  - "Create new" in each submenu. It needs a blank agent/pipeline/toolkit
 *    editor, and `useChatWithEditors` only opens editors for an EXISTING
 *    participant. No `onCreate*` handler is passed, and
 *    `resolveSubmenuCreateConfig` now hides the row when there is none, so
 *    the menu shows no control it cannot honour.
 *
 * **Why the rows are flattened here.** `useChatEntityBrowser` keeps the real
 * row under `data`. The menu reads `id` and `name` from the top level.
 * Keep the raw fields because participant creation needs version and type data.
 */
import { useCallback, useMemo, useState } from 'react';

import type { ParticipantEntityItem } from '@/entities/participant';
import { useListToolkits } from '@/shared/api/generated/toolkits/toolkits';
import { usePublicProjectId } from '@/shared/lib/hooks/usePublicProjectId';
import { useDebounce } from '@/shared/lib/useDebounce';
import { toolkitTypeUnavailableReason } from '@/shared/lib/toolkitTypeAvailability';
import { useSelectedProject } from '@/widgets/app-shell';

import { useChatEntityBrowser } from './useChatEntityBrowser';

/** Raw wire row read off `ParticipantEntityItem.data` — the structural subset this mapping needs. */
interface CandidateWireRow {
  readonly id?: unknown;
  readonly project_id?: unknown;
  readonly meta?: unknown;
}

/** @public (test seam) See this module's header: `ParticipantEntityItem` -> the flat row the "+" menu labels and the participant handlers consume. */
export function toPlusMenuItem(
  item: ParticipantEntityItem,
  projectId: string | undefined,
  options: { readonly mcp?: boolean; readonly pipeline?: boolean } = {},
): Readonly<Record<string, unknown>> & { readonly id: string; readonly name: string; readonly participantType: string } {
  const row = item.data as CandidateWireRow;
  const id = typeof row.id === 'string' || typeof row.id === 'number' ? String(row.id) : item.label;
  const rowProjectId = typeof row.project_id === 'string' || typeof row.project_id === 'number'
    ? String(row.project_id)
    : projectId;
  const rowMeta = typeof row.meta === 'object' && row.meta !== null
    ? row.meta as Readonly<Record<string, unknown>>
    : {};
  return {
    ...item.data,
    id,
    name: item.label,
    participantType: item.participantType,
    ...(rowProjectId !== undefined ? { project_id: rowProjectId } : {}),
    ...(options.pipeline === true ? { agent_type: 'pipeline' } : {}),
    ...(options.mcp === true ? { meta: { ...rowMeta, mcp: true } } : {}),
  };
}

/**
 * #3982: a toolkit row whose TYPE the agent worker cannot run carries the type
 * catalogue's reason as `unavailableReason`; the menu lists it but will not
 * attach it (`widgets/chat`'s `toEntityItems`). The catalogue is the server's
 * one answer, so nothing here names a type.
 */
function withUnavailableReason(
  item: ReturnType<typeof toPlusMenuItem>,
  schemas: Readonly<Record<string, unknown>> | undefined,
  pending: boolean,
): ReturnType<typeof toPlusMenuItem> {
  // Until the catalogue answers, a row cannot be judged, so it is not offered
  // yet: a fast click must not attach a toolkit the answer would refuse. A
  // failed read offers it (the server's verdict, not the client, is the gate).
  if (pending) return { ...item, availabilityPending: true };
  const reason = toolkitTypeUnavailableReason(schemas, typeof item['type'] === 'string' ? item['type'] : undefined);
  return reason === undefined ? item : { ...item, unavailableReason: reason };
}

/** Mirrors `widgets/chat`'s `PlusChatButtonEntitySubmenus` without importing it (a `widgets/` type in a `processes/` model file is legal, but this stays structural to keep the model layer JSX/widget-free). */
interface PlusMenuEntities {
  readonly agents: readonly unknown[];
  readonly pipelines: readonly unknown[];
  readonly toolkits: readonly unknown[];
  readonly mcps: readonly unknown[];
}

export interface UsePlusMenuEntitiesResult {
  readonly entities: PlusMenuEntities;
  /** Call when the menu opens; the first call starts the fetches. */
  readonly onOpen: () => void;
  /** The open submenu's search text; `''` submenu when none is open. */
  readonly onSearch: (submenu: string, query: string) => void;
}

/** How long typing must pause before the search is sent (one request per word, not per key). */
const SEARCH_DEBOUNCE_MS = 300;

interface PlusMenuSearch {
  readonly submenu: string;
  readonly query: string;
}

type BucketQueries = Partial<Record<'agentQuery' | 'pipelineQuery' | 'toolkitQuery' | 'mcpQuery', string>>;

const BUCKET_QUERY_KEYS: Readonly<Record<string, keyof BucketQueries>> = {
  agents: 'agentQuery',
  pipelines: 'pipelineQuery',
  toolkits: 'toolkitQuery',
  mcps: 'mcpQuery',
};

/** @public (test seam) Only the open submenu's bucket is searched; a blank search sends none. */
export function bucketQueries(search: PlusMenuSearch): BucketQueries {
  const key = BUCKET_QUERY_KEYS[search.submenu];
  const query = search.query.trim();
  return key === undefined || query === '' ? {} : { [key]: query };
}

export function usePlusMenuEntities(): UsePlusMenuEntitiesResult {
  const { project } = useSelectedProject();
  const projectId = project?.id === undefined ? undefined : String(project.id);
  const [hasOpened, setHasOpened] = useState(false);
  const onOpen = useCallback(() => { setHasOpened(true); }, []);
  const [search, setSearch] = useState<PlusMenuSearch>({ submenu: '', query: '' });
  const onSearch = useCallback((submenu: string, query: string) => {
    setSearch((previous) => (previous.submenu === submenu && previous.query === query ? previous : { submenu, query }));
  }, []);
  const settledSearch = useDebounce(search, SEARCH_DEBOUNCE_MS);
  const publicProjectId = usePublicProjectId();

  const browser = useChatEntityBrowser({
    projectId,
    publicProjectId,
    canListPublicAgents: true,
    skip: !hasOpened,
    ...bucketQueries(settledSearch),
  });

  // The toolkit TYPE catalogue, for the worker's verdict on each row's type (#3982).
  const catalogueEnabled = hasOpened && projectId !== undefined;
  const typeCatalogue = useListToolkits(projectId ?? '', { query: { enabled: catalogueEnabled } });
  const typeSchemas = (typeCatalogue.data as { data?: Readonly<Record<string, unknown>> } | undefined)?.data;
  const cataloguePending = catalogueEnabled && typeCatalogue.isPending;

  const entities = useMemo(
    () => ({
      agents: browser.agents.items.map((item) => toPlusMenuItem(item, projectId)),
      pipelines: browser.pipelines.items.map((item) => toPlusMenuItem(item, projectId, { pipeline: true })),
      toolkits: browser.toolkits.items.map((item) => withUnavailableReason(toPlusMenuItem(item, projectId), typeSchemas, cataloguePending)),
      mcps: browser.mcps.items.map((item) => withUnavailableReason(toPlusMenuItem(item, projectId, { mcp: true }), typeSchemas, cataloguePending)),
    }),
    [browser.agents.items, browser.pipelines.items, browser.toolkits.items, browser.mcps.items, projectId, typeSchemas, cataloguePending],
  );

  return { entities, onOpen, onSearch };
}
