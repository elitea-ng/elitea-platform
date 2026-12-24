/**
 * api/guardrailNoticesApi.ts — what the content guardrails did to one run
 * (ADR-0043 decision 1, issue 2012), through the generated
 * `listRunGuardrailNotices`.
 *
 *   GET /elitea_core/guardrail_notices/prompt_lib/{projectId}/{runId}
 *
 * The answer is typed (kind, stage, action, guardrail name, labels) and never
 * holds the inspected text or the matched value. Since client contract 1.72 it
 * also carries `blocked_notices`, the typed notices of the run's refusals with
 * their support references (ADR-0058 decision 10), read with client-core's
 * parser. The gateway writes its
 * verdicts up to a second after the request, so the read waits `settleMs`
 * first. A failed read is an empty list: a notice is a courtesy and must never
 * break the answer it sits under.
 */
import { isObjectId } from '@elitea/client-core/ids';
import { blockedNoticesOf, type BlockedNotice } from '@elitea/client-core/stream';

import { listRunGuardrailNotices } from '@/shared/api/generated/chat/chat';
import type { RunGuardrailNotice } from '@/shared/api/generated/model';

/** What the route says about one run: the old notices and the typed refusal notices. */
export interface GuardrailNoticesAnswer {
  readonly notices: readonly RunGuardrailNotice[];
  readonly blockedNotices: readonly BlockedNotice[];
}

/** An answer with nothing in it. */
export const NO_GUARDRAIL_NOTICES: GuardrailNoticesAnswer = { notices: [], blockedNotices: [] };

const RUN_ID = /^[A-Za-z0-9._-]{1,128}$/u;

/** How long a turn's verdicts may take to reach the table (the gateway flushes once a second). */
const GUARDRAIL_NOTICE_SETTLE_MS = 1500;

/* manifest: chat.listRunGuardrailNotices */
export async function fetchGuardrailNotices(
  projectId: string,
  runId: string,
  settleMs: number = GUARDRAIL_NOTICE_SETTLE_MS,
  signal?: AbortSignal,
): Promise<GuardrailNoticesAnswer> {
  if (!isObjectId(projectId) || !RUN_ID.test(runId)) return NO_GUARDRAIL_NOTICES;
  if (settleMs > 0) {
    await new Promise<void>((resolve) => {
      const timer = setTimeout(resolve, settleMs);
      signal?.addEventListener('abort', () => { clearTimeout(timer); resolve(); }, { once: true });
    });
  }
  if (signal?.aborted) return NO_GUARDRAIL_NOTICES;
  try {
    const envelope = await listRunGuardrailNotices(projectId, runId, signal ? { signal } : undefined);
    const body = (envelope as unknown as { readonly data?: { readonly notices?: unknown } }).data;
    return {
      notices: Array.isArray(body?.notices) ? (body.notices as readonly RunGuardrailNotice[]) : [],
      blockedNotices: blockedNoticesOf(body),
    };
  } catch {
    return NO_GUARDRAIL_NOTICES;
  }
}
