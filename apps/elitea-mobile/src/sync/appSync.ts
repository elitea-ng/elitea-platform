import type { AppStateStatus } from 'react-native';

import { saveConversationDetail, type ConversationDetail } from '@/db/repo';
import { offlineStore, type OfflineStore } from '@/db/offlineStore';
import { appActivity } from '@/lib/appActivity';
import { log } from '@/lib/log';
import { speaksContract } from '@/api/discovery';
import { HANDOFF_CONTRACT } from '@/features/localWork/model';
import { getWorkspaceInfo } from '@/state/workspaceInfo';
import { getSession, subscribeSession, type SessionState } from '@/state/session';
import { SyncManager } from '@/sync/syncManager';
import { parseObjectId, type ObjectId } from '@/api/ids';

const changeListeners = new Set<(projectId: ObjectId) => void>();

/**
 * Told after a sync run changed stored data of a project (the widget
 * snapshot is rewritten after sync, src/features/surfaces/).
 */
export function subscribeSyncChanges(listener: (projectId: ObjectId) => void): () => void {
  changeListeners.add(listener);
  return () => {
    changeListeners.delete(listener);
  };
}

/** The app's sync manager, over the app's offline store. */
export const syncManager = new SyncManager({
  getDb: () => offlineStore.get(),
  // The Local work list exists from client contract 1.8 (the same gate as the Chats filter).
  localWork: () => speaksContract(getWorkspaceInfo()?.discovery, HANDOFF_CONTRACT.major, HANDOFF_CONTRACT.minor),
  // Client contract 1.10: the delta carries `archived` on every call (archived rows kept, marked).
  archive: () => speaksContract(getWorkspaceInfo()?.discovery, 1, 10),
  onChanged: (projectId) => {
    for (const listener of [...changeListeners]) {
      try {
        listener(projectId);
      } catch (error) {
        log.warn('sync change listener failed', { error });
      }
    }
  },
});

export interface SyncBindingDeps {
  store: Pick<OfflineStore, 'subscribe' | 'status'>;
  session: { get(): SessionState; subscribe(listener: () => void): () => void };
  activity: { addEventListener(type: 'change', listener: (state: AppStateStatus) => void): { remove(): void } };
  manager: Pick<SyncManager, 'requestSync'>;
}

/**
 * When to sync the selected project: as soon as the store opens (after
 * unlock), when the selected project changes, and when the app comes back to
 * the foreground. (Connectivity regained is added by the outbox wiring; a
 * successful list read also asks for one.)
 */
export function bindSync(deps: SyncBindingDeps): () => void {
  let wasOpen = deps.store.status === 'open';
  let project = deps.session.get().projectId;
  const request = () => deps.manager.requestSync(deps.session.get().projectId);
  const subs = [
    deps.store.subscribe(() => {
      const open = deps.store.status === 'open';
      if (open && !wasOpen) request();
      wasOpen = open;
    }),
    deps.session.subscribe(() => {
      const next = deps.session.get().projectId;
      if (next !== project) {
        project = next;
        request();
      }
    }),
  ];
  const activity = deps.activity.addEventListener('change', (state) => {
    if (state === 'active') request();
  });
  if (wasOpen) request();
  return () => {
    for (const unsubscribe of subs) unsubscribe();
    activity.remove();
  };
}

let started = false;

export function startSync(): void {
  if (started) return;
  started = true;
  bindSync({
    store: offlineStore,
    session: { get: getSession, subscribe: subscribeSession },
    activity: appActivity,
    manager: syncManager,
  });
}

/**
 * A conversation was read from the network: keep that read (participants,
 * uuid) for offline use and bring its transcript up to date. No-op while the
 * store is closed.
 */
export function rememberConversation(projectId: ObjectId, detail: ConversationDetail): void {
  const db = offlineStore.get();
  if (db === null) return;
  saveConversationDetail(db, projectId, detail)
    .then(() => {
      const id = parseObjectId(detail.id);
      if (id !== null) return syncManager.syncTranscript(projectId, id);
    })
    .catch((error: unknown) => log.warn('conversation not kept offline', { error }));
}
