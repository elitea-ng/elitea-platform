/**
 * The guardrail notices of one settled answer (issue 2012).
 *
 * Asked once per answer, after the turn ends, and only for an answer that can
 * have one: a live answer (it carries the run id the stream followed), or a
 * failed answer whose code maps to a blocked notice kind (`NOTICE_FAILURE_CODES`,
 * ADR-0058 E6.3: a guardrail block, a throttle, a budget, a run cap, an access
 * refusal) or whose failure frame carried a notice. A transcript of old answers
 * never fans a request out per row: a reloaded failed answer asks once, bounded
 * by the cache below.
 *
 * Plain state and an effect, not react-query: the answer renders in trees that
 * have no query client (shared chats, the playback view, most unit tests), and
 * a notice is a courtesy that must never break the answer it sits under.
 */
import { useEffect, useState } from 'react';

import { fetchGuardrailNotices, NO_GUARDRAIL_NOTICES, type GuardrailNoticesAnswer } from '../api/guardrailNoticesApi';
import { NOTICE_FAILURE_CODES } from '../lib/answerBlockedNotices';

const NONE = NO_GUARDRAIL_NOTICES;

function isEmpty(answer: GuardrailNoticesAnswer): boolean {
  return answer.notices.length === 0 && answer.blockedNotices.length === 0;
}

/**
 * Notices found, so a remount does not ask again. Bounded: oldest out. Only a
 * non-empty answer is remembered for good: an empty list (or a failed read) may
 * be a verdict that was not written yet, so it is remembered only for
 * `EMPTY_TTL_MS`, after which the answer is asked about again.
 */
const CACHE_LIMIT = 200;
const EMPTY_TTL_MS = 30_000;
/** One read after the settle delay, and one more when it came back empty. */
const ATTEMPTS = 2;
const cache = new Map<string, GuardrailNoticesAnswer>();
const emptyAt = new Map<string, number>();

function remember(key: string, notices: GuardrailNoticesAnswer): void {
  if (isEmpty(notices)) {
    emptyAt.set(key, Date.now());
    return;
  }
  if (cache.size >= CACHE_LIMIT) {
    const oldest = cache.keys().next();
    if (!oldest.done) cache.delete(oldest.value);
  }
  cache.set(key, notices);
}

function knownEmpty(key: string): boolean {
  const at = emptyAt.get(key);
  if (at === undefined) return false;
  if (Date.now() - at < EMPTY_TTL_MS) return true;
  emptyAt.delete(key);
  return false;
}

export interface GuardrailNoticeSource {
  readonly projectId: string | undefined;
  /** The run the answer came from: `executionId` of a live answer, else the stored `taskId`. */
  readonly runId: string | undefined;
  /** The turn has ended: nothing is streaming or loading. */
  readonly settled: boolean;
  /** The answer carries an error. */
  readonly failed: boolean;
  readonly failureCode: string | undefined;
  /** The failure frame carried a blocked notice (it has no reference yet). */
  readonly framed?: boolean | undefined;
  /** The answer streamed in this session. */
  readonly live: boolean;
}

export function mayHaveGuardrailNotice(source: GuardrailNoticeSource): boolean {
  if (!source.settled || !source.projectId || !source.runId) return false;
  if (source.failed) return source.framed === true || (source.failureCode !== undefined && NOTICE_FAILURE_CODES.has(source.failureCode));
  return source.live;
}

/** Test seam: forget every remembered answer. */
export function resetGuardrailNoticeCache(): void {
  cache.clear();
  emptyAt.clear();
}

export function useGuardrailNotices(source: GuardrailNoticeSource): GuardrailNoticesAnswer {
  const enabled = mayHaveGuardrailNotice(source);
  const projectId = source.projectId ?? '';
  const runId = source.runId ?? '';
  const key = `${projectId}:${runId}`;
  const [found, setFound] = useState<{ readonly key: string; readonly notices: GuardrailNoticesAnswer } | undefined>(undefined);

  useEffect(() => {
    if (!enabled || cache.has(key) || knownEmpty(key)) return undefined;
    const controller = new AbortController();
    void (async () => {
      let notices: GuardrailNoticesAnswer = NONE;
      for (let attempt = 0; attempt < ATTEMPTS && isEmpty(notices); attempt += 1) {
        notices = await fetchGuardrailNotices(projectId, runId, undefined, controller.signal);
        if (controller.signal.aborted) return;
      }
      remember(key, notices);
      setFound({ key, notices });
    })();
    return () => { controller.abort(); };
  }, [enabled, key, projectId, runId]);

  if (!enabled) return NONE;
  return cache.get(key) ?? (found?.key === key ? found.notices : NONE);
}
