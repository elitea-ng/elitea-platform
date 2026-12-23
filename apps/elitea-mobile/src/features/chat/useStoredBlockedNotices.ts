import { useEffect, useState } from 'react';

import type { BlockedNotice } from '@elitea/client-core/stream';

import { fetchGuardrailNotices, NO_RUN_NOTICES, type RunNotices } from '@/api/queries/guardrailNotices';
import { turnBlockedNotices } from '@/features/chat/blockedNotice';
import type { ChatMessage } from '@/features/chat/messageModel';
import { readGuardrailNotices } from '@/features/chat/useGuardrailNotices';
import { getSession, subscribeSession } from '@/state/session';
import type { ObjectId } from '@/api/ids';

/**
 * The blocked notices of a stored failed answer (ADR-0058 E6.6): a reloaded
 * answer whose failure code maps to a notice kind reads the notices route
 * again for its run (`task_id`), so the reference shows after a restart too.
 *
 * Bounded: only a failed answer with a mapped code asks (`messageModel`
 * keeps `failure` for those only), and each run is read once per signed-in
 * session: two rows of the same run share one read, a row that scrolls away
 * mid-read still records its answer, and an empty answer is remembered too
 * (a stored answer's verdicts were written long ago). At most `CACHE_LIMIT`
 * runs are kept, oldest out. The cache is keyed by the workspace and the
 * server, and is emptied on sign-out, so one session never shows another's
 * notice or reference.
 */

const CACHE_LIMIT = 200;
const cache = new Map<string, RunNotices>();
const inflight = new Map<string, Promise<RunNotices>>();

function remember(key: string, found: RunNotices): void {
  if (!cache.has(key) && cache.size >= CACHE_LIMIT) {
    const oldest = cache.keys().next();
    if (!oldest.done) cache.delete(oldest.value);
  }
  cache.set(key, found);
}

function forgetAll(): void {
  cache.clear();
  inflight.clear();
}

subscribeSession(() => {
  if (getSession().credential === null) forgetAll();
});

/** Test hook: forget every read. */
export function __resetStoredBlockedNoticesForTests(): void {
  forgetAll();
}

/** The run a stored answer's notices are read for, or null when it asks nothing. */
export function storedNoticeRun(message: Pick<ChatMessage, 'role' | 'failure' | 'runId' | 'isStreaming'>): string | null {
  if (message.role !== 'assistant' || message.isStreaming || message.failure === undefined) return null;
  return message.runId ?? null;
}

function cacheKey(projectId: ObjectId | null, runId: string | null): string | null {
  if (projectId === null || runId === null) return null;
  const { workspaceId, serverOrigin } = getSession();
  return `${workspaceId ?? ''}|${serverOrigin ?? ''}|${projectId}|${runId}`;
}

/** A stored answer's verdicts were written long ago: no settle delay before the read. */
const readStoredNotices: typeof readGuardrailNotices = (projectId, runId, signal) =>
  readGuardrailNotices(projectId, runId, signal, (p, r, client, s) => fetchGuardrailNotices(p, r, client, s, 0));

/** One shared read per run: a second row of the same run waits for the first read. */
function sharedRead(key: string, projectId: ObjectId, runId: string, reader: typeof readGuardrailNotices): Promise<RunNotices> {
  const pending = inflight.get(key);
  if (pending !== undefined) return pending;
  // Not tied to one row's lifetime: the answer is recorded even when the row that asked has gone.
  const read = reader(projectId, runId, new AbortController().signal)
    .catch(() => NO_RUN_NOTICES)
    .then((found) => {
      if (inflight.get(key) === read) {
        inflight.delete(key);
        remember(key, found);
      }
      return found;
    });
  inflight.set(key, read);
  return read;
}

/**
 * The notices a stored failed answer shows: its own (the cap stop) at once,
 * without a run too, and the route's once read. Nothing for any other answer.
 */
export function useStoredBlockedNotices(
  projectId: ObjectId | null,
  message: Pick<ChatMessage, 'role' | 'failure' | 'runId' | 'isStreaming'>,
  reader: typeof readGuardrailNotices = readStoredNotices,
): readonly BlockedNotice[] {
  const runId = storedNoticeRun(message);
  const key = cacheKey(projectId, runId);
  // Only a read finished in this view lands in state, from the read's callback; a cached run is read during render.
  const [found, setFound] = useState<{ key: string; route: RunNotices } | null>(null);

  useEffect(() => {
    if (key === null || projectId === null || runId === null || cache.has(key)) return undefined;
    let live = true;
    void sharedRead(key, projectId, runId, reader).then((route) => {
      if (live) setFound({ key, route });
    });
    return () => {
      live = false;
    };
  }, [key, projectId, runId, reader]);

  if (message.role !== 'assistant' || message.isStreaming || message.failure === undefined) return [];
  const route = (found !== null && found.key === key ? found.route : key !== null ? cache.get(key) : undefined) ?? NO_RUN_NOTICES;
  return turnBlockedNotices(message.failure.notice, route);
}
