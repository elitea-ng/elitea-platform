import { useEffect, useMemo, useState } from 'react';

import { sendConversationAction, type ConversationAction } from '@/api/queries/conversationActions';
import { queryKeys } from '@/api/queries/keys';
import { queryClient } from '@/api/queryClient';
import { offlineStore } from '@/db/offlineStore';
import { appActivity } from '@/lib/appActivity';
import { log } from '@/lib/log';
import { network } from '@/lib/network';
import { getSession, subscribeSession } from '@/state/session';
import { bindOutbox } from '@/sync/appOutbox';
import { reportActionFailure } from '@/sync/actionFailures';
import { syncManager } from '@/sync/appSync';
import { patchConversationPages } from '@/sync/conversationPages';
import { ConversationOpsDrainer, enqueueOp, listOps, overlayOf, settledPagePatch, type ConversationOp, type ConversationOverlay } from '@/sync/conversationOps';
import type { ObjectId } from '@/api/ids';

/**
 * The app's Chats-list actions (rename, pin, archive, delete): queued in the encrypted store and
 * drained when the workspace can take them (src/sync/conversationOps.ts). With no store
 * (offline storage off by policy, or not unlocked yet) an action is sent at once and
 * reports failure to the screen instead.
 */

export { patchConversationPages } from '@/sync/conversationPages';

export { subscribeActionFailures, type ActionFailureListener } from '@/sync/actionFailures';

export const conversationOpsDrainer = new ConversationOpsDrainer({
  getDb: () => offlineStore.get(),
  send: (op) => sendConversationAction(op.projectId, op.conversationId, op.action),
  isOnline: () => network.isOnline(),
  isBlocked: () => getSession().upgradeRequired !== null,
  schedule: (delayMs, wake) => {
    const timer = setTimeout(wake, delayMs);
    return () => clearTimeout(timer);
  },
  onSettled: (op, outcome, { superseded }) => {
    if (outcome === 'rejected') reportActionFailure(op);
    const patch = settledPagePatch(op, outcome, superseded);
    if (patch !== null) patchConversationPages(queryClient, op.projectId, op.conversationId, patch);
    void queryClient.invalidateQueries({ queryKey: queryKeys.conversations(op.projectId) });
    void queryClient.invalidateQueries({ queryKey: queryKeys.localWork(op.projectId) });
    void queryClient.invalidateQueries({ queryKey: queryKeys.archived(op.projectId) });
    if (op.action.kind !== 'pin' && op.action.kind !== 'archive') void queryClient.invalidateQueries({ queryKey: [...queryKeys.projectRoot(op.projectId), 'conversation'] });
    syncManager.requestSync(op.projectId);
  },
});

/** Actions sent directly (no store), shown as pending until they settle. */
const inFlight = new Map<ObjectId, ConversationOp[]>();
const inFlightListeners = new Set<() => void>();
const notifyInFlight = () => {
  for (const listener of [...inFlightListeners]) listener();
};

export type ActionResult = 'queued' | 'done' | 'failed';

/**
 * Runs a list action: queued (and drained right away) when the store is open, else sent now.
 * `queued` means the device has it and the list already shows it.
 */
export async function runConversationAction(projectId: ObjectId, conversationId: ObjectId, action: ConversationAction): Promise<ActionResult> {
  const db = offlineStore.get();
  if (db !== null) {
    await enqueueOp(db, projectId, conversationId, action);
    const shown = conversationOpsDrainer.notify();
    conversationOpsDrainer.drain().catch((error: unknown) => log.warn('conversation ops drain failed', { error }));
    // Resolve once the list overlay shows it (the screen keeps the row hidden until then).
    await shown;
    return 'queued';
  }
  const op: ConversationOp = { projectId, conversationId, action, attempts: 0, nextAttemptMs: 0, createdMs: Date.now() };
  inFlight.set(projectId, [...(inFlight.get(projectId) ?? []), op]);
  notifyInFlight();
  try {
    const result = await sendConversationAction(projectId, conversationId, action);
    const ok = result.outcome === 'done' || (result.outcome === 'gone' && action.kind === 'delete');
    if (ok) patchConversationPages(queryClient, projectId, conversationId, action);
    // Same as the queue: a rename or pin of a conversation that is gone takes it off the list.
    else if (result.outcome === 'gone') patchConversationPages(queryClient, projectId, conversationId, { kind: 'delete' });
    void queryClient.invalidateQueries({ queryKey: queryKeys.conversations(projectId) });
    void queryClient.invalidateQueries({ queryKey: queryKeys.localWork(projectId) });
    void queryClient.invalidateQueries({ queryKey: queryKeys.archived(projectId) });
    return ok ? 'done' : 'failed';
  } finally {
    inFlight.set(
      projectId,
      (inFlight.get(projectId) ?? []).filter((o) => o !== op),
    );
    notifyInFlight();
  }
}

/** The queued and in-flight state of a project's conversations, live. */
export function useConversationOverlay(projectId: ObjectId | null): Map<ObjectId, ConversationOverlay> {
  const [queued, setQueued] = useState<ConversationOp[]>([]);
  const [direct, setDirect] = useState<ConversationOp[]>([]);
  useEffect(() => {
    let cancelled = false;
    const load = (): Promise<void> => {
      const db = offlineStore.get();
      if (db === null || projectId === null) {
        setQueued([]);
        return Promise.resolve();
      }
      return listOps(db, projectId)
        .then((ops) => {
          if (!cancelled) setQueued(ops);
        })
        .catch(() => {});
    };
    const loadDirect = () => setDirect(projectId === null ? [] : [...(inFlight.get(projectId) ?? [])]);
    void load();
    loadDirect();
    const unsubscribeOps = conversationOpsDrainer.subscribe(load);
    const unsubscribeStore = offlineStore.subscribe(load);
    inFlightListeners.add(loadDirect);
    return () => {
      cancelled = true;
      unsubscribeOps();
      unsubscribeStore();
      inFlightListeners.delete(loadDirect);
    };
  }, [projectId]);
  return useMemo(() => overlayOf([...queued, ...direct]), [queued, direct]);
}

let started = false;

/** Drains the action queue on reconnect, when the store opens, on foreground and when the update screen clears. */
export function startConversationOps(): void {
  if (started) return;
  started = true;
  bindOutbox({
    store: offlineStore,
    network,
    activity: appActivity,
    upgrade: { blocked: () => getSession().upgradeRequired !== null, subscribe: subscribeSession },
    drain: () => {
      conversationOpsDrainer.drain().catch((error: unknown) => log.warn('conversation ops drain failed', { error }));
    },
  });
}
