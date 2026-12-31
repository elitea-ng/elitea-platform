import { useEffect, useMemo, useState } from 'react';

import { speaksContract } from '@/api/discovery';
import { flattenConversationPages, useConversations, useLocalWorkConversations } from '@/api/queries/conversations';
import { flattenPublicAgentPages, usePublicAgents, type PublicAgent } from '@/api/queries/discover';
import { buildSearchRows } from '@/features/chats/chatListModel';
import type { ChatListItem } from '@/features/chats/chatRowActions';
import { useConversationSearch } from '@/features/chats/useChatListData';
import { useDiscoverAvailable } from '@/features/discover/useDiscoverAvailable';
import { HANDOFF_CONTRACT } from '@/features/localWork/model';
import { useWorkspaceInfo } from '@/state/workspaceInfo';
import { useConversationOverlay } from '@/sync/appConversationOps';
import type { ObjectId } from '@/api/ids';

/** The Marketplace is asked once typing pauses; the on-device index has its own, shorter settle. */
export const AGENT_SEARCH_DEBOUNCE_MS = 300;

/** How the Marketplace half of the search stands. `unavailable`: the workspace does not offer the Marketplace to mobile. */
export type AgentSearchStatus = 'idle' | 'loading' | 'error' | 'ready' | 'unavailable';

export interface GlobalSearch {
  /** The chats found on this device, newest matches first (Local work threads after them, where the workspace has them). */
  chats: ChatListItem[];
  agents: readonly PublicAgent[];
  agentStatus: AgentSearchStatus;
  retryAgents: () => void;
}

/**
 * ONE search over the chats of the selected project and the Marketplace's agents.
 *
 * - Chats: the on-device full-text index (titles and messages, `src/db/search.ts`) plus a title
 *   filter over the loaded pages. The workspace has no conversation search (no search parameter in
 *   the generated client's `listConversations`, client contract 1.3 to 1.147), so this covers the
 *   chats this device has saved, and the screen says so.
 * - Agents: the server's search of the public catalogue (name and description), as the Marketplace
 *   tab had it.
 */
export function useGlobalSearch({
  projectId,
  query,
  now,
  hidden,
}: {
  projectId: ObjectId | null;
  /** What was typed, as typed. */
  query: string;
  now: number;
  /** Conversations an action on this screen has hidden while it runs (a delete waiting out its Undo). */
  hidden?: ReadonlySet<ObjectId>;
}): GlobalSearch {
  const needle = query.trim();
  const searching = needle !== '';
  const workspace = useWorkspaceInfo();
  const localWorkOffered = speaksContract(workspace?.discovery, HANDOFF_CONTRACT.major, HANDOFF_CONTRACT.minor);
  const chatPages = useConversations(projectId);
  const localPages = useLocalWorkConversations(projectId, localWorkOffered && searching);
  const overlay = useConversationOverlay(projectId);
  const chatHits = useConversationSearch(projectId, query, 'chat');
  const localHits = useConversationSearch(projectId, localWorkOffered ? query : '', 'local_work');
  const loaded = flattenConversationPages(chatPages.data?.pages);
  const localLoaded = flattenConversationPages(localPages.data?.pages);
  const chats = useMemo(() => {
    if (!searching) return [];
    const own = buildSearchRows({ hits: chatHits, loaded, query, overlay, hidden, now });
    if (!localWorkOffered) return own;
    return [...own, ...buildSearchRows({ hits: localHits, loaded: localLoaded, query, overlay, hidden, now, localWork: true })];
  }, [searching, chatHits, loaded, query, overlay, hidden, now, localWorkOffered, localHits, localLoaded]);

  const available = useDiscoverAvailable();
  const [settled, setSettled] = useState('');
  useEffect(() => {
    const timer = setTimeout(() => setSettled(needle), needle === '' ? 0 : AGENT_SEARCH_DEBOUNCE_MS);
    return () => clearTimeout(timer);
  }, [needle]);
  const agentsQuery = usePublicAgents(projectId, settled, available && settled !== '');
  const agents = flattenPublicAgentPages(agentsQuery.data?.pages);
  const agentStatus: AgentSearchStatus = !searching
    ? 'idle'
    : !available
      ? 'unavailable'
      : settled !== needle || agentsQuery.isLoading
        ? 'loading'
        : agentsQuery.error && agents.length === 0
          ? 'error'
          : 'ready';
  return { chats, agents: settled === needle ? agents : [], agentStatus, retryAgents: () => void agentsQuery.refetch() };
}
