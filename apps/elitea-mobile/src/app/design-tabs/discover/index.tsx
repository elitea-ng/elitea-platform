import { router, Stack } from 'expo-router';
import { useState } from 'react';

import { useDesign } from '@/design/DesignProvider';
import { DiscoverView, type DiscoverLayout } from '@/features/discover/DiscoverView';
import { SAMPLE_ORIGIN, SAMPLE_PROJECT_ID, SAMPLE_USER_NAME } from '@/features/designGallery/fixtures';
import { SAMPLE_PUBLIC_AGENTS } from '@/features/designGallery/secondaryFixtures';
import { WorkspacePillView } from '@/features/workspaces/WorkspacePill';
import { sampleAvatarOptions } from '@/features/home/HeaderAvatar';
import { MarketplaceHeader, type MarketplaceSource } from '@/features/myAgents/MarketplaceHeader';
import { MyAgentsView } from '@/features/myAgents/MyAgentsView';
import { WithMessageBar } from '@/features/messageBar/DockedMessageBar';
import { bottomBarsClearance, headerActionOptions } from '@/ui';

/**
 * Development builds only: the Discover tab with sample agents (`/design-tabs/discover`), drawn by
 * the real `DiscoverView` (D2) under the same grid/list bar button (its search is the Search tab's). A card
 * opens the agent sheet preview; "My agents" lists the first sample ones.
 */
export default function DesignDiscoverPreview() {
  const design = useDesign();
  const [layout, setLayout] = useState<DiscoverLayout>('grid');
  const [source, setSource] = useState<MarketplaceSource>('public');
  const header = (
    <MarketplaceHeader source={source} onChange={setSource}>
      <WorkspacePillView origin={SAMPLE_ORIGIN} image={null} />
    </MarketplaceHeader>
  );
  if (source === 'mine') {
    return (
      <WithMessageBar>
        <MyAgentsView
          agents={SAMPLE_PUBLIC_AGENTS.slice(0, 3).map((agent, index) => ({ ...agent, published: index === 1 }))}
          projectId={SAMPLE_PROJECT_ID}
          status="ready"
          onOpen={() => router.push('/design-secondary?screen=my-agent')}
          onRetry={() => {}}
          header={header}
          bottomInset={bottomBarsClearance()}
        />
      </WithMessageBar>
    );
  }
  return (
    <WithMessageBar>
      <Stack.Screen
        options={{
          ...sampleAvatarOptions(SAMPLE_USER_NAME, () => router.push('/design-settings')),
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
        agents={SAMPLE_PUBLIC_AGENTS}
        projectId={SAMPLE_PROJECT_ID}
        layout={layout}
        status="ready"
        query=""
        onOpen={() => router.push('/design-secondary/agent')}
        onRetry={() => {}}
        header={header}
        bottomInset={bottomBarsClearance()}
      />
    </WithMessageBar>
  );
}
