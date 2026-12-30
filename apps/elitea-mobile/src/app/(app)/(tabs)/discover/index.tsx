import { router, Stack } from 'expo-router';
import { useState } from 'react';

import { flattenPublicAgentPages, usePublicAgents } from '@/api/queries/discover';
import { StatusScreen } from '@/components/StatusScreen';
import { PullRefresh } from '@/components/PullRefresh';
import { useDesign } from '@/design/DesignProvider';
import { DiscoverView, type DiscoverLayout } from '@/features/discover/DiscoverView';
import { useDiscoverAvailable } from '@/features/discover/useDiscoverAvailable';
import { WithMessageBar } from '@/features/messageBar/DockedMessageBar';
import { useProjectSelection } from '@/features/projects/useProjectSelection';
import { WorkspacePill } from '@/features/workspaces/WorkspacePill';
import { useWorkspaceInfo } from '@/state/workspaceInfo';
import { bottomBarsClearance, headerActionOptions } from '@/ui';

/**
 * Marketplace: the workspace's public agents (client contract 1.3). Searching them is the Search
 * tab's job (one search over chats and agents); this list keeps the category chips, and the bar's
 * grid/list button switches the layout. A card opens the agent's sheet, where a chat starts in the
 * active project. The tab is always there (a changing tab set remounts the bar), so the screen
 * gates: it waits while the workspace's discovery document is not yet known and refuses below 1.3.
 */
export default function DiscoverScreen() {
  const design = useDesign();
  const known = useWorkspaceInfo() !== null;
  const available = useDiscoverAvailable();
  const { projectId } = useProjectSelection();
  const [layout, setLayout] = useState<DiscoverLayout>('grid');
  const agents = usePublicAgents(projectId, '', available);
  const rows = flattenPublicAgentPages(agents.data?.pages);

  if (!known) return <StatusScreen busy title="Checking this workspace" />;
  if (!available) {
    return <StatusScreen mark="small" title="Marketplace isn't available" body="This workspace does not offer public agents to mobile yet." />;
  }
  if (projectId === null) return <StatusScreen title="No project selected" />;

  return (
    <WithMessageBar>
      <Stack.Screen
        options={{
          ...headerActionOptions(
            [
              layout === 'grid'
                ? { id: 'layout', icon: 'list', label: 'Show as list', onPress: () => setLayout('list') }
                : { id: 'layout', icon: 'grid', label: 'Show as grid', onPress: () => setLayout('grid') },
            ],
            design,
          ),
        }}
      />
      <DiscoverView
        agents={rows}
        projectId={projectId}
        layout={layout}
        status={agents.isLoading ? 'loading' : agents.error && rows.length === 0 ? 'error' : 'ready'}
        query=""
        bottomInset={bottomBarsClearance()}
        onOpen={(agent) => router.push({ pathname: '/discover/[id]', params: { id: String(agent.id) } })}
        onRetry={() => void agents.refetch()}
        // The bar has no title, so WorkspacePill names the workspace host (with two or more workspaces).
        header={<WorkspacePill />}
        refreshControl={<PullRefresh refetch={agents.refetch} />}
        loadingMore={agents.isFetchingNextPage}
        onEndReached={() => {
          if (agents.hasNextPage && !agents.isFetchingNextPage) void agents.fetchNextPage();
        }}
      />
    </WithMessageBar>
  );
}
