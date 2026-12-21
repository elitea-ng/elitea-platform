/**
 * lib/externalWait.ts — the "wait for CI" card's data rules (ADR-0045
 * Amendment 1, story C3, issue 4122), pure.
 *
 * A run that called `wait_for_ci` parks on a ledger card of kind
 * `external_condition`. The card itself says only "waiting"; what the person
 * sees (the pull request, the checks counted at the last poll, when it was
 * last looked at) comes from the response's wait list and from the
 * `agent_external_wait_updated` project event, and is folded into the same
 * shape here. Nothing on the card can be answered through the decision
 * route, so a card of this kind (or of a kind this build does not know) never
 * shows the generic answer buttons.
 */
import { z } from 'zod';

/** The ledger kinds that have a card of their own with answer buttons. Every other kind is a plain waiting card. */
const ANSWERABLE_LEDGER_KINDS: ReadonlySet<string> = new Set(['tool_guard', 'hitl_node', 'ask_user', 'delegated_auth']);

/** A ledger card of a kind that cannot be answered by a person here: `external_condition`, or one this build does not know. */
export function isWaitingLedgerKind(kind: string | undefined): boolean {
  return kind !== undefined && kind !== '' && !ANSWERABLE_LEDGER_KINDS.has(kind);
}

export const EXTERNAL_WAIT_UUID = /^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$/u;

const count = z.number().int().nonnegative();
const timestamp = z.string().min(1).max(64);

/** `checks` of a wait: the CI check runs of its commit, counted by the last poll. */
const ExternalWaitChecksSchema = z.object({ total: count, running: count, passed: count, failed: count });

/** One open wait (`state: waiting`). `checks` is null before the first poll. */
const ExternalWaitSchema = z.object({
  wait_id: z.string().regex(EXTERNAL_WAIT_UUID),
  state: z.literal('waiting'),
  repository: z.string().max(256),
  pr_number: z.number().int().positive().nullable(),
  ref: z.string().max(256).nullable(),
  sha: z.string().regex(/^[0-9a-f]{40}$/u).nullable(),
  last_checked_at: timestamp.nullable(),
  wait_until: timestamp,
  checks: ExternalWaitChecksSchema.nullable(),
  can_continue: z.boolean(),
  can_check: z.boolean(),
  agent_path: z.array(z.string().max(2048)).max(6),
  // Optional: how a card finds its wait when several are open. Absent, the card is matched by agent path and order.
  interrupt_key: z.string().regex(/^[0-9a-f]{64}$/u).optional(),
  tool_call_id: z.string().max(512).optional(),
});
export type ExternalWait = z.infer<typeof ExternalWaitSchema>;

export const ExternalWaitListSchema = z.object({ waits: z.array(ExternalWaitSchema).max(64) });

export const ExternalWaitCheckAnswerSchema = z.object({
  wait_id: z.string().regex(EXTERNAL_WAIT_UUID),
  state: z.enum(['waiting', 'decided']),
  last_checked_at: timestamp.nullable(),
  checks: ExternalWaitChecksSchema.nullable(),
});
export type ExternalWaitCheckAnswer = z.infer<typeof ExternalWaitCheckAnswerSchema>;

export const ExternalWaitContinueAnswerSchema = z.object({
  wait_id: z.string().regex(EXTERNAL_WAIT_UUID),
  state: z.literal('decided'),
  replay: z.boolean(),
});

/** `agent_external_wait_updated`: at most once per poll, relayed to the conversation's readers. */
const ExternalWaitEventSchema = z.object({
  conversation_id: z.union([z.string(), z.number()]).transform(String),
  root_response_id: z.union([z.string(), z.number()]).transform(String),
  wait_id: z.string().regex(EXTERNAL_WAIT_UUID),
  last_checked_at: timestamp.nullable(),
  checks: ExternalWaitChecksSchema,
});
export type ExternalWaitEvent = z.infer<typeof ExternalWaitEventSchema>;

/** The event of a frame's `data` text, or `undefined` when it does not parse: a stream is no place to throw from. */
export function readExternalWaitEvent(data: unknown): ExternalWaitEvent | undefined {
  try {
    const parsed = ExternalWaitEventSchema.safeParse(JSON.parse(String(data)));
    return parsed.success ? parsed.data : undefined;
  } catch {
    return undefined;
  }
}

/** Fold one poll's counts into the open waits; the same array when no wait matches or nothing changed. */
export function applyExternalWaitEvent(waits: readonly ExternalWait[], event: Pick<ExternalWaitEvent, 'wait_id' | 'last_checked_at'> & { readonly checks: ExternalWaitEvent['checks'] | null }): readonly ExternalWait[] {
  const index = waits.findIndex((wait) => wait.wait_id.toLowerCase() === event.wait_id.toLowerCase());
  const current = waits[index];
  if (!current) return waits;
  const same = current.last_checked_at === event.last_checked_at && JSON.stringify(current.checks) === JSON.stringify(event.checks);
  if (same) return waits;
  const next = [...waits];
  next[index] = { ...current, last_checked_at: event.last_checked_at, checks: event.checks };
  return next;
}

/** What matching needs of a card. */
export interface WaitCardRef {
  readonly interrupt_key?: string | undefined;
  readonly tool_call_id?: string | undefined;
  readonly parent_agent_path?: readonly { readonly name: string }[] | undefined;
}

const pathKey = (names: readonly string[]): string => names.join('\u0000');
const cardPathKey = (card: WaitCardRef): string => pathKey((card.parent_agent_path ?? []).map((tier) => tier.name));

/**
 * Pair each waiting card with its wait. A wait that names its card (`interrupt_key`, `tool_call_id`) is taken by
 * that; the rest are paired by agent path and order; a lone card and a lone wait left over are the same wait.
 * Keyed by `interrupt_key`; a card with no wait is simply absent (the card shows "waiting" with no counts).
 */
export function matchWaitsToCards(waits: readonly ExternalWait[], cards: readonly (WaitCardRef & { readonly interrupt_key: string })[]): ReadonlyMap<string, ExternalWait> {
  const matched = new Map<string, ExternalWait>();
  const taken = new Set<string>();
  const take = (card: { readonly interrupt_key: string }, wait: ExternalWait | undefined): void => {
    if (!wait || taken.has(wait.wait_id)) return;
    taken.add(wait.wait_id);
    matched.set(card.interrupt_key, wait);
  };
  for (const card of cards) {
    take(card, waits.find((wait) => wait.interrupt_key === card.interrupt_key || (Boolean(card.tool_call_id) && wait.tool_call_id === card.tool_call_id)));
  }
  for (const card of cards.filter((candidate) => !matched.has(candidate.interrupt_key))) {
    take(card, waits.find((wait) => !taken.has(wait.wait_id) && pathKey(wait.agent_path) === cardPathKey(card)));
  }
  const cardsLeft = cards.filter((card) => !matched.has(card.interrupt_key));
  const waitsLeft = waits.filter((wait) => !taken.has(wait.wait_id));
  if (cardsLeft.length === 1 && waitsLeft.length === 1) take(cardsLeft[0] as { readonly interrupt_key: string }, waitsLeft[0]);
  return matched;
}

/** What the card shows of its wait besides the wait itself. */
export interface ExternalWaitCardState {
  readonly wait: ExternalWait | undefined;
  readonly busy: 'check' | 'continue' | undefined;
  /** `Date.now()` of the moment Check now is allowed again, after a 429. */
  readonly retryAt: number | undefined;
  readonly notice: 'forbidden' | 'not_found' | 'unavailable' | 'invalid' | undefined;
  /** Continue now was accepted: the run resumes, the card leaves with the resolved frame. */
  readonly continued: boolean;
}


/** A waiting card with no wait behind it: an unknown kind, or a wait not read yet. */
export const NO_WAIT_STATE: ExternalWaitCardState = { wait: undefined, busy: undefined, retryAt: undefined, notice: undefined, continued: false };
