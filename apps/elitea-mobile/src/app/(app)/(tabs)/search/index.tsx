import { router, Stack, useIsFocused } from 'expo-router';
import { useState } from 'react';

import type { ObjectId } from '@/api/ids';
import { StatusScreen } from '@/components/StatusScreen';
import { useDesign } from '@/design/DesignProvider';
import { useChatRowActions } from '@/features/chats/useChatRowActions';
import { useProjectSelection } from '@/features/projects/useProjectSelection';
import { SearchView } from '@/features/search/SearchView';
import { useGlobalSearch } from '@/features/search/useGlobalSearch';
import { WorkspacePill } from '@/features/workspaces/WorkspacePill';
import { useCoarseClock } from '@/lib/useCoarseClock';
import { bottomBarsClearance, searchBarOptions } from '@/ui';

/**
 * Search: ONE search over the selected project's chats and the Marketplace's agents, in two
 * labelled groups (docs/screens.md §3a). The field is the native search bar of the navigation bar
 * (iOS 26 draws it at the bottom, above the keyboard, for the search tab); it takes over the two
 * fields that sat above Chats and Marketplace. There is no "Message…" bar on this tab: the field
 * is open here.
 */
export default function SearchScreen() {
  const design = useDesign();
  const { projectId, noProject } = useProjectSelection();
  const [query, setQuery] = useState('');
  const focused = useIsFocused();
  const now = useCoarseClock(focused);
  const openChat = (id: ObjectId) => router.push({ pathname: '/c/[id]', params: { id: String(id) } });
  const { actions, hidden, forkingId, toast } = useChatRowActions(projectId, { onOpen: openChat });
  const search = useGlobalSearch({ projectId, query, now, hidden });
  const needle = query.trim();
  return (
    <>
      <Stack.Screen options={searchBarOptions(design, { placeholder: 'Search chats and agents', onChange: setQuery, autoFocus: true })} />
      {noProject ? (
        <StatusScreen title="No active project" body="Your account has no active project in this workspace." />
      ) : (
        <SearchView
          query={needle}
          chats={search.chats}
          agents={search.agents}
          agentStatus={search.agentStatus}
          projectId={projectId}
          now={now}
          onOpenChat={(row) => openChat(row.id)}
          onOpenAgent={(agent) => router.push({ pathname: '/discover/[id]', params: { id: String(agent.id) } })}
          onRetryAgents={search.retryAgents}
          actions={actions}
          busyId={forkingId}
          bottomInset={bottomBarsClearance()}
          header={<WorkspacePill />}
        />
      )}
      {toast}
    </>
  );
}
