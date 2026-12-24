import { blockedNoticesOf, type BlockedNotice } from '@elitea/client-core/stream';

import { sessionApiClient, type ApiClient } from '@/api/client';
import type { components } from '@/api/generated/elitea.gen';
import { type ObjectId, isObjectId } from '@/api/ids';

/**
 * What the content guardrails did to one run (ADR-0043 decision 1, issue 2012),
 * from `listRunGuardrailNotices`:
 *
 *   GET /elitea_core/guardrail_notices/prompt_lib/{project_id}/{run_id}
 *
 * A notice is typed (kind, stage, action, guardrail name, labels such as
 * `email`) and never holds the inspected text or the matched value. The
 * gateway writes its verdicts up to a second after the request, so a read
 * waits `NOTICE_SETTLE_MS` first. A failed read is an empty list: a notice is
 * a courtesy and must never break the answer it sits under.
 *
 * Client contract 1.72 (ADR-0058 decision 10) adds `blocked_notices`: the
 * typed notices of the run's refusals, each with its support reference,
 * parsed by client-core (`blockedNoticesOf`, at most 16).
 */
export type GuardrailNotice = components['schemas']['RunGuardrailNotice'];

/** What the route said about one run. */
export interface RunNotices {
  /** The old typed notices (`notices`). */
  readonly notices: GuardrailNotice[];
  /** The blocked notices (`blocked_notices`, client contract 1.72); empty from an older server. */
  readonly blocked: readonly BlockedNotice[];
}

export const NO_RUN_NOTICES: RunNotices = { notices: [], blocked: [] };

/** Nothing was found: an empty answer or a failed read. */
export function isEmptyRunNotices(found: RunNotices): boolean {
  return found.notices.length === 0 && found.blocked.length === 0;
}

export const NOTICE_SETTLE_MS = 1500;

const RUN_ID = /^[A-Za-z0-9._-]{1,128}$/u;

function pause(ms: number, signal: AbortSignal | undefined): Promise<void> {
  return new Promise((resolve) => {
    const timer = setTimeout(resolve, ms);
    signal?.addEventListener('abort', () => {
      clearTimeout(timer);
      resolve();
    }, { once: true });
  });
}

export async function fetchGuardrailNotices(
  projectId: ObjectId,
  runId: string,
  client: ApiClient = sessionApiClient(),
  signal?: AbortSignal,
  settleMs: number = NOTICE_SETTLE_MS,
): Promise<RunNotices> {
  if (!isObjectId(projectId) || !RUN_ID.test(runId)) return NO_RUN_NOTICES;
  if (settleMs > 0) await pause(settleMs, signal);
  if (signal?.aborted) return NO_RUN_NOTICES;
  try {
    const { data, response } = await client.GET('/elitea_core/guardrail_notices/prompt_lib/{project_id}/{run_id}', {
      params: { path: { project_id: String(projectId), run_id: runId } },
      signal,
    });
    if (!response.ok) return NO_RUN_NOTICES;
    const notices = Array.isArray(data?.notices) ? data.notices.filter((n) => typeof n?.kind === 'string' && typeof n.guardrail === 'string') : [];
    return { notices, blocked: blockedNoticesOf(data) };
  } catch {
    return NO_RUN_NOTICES;
  }
}
