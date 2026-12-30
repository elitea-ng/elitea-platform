import { router, Stack } from 'expo-router';
import { useState } from 'react';

import { speaksContract } from '@/api/discovery';
import { useMyAgents } from '@/api/queries/myAgents';
import { flattenPublicAgentPages, usePublicAgents } from '@/api/queries/discover';
import { StatusScreen } from '@/components/StatusScreen';
import { PullRefresh } from '@/components/PullRefresh';
import { useDesign } from '@/design/DesignProvider';
import { DiscoverView, type DiscoverLayout } from '@/features/discover/DiscoverView';
import { useDiscoverAvailable } from '@/features/discover/useDiscoverAvailable';
import { MarketplaceHeader, type MarketplaceSource } from '@/features/myAgents/MarketplaceHeader';
import { MyAgentsView } from '@/features/myAgents/MyAgentsView';
import { WithMessageBar } from '@/features/messageBar/DockedMessageBar';
import { useProjectSelection } from '@/features/projects/useProjectSelection';
import { WorkspacePill } from '@/features/workspaces/WorkspacePill';
import { useSelfUserId } from '@/state/selfIdentity';
import { useWorkspaceInfo } from '@/state/workspaceInfo';
import { bottomBarsClearance, headerActionOptions } from '@/ui';

/**
 * Marketplace: the workspace's public agents (client contract 1.3). Searching them is the Search
 * tab's job (one search over chats and agents); this list keeps the category chips, and the bar's
 * grid/list button switches the layout. "My agents" beside it lists the ones the person wrote in the
 * active project, with a button for a new one. A card opens the agent's sheet, where a chat starts in the
 * active project. The tab is always there (a changing tab set remounts the bar), so the screen
 * gates: it waits while the workspace's discovery document is not yet known and refuses below 1.3.
 */
export default function DiscoverScreen() {
  const design = useDesign();
  const workspace = useWorkspaceInfo();
  const known = workspace !== null;
  const available = useDiscoverAvailable();
  const { projectId } = useProjectSelection();
  const [layout, setLayout] = useState<DiscoverLayout>('grid');
  const agents = usePublicAgents(projectId, '', available);
  const [source, setSource] = useState<MarketplaceSource>('public');
  const mine = source === 'mine';
  const myAgents = useMyAgents(projectId, useSelfUserId(), mine);
  // The builder (client contract 1.28, ADR-0037).
  const createAgent = speaksContract(workspace?.discovery, 1, 28) ? () => router.push('/agent-new') : undefined;
  const rows = flattenPublicAgentPages(agents.data?.pages);

  if (!known) return <StatusScreen busy title="Checking this workspace" />;
  if (!available) {
    return <StatusScreen mark="small" title="Marketplace isn't available" body="This workspace does not offer public agents to mobile yet." />;
  }
  if (projectId === null) return <StatusScreen title="No project selected" />;

  const header = (
    <MarketplaceHeader source={source} onChange={setSource}>
      {/* The bar has no title, so the pill names the workspace host (with two or more workspaces). */}
      <WorkspacePill />
    </MarketplaceHeader>
  );

  return (
    <WithMessageBar>
      <Stack.Screen
        options={{
          // Named, so an empty set of actions also clears the other list's button.
          headerRight: undefined,
          unstable_headerRightItems: undefined,
          ...headerActionOptions(
            mine
              ? createAgent
                ? [{ id: 'new-agent', icon: 'plus', label: 'New agent', onPress: createAgent }]
                : []
              : [
                  layout === 'grid'
                    ? { id: 'layout', icon: 'list', label: 'Show as list', onPress: () => setLayout('list') }
                    : { id: 'layout', icon: 'grid', label: 'Show as grid', onPress: () => setLayout('grid') },
                ],
            design,
          ),
        }}
      />
      {mine ? (
        <MyAgentsView
          agents={myAgents.data ?? []}
          projectId={projectId}
          // Pending also covers the moment before the app knows who is signed in.
          status={myAgents.isPending ? 'loading' : myAgents.error && !myAgents.data ? 'error' : 'ready'}
          onOpen={(agent) => router.push({ pathname: '/my-agent/[id]', params: { id: String(agent.id) } })}
          onRetry={() => void myAgents.refetch()}
          onCreate={createAgent}
          header={header}
          refreshControl={<PullRefresh refetch={myAgents.refetch} />}
          bottomInset={bottomBarsClearance()}
        />
      ) : (
        <DiscoverView
          agents={rows}
          projectId={projectId}
          layout={layout}
          status={agents.isLoading ? 'loading' : agents.error && rows.length === 0 ? 'error' : 'ready'}
          query=""
          bottomInset={bottomBarsClearance()}
          onOpen={(agent) => router.push({ pathname: '/discover/[id]', params: { id: String(agent.id) } })}
          onRetry={() => void agents.refetch()}
          header={header}
          refreshControl={<PullRefresh refetch={agents.refetch} />}
          loadingMore={agents.isFetchingNextPage}
          onEndReached={() => {
            if (agents.hasNextPage && !agents.isFetchingNextPage) void agents.fetchNextPage();
          }}
        />
      )}
    </WithMessageBar>
  );
}
