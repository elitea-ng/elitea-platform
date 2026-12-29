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
import { handOff, type ThenAction } from '@/features/intents/intentHandoff';
import { useNotificationCount } from '@/features/notifications/NotificationBell';
import { useProjectLabel } from '@/features/projects/ProjectChip';
import { useProjectSelection } from '@/features/projects/useProjectSelection';
import { canDictateOnDevice } from '@/features/speech/dictation';
import { useActiveWorkspace } from '@/features/workspaces/activeWorkspace';
import { usePullRefresh } from '@/lib/usePullRefresh';
import { useSelfProfile } from '@/state/selfIdentity';
import { useConversationOverlay } from '@/sync/appConversationOps';
import { GradientBackground, uiPlatform } from '@/ui';

/** Opens New chat; it then dictates, or makes the chat and opens the photo or file picker, once. */
function newChatThen(then: ThenAction) {
  router.push({ pathname: '/new', params: { intent: handOff({ agent: null, prefill: null, then }) } });
}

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
  const [dictation] = useState(canDictateOnDevice);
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
      <Stack.Screen
        options={homeHeaderOptions(design, {
          collapsed: scroll === 'collapsed',
          scrolled: scroll !== 'rest',
          userName: profile?.name ?? null,
          avatarUri: null,
          unseen,
          onBell: () => router.push('/notifications'),
          onAvatar: () => router.navigate('/settings'),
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
        onNewChat={() => router.push('/new')}
        onDiscover={() => router.navigate('/discover')}
        onVoice={dictation ? () => newChatThen('dictate') : null}
        onAttachPhoto={() => newChatThen('photos')}
        onAttachFile={() => newChatThen('files')}
        {...pull}
        actions={actions}
        topInset={uiPlatform === 'android' ? headerHeight : 0}
        scrollRestInset={uiPlatform === 'ios' ? headerHeight : 0}
        onScrollState={(next) => {
          if (next !== scroll) setScroll(next);
        }}
      />
      {toast}
    </GradientBackground>
  );
}
