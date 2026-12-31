import { router, Stack } from 'expo-router';
import { useHeaderHeight } from 'expo-router/react-navigation';
import { useState } from 'react';
import { useWindowDimensions } from 'react-native';

import { flattenConversationPages, useConversations } from '@/api/queries/conversations';
import type { ObjectId } from '@/api/ids';
import { useDesign } from '@/design/DesignProvider';
import { buildRecentRows } from '@/features/chats/chatListModel';
import { useChatRowActions } from '@/features/chats/useChatRowActions';
import { firstNameOf, HOME_RECENTS, HomeView, homeHeaderOptions, homeTitleWidth, type HomeScroll } from '@/features/home/HomeView';
import { openSettings } from '@/features/home/HeaderAvatar';
import { WithMessageBar } from '@/features/messageBar/DockedMessageBar';
import { useNotificationCount } from '@/features/notifications/NotificationBell';
import { useProjectLabel } from '@/features/projects/ProjectChip';
import { useProjectSelection } from '@/features/projects/useProjectSelection';
import { useActiveWorkspace } from '@/features/workspaces/activeWorkspace';
import { usePullRefresh } from '@/lib/usePullRefresh';
import { useSelfProfile } from '@/state/selfIdentity';
import { useConversationOverlay } from '@/sync/appConversationOps';
import { bottomBarsClearance, GradientBackground, uiPlatform } from '@/ui';

/** Home (docs/screens.md §2): the signed-in landing tab. */
export default function HomeScreen() {
  const design = useDesign();
  const profile = useSelfProfile();
  const workspace = useActiveWorkspace();
  const project = useProjectLabel();
  const selection = useProjectSelection();
  const conversations = useConversations(selection.projectId);
  const unseen = useNotificationCount();
  const [scroll, setScroll] = useState<HomeScroll>('rest');
  const headerHeight = useHeaderHeight();
  const { width } = useWindowDimensions();
  const pull = usePullRefresh(conversations.refetch);
  const openChat = (id: ObjectId) => router.push({ pathname: '/c/[id]', params: { id: String(id) } });
  const overlay = useConversationOverlay(selection.projectId);
  const { actions, hidden, toast } = useChatRowActions(selection.projectId, { onOpen: openChat });
  const recents = buildRecentRows({ loaded: flattenConversationPages(conversations.data?.pages), overlay, hidden }).slice(0, HOME_RECENTS);
  const offline = conversations.data?.pages.some((page) => page.offline === true) ?? false;
  const loading = selection.projectId === null || conversations.isLoading;
  return (
    <GradientBackground>
      <WithMessageBar>
        <Stack.Screen
          options={homeHeaderOptions(design, {
            collapsed: scroll === 'collapsed',
            scrolled: scroll !== 'rest',
            userName: profile?.name ?? null,
            avatarUri: null,
            unseen,
            onBell: () => router.push('/notifications'),
            onAvatar: openSettings,
            workspace: design.accessibilityLayout ? null : workspace,
            project,
            onWorkspace: () => router.push('/projects'),
            titleMaxWidth: homeTitleWidth(width),
          })}
        />
        <HomeView
          firstName={firstNameOf(profile?.name)}
          workspace={workspace}
          project={project}
          onWorkspace={() => router.push('/projects')}
          offline={offline}
          noProject={selection.noProject}
          recents={loading && !selection.noProject ? null : recents}
          recentsFailed={conversations.error != null}
          onRetry={() => void conversations.refetch()}
          onOpenChat={openChat}
          onSeeAll={() => router.navigate('/chats')}
          {...pull}
          actions={actions}
          bottomInset={bottomBarsClearance()}
          topInset={uiPlatform === 'android' ? headerHeight : 0}
          scrollRestInset={uiPlatform === 'ios' ? headerHeight : 0}
          onScrollState={(next) => {
            if (next !== scroll) setScroll(next);
          }}
        />
        {toast}
      </WithMessageBar>
    </GradientBackground>
  );
}
