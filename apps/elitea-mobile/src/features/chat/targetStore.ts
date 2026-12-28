import { useCallback, useSyncExternalStore } from 'react';

import { registerWipeHook } from '@/security/endSession';
import type { ObjectId } from '@/api/ids';

/**
 * The agent a conversation's messages go to, as the user last picked it
 * ("To:" chip or "#"), per conversation. Memory only (a relaunch falls back
 * to the agent that answered last) and wiped with the session.
 */

const targets = new Map<string, ObjectId>();
const listeners = new Set<() => void>();

function emit() {
  for (const listener of [...listeners]) listener();
}

export function targetKey(projectId: ObjectId, conversationRef: string): string {
  return `${projectId}:${conversationRef}`;
}

export function getTarget(key: string): ObjectId | null {
  return targets.get(key) ?? null;
}

export function setTarget(key: string, participantId: ObjectId | null): void {
  if (participantId === null) targets.delete(key);
  else targets.set(key, participantId);
  emit();
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function useTarget(key: string | null): ObjectId | null {
  const read = useCallback(() => (key ? getTarget(key) : null), [key]);
  return useSyncExternalStore(subscribe, read, read);
}

export function clearTargets(): void {
  targets.clear();
  emit();
}

registerWipeHook('chat_targets', clearTargets);
