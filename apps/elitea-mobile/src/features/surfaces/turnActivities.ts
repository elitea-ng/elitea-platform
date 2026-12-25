import { Platform } from 'react-native';

import { parseObjectId } from '@/api/ids';
import { queryClient } from '@/api/queryClient';
import { listLiveTurns, subscribeLiveTurns } from '@/features/chat/turnController';
import { TurnActivityController, type ActivityFactory } from '@/features/surfaces/turnActivityController';
import { activityTitlePreview } from '@/features/surfaces/turnActivityModel';
import { appActivity } from '@/lib/appActivity';
import { log } from '@/lib/log';
import { registerWipeHook } from '@/security/endSession';
import { getPolicy, subscribePolicy } from '@/security/policy';
import { getSession } from '@/state/session';

/**
 * The app's Live Activity controller (src/features/surfaces/turnActivityController.ts),
 * over the live turns, the app's activity (a locked app counts as
 * background), the workspace's notification preview (titles also need allow_system_surfaces) and the active
 * workspace. Started once at launch; a wipe or a switch ends every activity.
 */

function nativeFactory(): ActivityFactory | null {
  if (Platform.OS !== 'ios') return null;
  try {
    // Lazy, iOS only: there is no Live Activity module on Android or web.
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    return (require('@/features/surfaces/TurnActivity') as typeof import('@/features/surfaces/TurnActivity')).turnActivity;
  } catch (error) {
    log.warn('live activities unavailable', { error });
    return null;
  }
}

/** The conversation's title from the query cache (`<projectId>:<conversation id>`), or null. */
export function cachedConversationTitle(key: string): string | null {
  const split = key.indexOf(':');
  const projectId = parseObjectId(key.slice(0, split));
  const conversationId = key.slice(split + 1).toLowerCase();
  if (projectId === null) return null;
  for (const [, data] of queryClient.getQueriesData<{ id?: unknown; name?: unknown }>({ queryKey: ['p', projectId, 'conversation'] })) {
    if (data && typeof data.id === 'string' && data.id.toLowerCase() === conversationId && typeof data.name === 'string') return data.name;
  }
  return null;
}

let controller: TurnActivityController | null = null;

export function startTurnActivities(): void {
  if (controller) return;
  controller = new TurnActivityController({
    factory: nativeFactory(),
    turns: { list: listLiveTurns, subscribe: subscribeLiveTurns },
    appState: {
      current: () => appActivity.currentState,
      subscribe: (listener) => {
        const sub = appActivity.addEventListener('change', listener);
        return () => sub.remove();
      },
    },
    preview: { get: () => activityTitlePreview(getPolicy()), subscribe: subscribePolicy },
    workspaceId: () => getSession().workspaceId,
    titleFor: cachedConversationTitle,
  });
  controller.start();
}

// Nothing of a workspace outlives its session or a switch on the lock screen.
// Early (before the capped server revoke): the lock screen and the Dynamic
// Island are state the OS keeps outside the app, so a kill during "Signing
// out..." must not leave a conversation title there (QA-SEC-1, like the widget
// snapshot and the Siri catalog). endAll is synchronous and local.
registerWipeHook('live_activities', () => controller?.endAll(), { early: true });
