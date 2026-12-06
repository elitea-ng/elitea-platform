/**
 * The blocked notice (client contract 1.72, ADR-0058 decision 10).
 *
 * A refusal the person was shown is one typed object, `BlockedNotice` in
 * `v2.yaml`, the same on web, desktop and mobile: the kind of control that
 * refused, the stage for a guardrail, the control's display name when the
 * tenant allows it, a support reference to give to an administrator, the
 * wait of a throttle and whether refusals are reported. It travels as
 * `response_metadata.blocked_notice` on a failure frame (`error`,
 * `llm_error`, `agent_exception`) and on an `agent_tool_error`, and as
 * `blocked_notices` on the run's guardrail notices.
 *
 * This module parses it once and words it once. A notice of a kind this
 * client does not know parses to `undefined`: the client shows its generic
 * failure, as before. Nothing here throws.
 *
 * The notice names the kind and never the detector, a finding label or a
 * score: those help a person tune an attack. The texts below follow the same
 * rule (blockedNotice.test.ts checks every one).
 */

export const BLOCKED_NOTICE_KINDS = [
  'guardrail',
  'tool_denied',
  'approval_rejected',
  'rate_limited',
  'budget_exceeded',
  'suspended',
  'cap_reached',
  'egress_refused',
  'access_denied',
] as const;

export type BlockedNoticeKind = (typeof BLOCKED_NOTICE_KINDS)[number];
export type BlockedNoticeStage = 'input' | 'output';

/** One refusal the person was shown. */
export interface BlockedNotice {
  readonly kind: BlockedNoticeKind;
  /** Only with `guardrail`: the request (`input`) or the answer (`output`). */
  readonly stage?: BlockedNoticeStage;
  /** The control's display name, only when the tenant allows it. Untrusted: plain text. */
  readonly policy?: string;
  /** The support reference: 32 lower-case hex characters. */
  readonly reference?: string;
  /** Only with `rate_limited`: seconds until the call may be tried again. */
  readonly retryAfter?: number;
  /** True when the tenant reports refusals. */
  readonly reported: boolean;
}

/** At most this many notices in `blocked_notices`. */
export const MAX_BLOCKED_NOTICES = 16;
/** The longest `policy` kept (the schema's `maxLength`). */
export const MAX_BLOCKED_NOTICE_POLICY_CHARS = 120;
/** The longest `retry_after` kept: the schema's int32. */
const MAX_RETRY_AFTER_SECONDS = 2 ** 31 - 1;

const KINDS: ReadonlySet<string> = new Set(BLOCKED_NOTICE_KINDS);
const STAGES: ReadonlySet<string> = new Set(['input', 'output']);
const REFERENCE = /^[0-9a-f]{32}$/;

function record(value: unknown): Record<string, unknown> | undefined {
  return typeof value === 'object' && value !== null && !Array.isArray(value) ? (value as Record<string, unknown>) : undefined;
}

function policyOf(value: unknown): string | undefined {
  if (typeof value !== 'string') return undefined;
  const trimmed = value.trim();
  if (trimmed === '' || [...trimmed].length > MAX_BLOCKED_NOTICE_POLICY_CHARS) return undefined;
  return trimmed;
}

function referenceOf(value: unknown): string | undefined {
  return typeof value === 'string' && REFERENCE.test(value) ? value : undefined;
}

function retryAfterOf(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isSafeInteger(value) && value > 0 && value <= MAX_RETRY_AFTER_SECONDS ? value : undefined;
}

/**
 * One notice, or `undefined` when the value is not one or its kind is
 * unknown. A field that does not fit (a reference that is not 32 lower-case
 * hex characters, a `retry_after` that is not a positive integer or is on a
 * kind other than `rate_limited`, a policy longer than 120 characters, a
 * stage on another kind) is dropped, never the notice.
 */
export function parseBlockedNotice(value: unknown): BlockedNotice | undefined {
  const raw = record(value);
  if (raw === undefined || typeof raw.kind !== 'string' || !KINDS.has(raw.kind)) return undefined;
  const kind = raw.kind as BlockedNoticeKind;
  const stage = kind === 'guardrail' && typeof raw.stage === 'string' && STAGES.has(raw.stage) ? (raw.stage as BlockedNoticeStage) : undefined;
  const policy = policyOf(raw.policy);
  const reference = referenceOf(raw.reference);
  const retryAfter = kind === 'rate_limited' ? retryAfterOf(raw.retry_after) : undefined;
  return {
    kind,
    ...(stage === undefined ? {} : { stage }),
    ...(policy === undefined ? {} : { policy }),
    ...(reference === undefined ? {} : { reference }),
    ...(retryAfter === undefined ? {} : { retryAfter }),
    reported: raw.reported === true,
  };
}

/** The notices of a run (`blocked_notices`); anything that is not one is dropped. */
export function parseBlockedNotices(value: unknown): readonly BlockedNotice[] {
  if (!Array.isArray(value)) return [];
  const out: BlockedNotice[] = [];
  for (const entry of value.slice(0, MAX_BLOCKED_NOTICES)) {
    const notice = parseBlockedNotice(entry);
    if (notice !== undefined) out.push(notice);
  }
  return out;
}

/**
 * The notice of a frame's `response_metadata`: a failure frame (`error`,
 * `llm_error`, `agent_exception`) or an `agent_tool_error` call entry.
 */
export function blockedNoticeOf(responseMetadata: unknown): BlockedNotice | undefined {
  return parseBlockedNotice(record(responseMetadata)?.blocked_notice);
}

/** The notices of a run's guardrail notices response (`RunGuardrailNotices`). */
export function blockedNoticesOf(response: unknown): readonly BlockedNotice[] {
  return parseBlockedNotices(record(response)?.blocked_notices);
}

/**
 * The gateway refusal codes a desktop local turn fails with (the Rust host
 * calls the gateway itself, ADR-0058 E6.5) and the notice kind each one is:
 * the `notice_kinds` table of `conformance/llm-caller/contract.json`, which
 * the host's `notice_kind` also follows (both tests read it).
 */
const GATEWAY_REFUSAL_KINDS: Readonly<Record<string, BlockedNoticeKind>> = {
  'model_gateway.guardrail_blocked': 'guardrail',
  'model_gateway.rate_limited': 'rate_limited',
  'model_gateway.member_budget_exhausted': 'budget_exceeded',
  'model_gateway.project_budget_exhausted': 'budget_exceeded',
  'model_gateway.budget_exhausted': 'budget_exceeded',
  'model_gateway.forbidden': 'access_denied',
};

/** What a local turn's failure carries (the desktop host's `error` event). */
export interface GatewayRefusal {
  readonly code: string;
  readonly stage?: unknown;
  readonly reference?: unknown;
  readonly retry_after?: unknown;
}

/**
 * The blocked notice of a gateway refusal code, or `undefined` for a code
 * that is no refusal of a control. The code decides the kind; the stage,
 * the reference and the wait are kept only when they fit (the same rules as
 * `parseBlockedNotice`), so a refusal from an older gateway is a notice
 * without them. A local turn has no control name: it comes only from the
 * notices route, and only when the tenant allows it.
 */
export function gatewayRefusalNotice(refusal: GatewayRefusal): BlockedNotice | undefined {
  const kind = Object.hasOwn(GATEWAY_REFUSAL_KINDS, refusal.code) ? GATEWAY_REFUSAL_KINDS[refusal.code] : undefined;
  if (kind === undefined) return undefined;
  return parseBlockedNotice({ kind, stage: refusal.stage, reference: refusal.reference, retry_after: refusal.retry_after, reported: false });
}

/** The placeholders a source string may hold. */
export type BlockedNoticePlaceholder = 'policy' | 'retry' | 'reference';

/**
 * One line of a notice: a stable message key (web and desktop translate it
 * with `t()`), its English source string (mobile shows it), and the values
 * of its placeholders (`<policy>`, `<retry>`, `<reference>`).
 */
export interface BlockedNoticeMessage {
  readonly key: string;
  readonly source: string;
  readonly values: Readonly<Partial<Record<BlockedNoticePlaceholder, string>>>;
}

/** The headline of each kind (and guardrail stage), keyed `blockedNotice.<kind>[.<stage>]`. */
export const BLOCKED_NOTICE_HEADLINES: Readonly<Record<string, string>> = {
  'blockedNotice.guardrail': 'This was blocked by a content guardrail.',
  'blockedNotice.guardrail.input': 'Your message was blocked by a content guardrail.',
  'blockedNotice.guardrail.output': 'The answer was blocked by a content guardrail.',
  'blockedNotice.tool_denied': 'A tool call was refused by policy.',
  'blockedNotice.approval_rejected': 'A tool call was not approved.',
  'blockedNotice.rate_limited': 'Too many requests right now.',
  'blockedNotice.budget_exceeded': 'The usage budget for this work is used up.',
  'blockedNotice.suspended': 'This agent is suspended.',
  'blockedNotice.cap_reached': 'The run stopped at its limit.',
  'blockedNotice.egress_refused': 'A connection to an outside address was refused.',
  'blockedNotice.access_denied': 'You do not have access to this.',
};

/** The optional lines, in the order they follow the headline. */
export const BLOCKED_NOTICE_LINES = {
  policy: { key: 'blockedNotice.policy', source: 'Control: <policy>' },
  retry: { key: 'blockedNotice.retry', source: 'Try again in <retry> seconds.' },
  retryOne: { key: 'blockedNotice.retryOne', source: 'Try again in 1 second.' },
  reported: { key: 'blockedNotice.reported', source: 'Refusals are reported to your administrators.' },
  reference: { key: 'blockedNotice.reference', source: 'Reference for your administrator: <reference>' },
} as const;

/** The key of a notice's headline: `blockedNotice.<kind>`, with `.<stage>` for a guardrail that has one. */
export function blockedNoticeKey(notice: BlockedNotice): string {
  return notice.kind === 'guardrail' && notice.stage !== undefined ? `blockedNotice.guardrail.${notice.stage}` : `blockedNotice.${notice.kind}`;
}

/**
 * The lines of a notice, in order: the headline, then the control's name,
 * the wait, whether it is reported and the reference, each only when the
 * notice has it.
 */
export function blockedNoticeText(notice: BlockedNotice): readonly BlockedNoticeMessage[] {
  const key = blockedNoticeKey(notice);
  const lines: BlockedNoticeMessage[] = [{ key, source: BLOCKED_NOTICE_HEADLINES[key] ?? '', values: {} }];
  if (notice.policy !== undefined) lines.push({ ...BLOCKED_NOTICE_LINES.policy, values: { policy: notice.policy } });
  if (notice.retryAfter === 1) lines.push({ ...BLOCKED_NOTICE_LINES.retryOne, values: {} });
  else if (notice.retryAfter !== undefined) lines.push({ ...BLOCKED_NOTICE_LINES.retry, values: { retry: String(notice.retryAfter) } });
  if (notice.reported) lines.push({ ...BLOCKED_NOTICE_LINES.reported, values: {} });
  if (notice.reference !== undefined) lines.push({ ...BLOCKED_NOTICE_LINES.reference, values: { reference: notice.reference } });
  return lines;
}

/**
 * A line's text with its placeholders filled: the source string, or the
 * translation a client passes. A placeholder without a value is left empty.
 */
export function fillBlockedNoticeMessage(message: BlockedNoticeMessage, template: string = message.source): string {
  return template.replace(/<(policy|retry|reference)>/g, (_, name: BlockedNoticePlaceholder) => message.values[name] ?? '');
}
