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
 * refusals.
 */
const FAILURE_CODE_KINDS: Readonly<Record<string, BlockedNoticeKind>> = {
  MODEL_REQUEST_REJECTED: 'guardrail',
  MODEL_GUARDRAIL_BLOCKED: 'guardrail',
  MODEL_UNAVAILABLE: 'guardrail',
  MODEL_RATE_LIMITED: 'rate_limited',
  PROJECT_BUDGET_EXHAUSTED: 'budget_exceeded',
  MEMBER_BUDGET_EXHAUSTED: 'budget_exceeded',
  MODEL_BUDGET_EXHAUSTED: 'budget_exceeded',
  CAP_REACHED: 'cap_reached',
  MODEL_ACCESS_DENIED: 'access_denied',
  AUTHORIZATION_FAILED: 'access_denied',
};

/** The codes the notices route is asked for (and any failure whose frame carried a notice). */
export const NOTICE_FAILURE_CODES: ReadonlySet<string> = new Set(Object.keys(FAILURE_CODE_KINDS));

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

/** The old refusal notices as guardrail notices, one per stage. */
function fromOldNotices(old: readonly RunGuardrailNotice[]): readonly BlockedNotice[] {
  const byStage = new Map<string, BlockedNotice>();
  for (const notice of old.filter(isRefusalNotice)) byStage.set(notice.stage, fromOldNotice(notice));
  return [...byStage.values()];
}

/** The kind a failure code means (E6.1b's table), or undefined for any other code. */
function kindOfFailureCode(code: string | undefined): BlockedNoticeKind | undefined {
  return code !== undefined && Object.hasOwn(FAILURE_CODE_KINDS, code) ? FAILURE_CODE_KINDS[code] : undefined;
}

/**
 * The blocked notice a tool action carries (`blockedNotice`, set by the
 * stream reducer from its `agent_tool_error`), re-parsed because an action
 * draft's extra fields are untyped; undefined for any other value or kind.
 */
export function actionBlockedNotice(action: { readonly [key: string]: unknown }): BlockedNotice | undefined {
  return toolBlockedNotice({ blocked_notice: action['blockedNotice'] });
}

/** What the route said about one run, as the hook returns it. */
export interface RouteNotices {
  /** The typed notices (`blocked_notices`), each with its reference. */
  readonly blocked: readonly BlockedNotice[];
  /** The old notices (`notices`). */
  readonly old: readonly RunGuardrailNotice[];
}

/**
 * The notices an answer shows. The frame's notice is the failure's own: a
 * typed route notice of its kind replaces it (adding the reference), an old
 * notice never does (it carries less). A tool-row kind from the route is
 * shown at its call, not under the answer, unless it is the failure's own.
 */
export function answerBlockedNotices(frame: BlockedNotice | undefined, route: RouteNotices): readonly BlockedNotice[] {
  const typed = route.blocked.length > 0;
  const fromRoute = (typed ? route.blocked : fromOldNotices(route.old))
    .filter((notice) => !TOOL_NOTICE_KINDS.has(notice.kind) || notice.kind === frame?.kind);
  if (frame === undefined) return fromRoute;
  const replaced = typed && fromRoute.some((notice) => notice.kind === frame.kind);
  return replaced ? fromRoute : [frame, ...fromRoute.filter((notice) => notice.kind !== frame.kind)];
}

/**
 * Whether the notices explain why the turn failed, so the generic error is
 * left out: the failure frame carried a notice, or a notice is of the kind
 * the failure code means. A notice of another refusal in the run (an
 * earlier refused tool call) does not explain a model failure.
 */
export function noticesExplainFailure(frame: BlockedNotice | undefined, notices: readonly BlockedNotice[], failureCode: string | undefined): boolean {
  if (frame !== undefined) return true;
  const kind = kindOfFailureCode(failureCode);
  return kind !== undefined && notices.some((notice) => notice.kind === kind);
}
