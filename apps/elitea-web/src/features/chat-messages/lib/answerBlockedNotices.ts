/**
 * Which blocked notices an answer shows (ADR-0058 decision 10, E6.3).
 *
 * A failed turn's notice comes from its failure frame at once
 * (`response_metadata.blocked_notice`, without a reference: the refusal's
 * signal does not exist yet when the frame is written). When the turn
 * settles, the guardrail notices route answers with `blocked_notices`, which
 * carry the reference; they replace the frame's notice of the same kind. A
 * server before contract 1.72 sends only the old `notices`: a `blocked` or
 * `unavailable` one is shown as a guardrail notice of its stage, never with
 * the entry, the detector or the labels it carries.
 */
import { blockedNoticeOf, type BlockedNotice, type BlockedNoticeKind } from '@elitea/client-core/stream';

import type { RunGuardrailNotice } from '@/shared/api/generated/model';

/** The old notices that are refusals; `redacted` and `warned` are not. */
const REFUSAL_KINDS: ReadonlySet<string> = new Set(['blocked', 'unavailable']);

/**
 * The failure codes that map to a notice kind (E6.1b's code table): the
 * guardrail refusals, the throttle, the budgets, the run cap and the access
 * refusals. The notices route is asked for these, and for any failure whose
 * frame carried a notice.
 */
export const NOTICE_FAILURE_CODES: ReadonlySet<string> = new Set([
  'MODEL_REQUEST_REJECTED',
  'MODEL_UNAVAILABLE',
  'MODEL_RATE_LIMITED',
  'PROJECT_BUDGET_EXHAUSTED',
  'MEMBER_BUDGET_EXHAUSTED',
  'MODEL_BUDGET_EXHAUSTED',
  'CAP_REACHED',
  'MODEL_ACCESS_DENIED',
  'AUTHORIZATION_FAILED',
]);

/** The tool-row kinds: a refusal at one tool call. */
const TOOL_NOTICE_KINDS: ReadonlySet<BlockedNoticeKind> = new Set(['tool_denied', 'approval_rejected', 'egress_refused']);

/**
 * The blocked notice of a refused tool call (an `agent_tool_error`'s
 * `response_metadata`): a tool denied by policy, a rejected approval or an
 * egress refusal, shown at the call. A notice of another kind belongs to the
 * turn, not the row.
 */
export function toolBlockedNotice(responseMetadata: unknown): BlockedNotice | undefined {
  const notice = blockedNoticeOf(responseMetadata);
  return notice !== undefined && TOOL_NOTICE_KINDS.has(notice.kind) ? notice : undefined;
}

/** Whether an old notice is a refusal, which the blocked notice now shows. */
export function isRefusalNotice(notice: RunGuardrailNotice): boolean {
  return REFUSAL_KINDS.has(notice.kind);
}

function fromOldNotice(notice: RunGuardrailNotice): BlockedNotice {
  return { kind: 'guardrail', ...(notice.stage === 'output' ? { stage: 'output' } : { stage: 'input' }), reported: false };
}

/** The route's notices, else the old refusal notices as guardrail notices (one per stage). */
function routeNotices(blocked: readonly BlockedNotice[], old: readonly RunGuardrailNotice[]): readonly BlockedNotice[] {
  if (blocked.length > 0) return blocked;
  const byStage = new Map<string, BlockedNotice>();
  for (const notice of old.filter(isRefusalNotice)) byStage.set(notice.stage, fromOldNotice(notice));
  return [...byStage.values()];
}

/**
 * The notices an answer shows: the route's, then the frame's notice unless
 * the route answered one of its kind.
 */
export function answerBlockedNotices(
  frame: BlockedNotice | undefined,
  blocked: readonly BlockedNotice[],
  old: readonly RunGuardrailNotice[],
): readonly BlockedNotice[] {
  const fromRoute = routeNotices(blocked, old);
  if (frame === undefined || fromRoute.some((notice) => notice.kind === frame.kind)) return fromRoute;
  return [frame, ...fromRoute];
}
