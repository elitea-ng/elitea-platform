import { useEffect, useState } from 'react';

import type { BlockedNotice } from '@elitea/client-core/stream';

import { isEmptyRunNotices, NO_RUN_NOTICES, type RunNotices } from '@/api/queries/guardrailNotices';
import { turnBlockedNotices } from '@/features/chat/blockedNotice';
import type { ChatMessage } from '@/features/chat/messageModel';
import { readGuardrailNotices } from '@/features/chat/useGuardrailNotices';

/**
 * The blocked notices of a stored failed answer (ADR-0058 E6.6): a reloaded
 * answer whose failure code maps to a notice kind reads the notices route
 * again for its run (`task_id`), so the reference shows after a restart too.
 *
 * Bounded: only a failed answer with a mapped code asks (`messageModel`
 * keeps `failure` for those only), each run once. Found notices are kept
 * (oldest out past `CACHE_LIMIT`); an empty answer or a failed read may be a
 * verdict not written yet, so it is kept only for `EMPTY_TTL_MS`.
 */

const CACHE_LIMIT = 200;
const EMPTY_TTL_MS = 30_000;
const cache = new Map<string, RunNotices>();
const emptyAt = new Map<string, number>();

function remember(key: string, found: RunNotices, now: number): void {
  if (isEmptyRunNotices(found)) {
    if (emptyAt.size >= CACHE_LIMIT) {
      const oldest = emptyAt.keys().next();
      if (!oldest.done) emptyAt.delete(oldest.value);
    }
    emptyAt.set(key, now);
    return;
  }
  if (cache.size >= CACHE_LIMIT) {
    const oldest = cache.keys().next();
    if (!oldest.done) cache.delete(oldest.value);
  }
  cache.set(key, found);
}

function knownEmpty(key: string, now: number): boolean {
  const at = emptyAt.get(key);
  if (at === undefined) return false;
  if (now - at < EMPTY_TTL_MS) return true;
  emptyAt.delete(key);
  return false;
}

/** Test hook: forget every read. */
export function __resetStoredBlockedNoticesForTests(): void {
  cache.clear();
  emptyAt.clear();
}

/** The run a stored answer's notices are read for, or null when it asks nothing. */
export function storedNoticeRun(message: Pick<ChatMessage, 'role' | 'failure' | 'runId' | 'isStreaming'>): string | null {
  if (message.role !== 'assistant' || message.isStreaming || message.failure === undefined) return null;
  return message.runId ?? null;
}

/** The notices a stored failed answer shows: its own (the cap stop) at once, the route's once read. */
export function useStoredBlockedNotices(
  projectId: number | null,
  message: Pick<ChatMessage, 'role' | 'failure' | 'runId' | 'isStreaming'>,
  reader: typeof readGuardrailNotices = readGuardrailNotices,
): readonly BlockedNotice[] {
  const runId = storedNoticeRun(message);
  const key = projectId !== null && runId !== null ? `${projectId}:${runId}` : null;
  const [found, setFound] = useState<{ key: string; route: RunNotices } | null>(() =>
    key !== null && cache.has(key) ? { key, route: cache.get(key) as RunNotices } : null,
  );

  useEffect(() => {
    if (key === null || projectId === null || runId === null) return undefined;
    const cached = cache.get(key);
    if (cached !== undefined) {
      setFound({ key, route: cached });
      return undefined;
    }
    if (knownEmpty(key, Date.now())) return undefined;
    const controller = new AbortController();
    void reader(projectId, runId, controller.signal).then((route) => {
      if (controller.signal.aborted) return;
      remember(key, route, Date.now());
      setFound({ key, route });
    });
    return () => controller.abort();
  }, [key, projectId, runId, reader]);

  const route = found !== null && found.key === key ? found.route : NO_RUN_NOTICES;
  return turnBlockedNotices(message.failure?.notice, { blocked: route.blocked, old: route.notices });
}
