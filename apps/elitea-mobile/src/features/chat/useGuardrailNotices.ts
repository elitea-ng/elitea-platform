import { useEffect, useState } from 'react';

import type { BlockedNotice } from '@elitea/client-core/stream';

import {
  fetchGuardrailNotices,
  isEmptyRunNotices,
  NO_RUN_NOTICES,
  type GuardrailNotice,
  type RunNotices,
} from '@/api/queries/guardrailNotices';
import {
  isRefusalNotice,
  noticesExplainFailure,
  nonRefusalNotices,
  NOTICE_FAILURE_CODES,
  turnBlockedNotices,
} from '@/features/chat/blockedNotice';
import type { LiveTurn } from '@/features/chat/turnController';
import type { TurnState } from '@/features/chat/turnReducer';
import type { ObjectId } from '@/api/ids';

/** What the thread shows under the turn just watched. */
export interface TurnGuardrailNotices {
  /** The run (or, before the run started, the question) the notices belong to. */
  readonly runId: string;
  /** The blocked notices (ADR-0058 decision 10): the frame's at once, the route's (with the reference) once read. */
  readonly blocked: readonly BlockedNotice[];
  /** The old notices still shown as their own line: redactions and warnings. */
  readonly notices: readonly GuardrailNotice[];
  /** The notices say why the turn failed, so the failure line is short. */
  readonly explainsFailure: boolean;
  /** The run cap of a `CAP_REACHED` failure, for the cap stop notice. */
  readonly cap?: string;
}

/** One read after the settle delay, and one more when it came back empty or failed (a verdict not written yet). */
const ATTEMPTS = 2;

/** Reads the notices of a run, asking once more when the first read finds none. */
export async function readGuardrailNotices(
  projectId: ObjectId,
  runId: string,
  signal: AbortSignal,
  fetcher: typeof fetchGuardrailNotices = fetchGuardrailNotices,
): Promise<RunNotices> {
  let found: RunNotices = NO_RUN_NOTICES;
  for (let attempt = 0; attempt < ATTEMPTS && isEmptyRunNotices(found) && !signal.aborted; attempt += 1) {
    found = await fetcher(projectId, runId, undefined, signal);
  }
  return found;
}

/**
 * Whether an ended turn can have notices worth a read: a finished answer (a
 * redaction or a warning), or a failure that a control may have refused: one
 * whose code maps to a notice kind, a budget refusal, a failure frame that
 * carried a notice, or a failure without a code (a failure node frame, which
 * is how an older server reports a guardrail block). A failure whose code is
 * known and maps to no notice kind asks nothing.
 */
export function turnAsksForNotices(turn: TurnState): boolean {
  if (turn.phase === 'done') return true;
  if (turn.phase !== 'failed' || turn.error === null) return false;
  const { notice, budget, code } = turn.error;
  return notice !== undefined || budget !== undefined || code === undefined || NOTICE_FAILURE_CODES.has(code);
}

/** The notices of a live turn: its frame's notice merged with what the route said about its run. */
export function turnNotices(live: LiveTurn | null, route: RunNotices): TurnGuardrailNotices | null {
  if (live === null) return null;
  const failed = live.turn.phase === 'failed' ? live.turn.error : null;
  const frame = failed?.notice;
  const blocked = turnBlockedNotices(frame, route);
  const notices = nonRefusalNotices(route.notices);
  if (blocked.length === 0 && notices.length === 0) return null;
  // A server before 1.72: an old block or unavailable notice explained the failure, as it did before.
  const oldRefusal = route.blocked.length === 0 && route.notices.some(isRefusalNotice);
  return {
    runId: live.execution?.executionId ?? `question-${live.questionId}`,
    blocked,
    notices,
    explainsFailure: failed !== null && (noticesExplainFailure(frame, blocked, failed?.code) || oldRefusal),
    ...(failed?.cap ? { cap: failed.cap } : {}),
  };
}

/**
 * Reads the guardrail notices of the live turn when it ends, once per run,
 * and only when it can have one (`turnAsksForNotices`). The notices belong to
 * the turn the person just watched: they stay until the next turn starts. A
 * turn that paused, or was handed to the outbox, has none yet. A failure
 * frame's notice shows at once, before the read.
 */
export function useGuardrailNotices(projectId: ObjectId | null, live: LiveTurn | null): TurnGuardrailNotices | null {
  const [found, setFound] = useState<{ runId: string; route: RunNotices } | null>(null);
  const runId = live?.execution?.executionId ?? null;
  const ended = live !== null && !live.queued && turnAsksForNotices(live.turn);

  useEffect(() => {
    if (projectId === null || runId === null || !ended) return undefined;
    const controller = new AbortController();
    void readGuardrailNotices(projectId, runId, controller.signal).then((route) => {
      if (!controller.signal.aborted) setFound({ runId, route });
    });
    return () => controller.abort();
  }, [projectId, runId, ended]);

  // A new run replaces the previous run's notices at once.
  const route = runId !== null && found !== null && found.runId === runId ? found.route : NO_RUN_NOTICES;
  return turnNotices(live, route);
}
