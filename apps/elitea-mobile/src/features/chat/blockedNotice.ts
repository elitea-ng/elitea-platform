import {
  BLOCKED_NOTICE_LINES,
  blockedNoticeText,
  fillBlockedNoticeMessage,
  type BlockedNotice,
  type BlockedNoticeKind,
} from '@elitea/client-core/stream';

import type { GuardrailNotice } from '@/api/queries/guardrailNotices';

/**
 * The one blocked notice on mobile (ADR-0058 decision 10, E6.6 #2426).
 *
 * A refusal the person was shown is the typed `BlockedNotice` of client
 * contract 1.72, parsed and worded by client-core. Mobile has no translation
 * library, so it shows the English source strings. The notice names the kind
 * of control only: never the guardrail entry, the detector, a finding label
 * or a score (those help a person tune an attack).
 *
 * A failed turn's notice comes from its failure frame at once (without a
 * reference: the refusal's signal does not exist yet). When the turn has
 * settled, the guardrail notices route answers with `blocked_notices`, which
 * carry the reference; a typed route notice of the same kind replaces the
 * frame's. A server before 1.72 sends only the old `notices`: a `blocked` or
 * `unavailable` one is shown as a guardrail notice of its stage, without the
 * entry, the detector or the labels it carries.
 */

/** The failure codes that map to a notice kind (E6.1b's code table, the same as the web's). */
const FAILURE_CODE_KINDS: Readonly<Record<string, BlockedNoticeKind>> = {
  MODEL_REQUEST_REJECTED: 'guardrail',
  MODEL_UNAVAILABLE: 'guardrail',
  MODEL_RATE_LIMITED: 'rate_limited',
  PROJECT_BUDGET_EXHAUSTED: 'budget_exceeded',
  MEMBER_BUDGET_EXHAUSTED: 'budget_exceeded',
  MODEL_BUDGET_EXHAUSTED: 'budget_exceeded',
  CAP_REACHED: 'cap_reached',
  MODEL_ACCESS_DENIED: 'access_denied',
  AUTHORIZATION_FAILED: 'access_denied',
};

/** The public failure code of a run stopped at a run cap (ADR-0041 decision 3). */
export const CAP_REACHED_CODE = 'CAP_REACHED';

/** The codes the notices route is asked for (and any failure whose frame carried a notice). */
export const NOTICE_FAILURE_CODES: ReadonlySet<string> = new Set(Object.keys(FAILURE_CODE_KINDS));

/** The kind a failure code means, or undefined for any other code. */
export function kindOfFailureCode(code: string | null | undefined): BlockedNoticeKind | undefined {
  return typeof code === 'string' && Object.hasOwn(FAILURE_CODE_KINDS, code) ? FAILURE_CODE_KINDS[code] : undefined;
}

/**
 * The run caps by name (`internal/domain/runcaps`), in the person's words. A
 * cap this app does not know is shown by its name: it is a fixed identifier
 * from the server, never free text.
 */
const CAP_NAMES: Readonly<Record<string, string>> = {
  max_wall_seconds: 'maximum run time',
  max_tool_calls: 'maximum number of tool calls',
  max_model_turns: 'maximum number of model turns',
  max_spend: 'maximum spend',
  max_records_read: 'maximum number of records read',
  max_browser_seconds: 'maximum browser time',
  browser_monthly_quota: 'monthly browser quota',
};

const CAP_ID = /^[a-z0-9_]{1,64}$/u;

/** The words for a cap name, or null when the server named none (or something that is not a cap id). */
export function capLabel(cap: string | null | undefined): string | null {
  if (typeof cap !== 'string' || !CAP_ID.test(cap)) return null;
  return Object.hasOwn(CAP_NAMES, cap) ? (CAP_NAMES[cap] as string) : cap;
}

/** The cap stop has no override on mobile: the notice says who can help. */
export const CAP_ASK_ADMIN = 'Ask an administrator if this work needs a higher limit.';

/** The notice of a CAP_REACHED failure before the route answers: the kind only (the frame has no reference). */
export function capReachedNotice(): BlockedNotice {
  return { kind: 'cap_reached', reported: false };
}

/** The text lines of a notice, without the reference (it is shown on its own, selectable, with a copy action). */
export function blockedNoticeLines(notice: BlockedNotice, cap?: string | null): string[] {
  const lines = blockedNoticeText(notice)
    .filter((message) => message.key !== BLOCKED_NOTICE_LINES.reference.key)
    .map((message) => fillBlockedNoticeMessage(message));
  if (notice.kind === 'cap_reached') {
    const label = capLabel(cap);
    if (label !== null) lines.splice(1, 0, `Limit: ${label}`);
    lines.push(CAP_ASK_ADMIN);
  }
  return lines;
}

/** The old notices that are refusals; `redacted` and `warned` are not. */
const REFUSAL_KINDS: ReadonlySet<string> = new Set(['blocked', 'unavailable']);

/** Whether an old notice is a refusal, which the blocked notice now shows. */
export function isRefusalNotice(notice: GuardrailNotice): boolean {
  return REFUSAL_KINDS.has(notice.kind);
}

/** The old refusal notices as guardrail notices, one per stage. */
function fromOldNotices(old: readonly GuardrailNotice[]): BlockedNotice[] {
  const byStage = new Map<string, BlockedNotice>();
  for (const notice of old.filter(isRefusalNotice)) {
    const stage = notice.stage === 'output' ? 'output' : 'input';
    byStage.set(stage, { kind: 'guardrail', stage, reported: false });
  }
  return [...byStage.values()];
}

/** What the route said about one run. */
export interface RouteNotices {
  /** The typed notices (`blocked_notices`), each with its reference. */
  readonly blocked: readonly BlockedNotice[];
  /** The old notices (`notices`). */
  readonly old: readonly GuardrailNotice[];
}

export const NO_ROUTE_NOTICES: RouteNotices = { blocked: [], old: [] };

/**
 * The blocked notices a turn shows. The frame's notice is the failure's own:
 * a typed route notice of its kind replaces it (adding the reference); an old
 * notice never does (it carries less). Mobile shows a refused tool call's
 * notice here too, under the answer: it has no per-call notice.
 */
export function turnBlockedNotices(frame: BlockedNotice | undefined, route: RouteNotices): BlockedNotice[] {
  const typed = route.blocked.length > 0;
  const fromRoute = typed ? [...route.blocked] : fromOldNotices(route.old);
  if (frame === undefined) return fromRoute;
  const replaced = typed && fromRoute.some((notice) => notice.kind === frame.kind);
  return replaced ? fromRoute : [frame, ...fromRoute.filter((notice) => notice.kind !== frame.kind)];
}

/**
 * Whether the notices explain why the turn failed, so the failure line is
 * left out: the frame carried a notice, or a notice is of the kind the
 * failure code means. A notice of another refusal earlier in the run does
 * not explain a model failure.
 */
export function noticesExplainFailure(frame: BlockedNotice | undefined, notices: readonly BlockedNotice[], failureCode: string | null | undefined): boolean {
  if (frame !== undefined) return true;
  const kind = kindOfFailureCode(failureCode);
  return kind !== undefined && notices.some((notice) => notice.kind === kind);
}

/** The old notices still shown as their own line: a redaction or a warning (not a refusal). */
export function nonRefusalNotices(old: readonly GuardrailNotice[]): GuardrailNotice[] {
  return old.filter((notice) => !isRefusalNotice(notice));
}
