import { router, Stack, useLocalSearchParams } from 'expo-router';
import { useState } from 'react';

import { OFFLINE_EMPTY } from '@/features/chats/offlineEmpty';
import { StatusScreen } from '@/components/StatusScreen';
import { useDesign } from '@/design/DesignProvider';
import { DiscoverView, type DiscoverLayout } from '@/features/discover/DiscoverView';
import { SAMPLE_ORIGIN, SAMPLE_PROJECT_ID } from '@/features/designGallery/fixtures';
import { SAMPLE_MEMORIES, SAMPLE_PUBLIC_AGENTS, sampleDevices, sampleInbox } from '@/features/designGallery/secondaryFixtures';
import { EditAgentView } from '@/features/myAgents/EditAgentView';
import { MarketplaceHeader } from '@/features/myAgents/MarketplaceHeader';
import { MyAgentsView } from '@/features/myAgents/MyAgentsView';
import { filterOptions, type NotificationFilter } from '@/features/notifications/notificationModel';
import { NotificationsView } from '@/features/notifications/NotificationsView';
import { AboutView } from '@/features/settings/AboutView';
import { DevicesView } from '@/features/settings/DevicesView';
import { MemoryView } from '@/features/settings/MemoryView';
import { WorkspacePillView } from '@/features/workspaces/WorkspacePill';
import { formatAge } from '@/lib/time';
import { Button, headerActionOptions, largeTitleOptions, searchBarOptions } from '@/ui';

const SAMPLE_MY_AGENT = {
  name: SAMPLE_PUBLIC_AGENTS[0].name,
  description: SAMPLE_PUBLIC_AGENTS[0].description,
  instructions: 'You plan trips.\n\nAsk for the dates, the budget and who travels. Then propose a day-by-day schedule with one flight and one hotel for each stop.',
};

const SCREENS = [
  'discover',
  'discover-list',
  'discover-empty',
  'discover-error',
  'discover-unavailable',
  'notifications',
  'notifications-empty',
  'memory',
  'memory-edit',
  'memory-empty',
  'my-agents',
  'my-agent',
  'devices',
  'about',
  'offline',
  'error',
] as const;
type Screen = (typeof SCREENS)[number];

/** Development builds only; see the layout. `?screen=` picks the screen. */
export default function DesignSecondaryPreview() {
  const params = useLocalSearchParams<{ screen?: string }>();
  const screen: Screen = SCREENS.includes(params.screen as Screen) ? (params.screen as Screen) : 'discover';
  return <Preview key={screen} screen={screen} />;
}

function Preview({ screen }: { screen: Screen }) {
  const design = useDesign();
  const [now] = useState(() => Date.now());
  const [layout, setLayout] = useState<DiscoverLayout>(screen === 'discover-list' ? 'list' : 'grid');
  const [filter, setFilter] = useState<NotificationFilter>('all');
  const noop = () => {};

  if (screen.startsWith('discover') && screen !== 'discover-unavailable') {
    const status = screen === 'discover-error' ? 'error' : 'ready';
    return (
      <>
        <Stack.Screen
          options={{
            title: 'Marketplace',
            ...largeTitleOptions(design),
            ...searchBarOptions(design, { placeholder: 'Search public agents', onChange: noop }),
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
          agents={screen === 'discover-empty' ? [] : SAMPLE_PUBLIC_AGENTS}
          projectId={SAMPLE_PROJECT_ID}
          layout={layout}
          status={status}
          query=""
          onOpen={() => router.push('/design-secondary/agent')}
          onRetry={noop}
          header={<WorkspacePillView origin={SAMPLE_ORIGIN} image={null} />}
        />
      </>
    );
  }

  switch (screen) {
    case 'discover-unavailable':
      return (
        <>
          <Stack.Screen options={{ title: 'Marketplace', ...largeTitleOptions(design) }} />
          <StatusScreen mark="small" title="Marketplace isn't available" body="This workspace does not offer public agents to mobile yet." />
        </>
      );
    case 'notifications':
    case 'notifications-empty': {
      const rows = screen === 'notifications' ? sampleInbox(now) : [];
      const filters = filterOptions(rows);
      return (
        <>
          <Stack.Screen
            options={{
              title: 'Notifications',
              ...headerActionOptions(
                rows.some((r) => !r.is_seen) ? [{ id: 'mark-all', icon: 'markAllRead', label: 'Mark all as read', onPress: noop }] : [],
                design,
              ),
            }}
          />
          <NotificationsView
            rows={filter === 'all' ? rows : rows.filter((r) => r.event_type === filter)}
            now={now}
            status="ready"
            filters={filters}
            filter={filter}
            onFilter={setFilter}
            onOpen={noop}
            onDismiss={async () => false}
            onRetry={noop}
          />
        </>
      );
    }
    case 'my-agents':
      return (
        <>
          <Stack.Screen options={{ title: 'My agents' }} />
          <MyAgentsView
            agents={SAMPLE_PUBLIC_AGENTS.slice(0, 3).map((agent, index) => ({ ...agent, published: index === 1 }))}
            projectId={SAMPLE_PROJECT_ID}
            status="ready"
            onOpen={noop}
            onRetry={noop}
            header={<MarketplaceHeader source="mine" onChange={noop} />}
          />
        </>
      );
    case 'my-agent':
      return (
        <>
          <Stack.Screen options={{ title: SAMPLE_MY_AGENT.name, headerRight: () => <Button title="Save" variant="plain" size="small" disabled onPress={noop} /> }} />
          <EditAgentView value={SAMPLE_MY_AGENT} onChange={noop} lockedText={null} error={null} starting={false} dirty={false} onStart={noop} />
        </>
      );
    case 'memory':
    case 'memory-edit':
    case 'memory-empty':
      return (
        <>
          <Stack.Screen
            options={{
              title: 'Memory',
              headerRight: screen === 'memory-empty' ? undefined : () => <Button title={screen === 'memory-edit' ? 'Done' : 'Edit'} variant="plain" size="small" onPress={noop} />,
            }}
          />
          <MemoryView
            status={{ kind: 'ready' }}
            rows={screen === 'memory-empty' ? [] : SAMPLE_MEMORIES}
            editing={screen === 'memory-edit'}
            banner={null}
            selectable
            onDelete={async () => false}
            onClearAll={noop}
            onRetry={noop}
          />
        </>
      );
    case 'devices':
      return (
        <>
          <Stack.Screen options={{ title: 'Signed-in devices' }} />
          <DevicesView
            status={{ kind: 'ready' }}
            devices={sampleDevices(now)}
            host="acme.example.com"
            age={(iso) => formatAge(iso, now)}
            banner={null}
            onRevoke={async () => false}
            onRetry={noop}
          />
        </>
      );
    case 'about':
      return (
        <>
          <Stack.Screen options={{ title: 'About' }} />
          <AboutView version="0.1.0" onPrivacy={noop} onSupport={noop} onDesignGallery={() => router.push('/design-gallery')} />
        </>
      );
    case 'offline':
      return (
        <>
          <Stack.Screen options={{ title: 'Chats' }} />
          <StatusScreen mark="small" title={OFFLINE_EMPTY.title} body={OFFLINE_EMPTY.body}>
            <Button title="Try again" size="small" variant="tonal" onPress={noop} />
          </StatusScreen>
        </>
      );
    case 'error':
      return (
        <>
          <Stack.Screen options={{ title: 'Chats' }} />
          <StatusScreen title="Couldn't load conversations" body="Check your connection and try again.">
            <Button title="Try again" size="small" variant="tonal" onPress={noop} />
          </StatusScreen>
        </>
      );
  }
}
