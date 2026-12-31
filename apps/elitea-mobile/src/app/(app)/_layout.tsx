import { router, Stack } from 'expo-router';

import { useDesign } from '@/design/DesignProvider';
import { Button, sheetOptions } from '@/ui';

import { useQuickActions } from '@/features/quickActions/useQuickActions';
import { useWidgetSnapshot } from '@/features/surfaces/useWidgetSnapshot';
import { useAppIntentHandler } from '@/features/intents/useAppIntentHandler';
import { solidHeaderOptions, workspaceHeaderOptions, workspaceTitleBeside } from '@/features/workspaces/workspaceHeader';
import { noteStack, stackRoutes } from '@/linking/openSheets';
import { useSelfIdentityRefresh } from '@/state/selfIdentity';
import { useTelemetryNotice } from '@/telemetry/useTelemetryNotice';

// A render error in a signed-in screen: reported (ADR-0058 E9.5), with expo-router's retry.
export { RouteErrorBoundary as ErrorBoundary } from '@/telemetry/ErrorBoundary';

// A screen opened straight from outside the app (a widget, a Live Activity, a link) keeps the
// tabs (the conversation list) beneath it, so Back works.
export const unstable_settings = { anchor: '(tabs)' };

export default function AppLayout() {
  // "Who am I", once per session: tells my messages from other people's.
  useSelfIdentityRefresh();
  // Home-screen quick actions for the active workspace (titles only when the policy allows).
  useQuickActions();
  // Home-screen and lock-screen widgets: counts of the active workspace (titles only when the policy allows).
  useWidgetSnapshot();
  // Siri and Shortcuts: open-app intents only (agent names only when the policy allows titles).
  useAppIntentHandler();
  // The first-run notice about error reports (ADR-0058 E9.7): once per workspace, before any report.
  useTelemetryNotice();
  const design = useDesign();
  // The switchers are native sheets with detents (§4.10): grabber, swipe-down and Android back
  // close them, and Done is there for VoiceOver and Switch Control users (audit 2.9).
  const switcher = {
    ...sheetOptions(design, 'half'),
    headerRight: () => <Button title="Done" variant="plain" size="small" onPress={() => router.back()} />,
  };
  return (
    // Every signed-in screen names the active workspace's host in its header. The tabs carry
    // their own stacks (and headers); a thread, an agent page and the sheets sit above them.
    <Stack screenOptions={workspaceHeaderOptions} screenListeners={{ state: (event) => noteStack(stackRoutes(event.data)) }}>
      {/* Its title is the back label of every screen above the tabs. */}
      <Stack.Screen name="(tabs)" options={{ headerShown: false, title: 'Back' }} />
      {/* Its list is inverted: the system's blur at the edges of a scroll view would cover all of it. */}
      <Stack.Screen
        name="c/[id]"
        options={{
          title: 'Conversation',
          ...solidHeaderOptions(design),
          ...workspaceTitleBeside(210),
          scrollEdgeEffects: { top: 'hidden', bottom: 'hidden', left: 'hidden', right: 'hidden' },
        }}
      />
      <Stack.Screen name="projects" options={{ title: 'Projects', ...switcher }} />
      <Stack.Screen name="workspaces" options={{ title: 'Workspaces', ...switcher }} />
      {/* Rename a chat (client contract 1.4): a sheet with Cancel and Save in its bar (§4.10). */}
      <Stack.Screen name="rename" options={{ title: 'Rename', ...sheetOptions(design, 'half') }} />
      {/* A cloud thread's push and pull-request credential (client contract 1.29): choosing a row saves it. */}
      <Stack.Screen name="pr-credential" options={{ title: 'Pushes and pull requests', ...switcher }} />
      {/* A modal always has a visible way out (audit 2.10): Cancel for VoiceOver and Switch Control. */}
      <Stack.Screen
        name="new"
        options={{
          title: 'New chat',
          ...solidHeaderOptions(design),
          presentation: 'modal',
          headerLeft: () => <Button title="Cancel" variant="plain" size="small" onPress={() => router.back()} />,
        }}
      />
      {/* Create an agent (client contract 1.28), from New chat; Save opens a chat with it. */}
      <Stack.Screen
        name="agent-new"
        options={{
          title: 'New agent',
          presentation: 'modal',
          headerLeft: () => <Button title="Cancel" variant="plain" size="small" onPress={() => router.back()} />,
        }}
      />
      {/* One of my agents, from Marketplace: start a chat or change its text. */}
      <Stack.Screen name="my-agent/[id]" options={{ title: 'Agent' }} />
      {/* Settings is no tab: the avatar at the top left of every tab opens it, with a Back button. */}
      <Stack.Screen name="settings" options={{ title: 'Settings' }} />
      <Stack.Screen name="notifications" options={{ title: 'Notifications' }} />
      <Stack.Screen name="archived" options={{ title: 'Archived chats' }} />
      <Stack.Screen name="memory" options={{ title: 'Memory' }} />
      {/* DeepWiki reading (#3994 L9): the project's wikis, a wiki's tree, a page. Read only. */}
      <Stack.Screen name="wikis" options={{ title: 'Wikis' }} />
      <Stack.Screen name="wiki/[toolkitId]/index" options={{ title: 'Wiki' }} />
      <Stack.Screen name="wiki/[toolkitId]/page" options={{ title: 'Page' }} />
      <Stack.Screen name="workforce-proposals" options={{ title: 'Workforce proposals' }} />
      <Stack.Screen name="agent-memory/[id]" options={{ title: 'Agent memory' }} />
      <Stack.Screen name="agent-delegations/[id]" options={{ title: 'Delegations' }} />
      <Stack.Screen name="devices" options={{ title: 'Signed-in devices' }} />
      {/* A security signal from its notification (ADR-0058 E5.16): read-only. */}
      <Stack.Screen name="security-signals/[id]" options={{ title: 'Security signal' }} />
      <Stack.Screen name="about" options={{ title: 'About' }} />
      {/* An agent from Discover opens as a sheet over the catalogue (docs/screens.md §6), at full
          height: its one action, Start chat, follows a description of any length (S5). */}
      <Stack.Screen name="discover/[id]" options={{ title: '', ...switcher, ...sheetOptions(design, 'detail') }} />
    </Stack>
  );
}
