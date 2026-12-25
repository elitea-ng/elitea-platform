/**
 * Turn-taking on the client (ADR-0050 decisions 7c to 7f). Main decides who
 * answers; a client only says who a message is addressed to, shows the
 * conversation's floor, and folds agent-to-agent talk into one chip. These
 * are the rules every client shares, so web, desktop and mobile agree.
 */

import { idOrNone, sameId, type ParticipantId } from '../ids';
import { MESSAGE_CLASS, type MessageClass } from './messageClass';

/** The conversation meta `floor` policies (Main's `turntaking.Policy`). */
export const FLOOR_POLICY = {
  /** The addressed agents answer, in order; else the sticky target. */
  Addressed: 'addressed',
  /** The lead agent answers a message that addresses no one. */
  Lead: 'lead',
} as const;

export type FloorPolicy = (typeof FLOOR_POLICY)[keyof typeof FLOOR_POLICY];

/** A conversation's floor, read from `meta.floor`. */
export interface Floor {
  readonly policy: FloorPolicy;
  /** The lead's participant id; `undefined` when there is none. */
  readonly leadParticipantId: ParticipantId | undefined;
}

export const DEFAULT_FLOOR: Floor = { policy: FLOOR_POLICY.Addressed, leadParticipantId: undefined };

/** The most agents one message may address (Main's `turntaking.MaxAddressed`). */
export const MAX_ADDRESSED = 16;

/**
 * The floor of a conversation meta. An absent or malformed floor reads as the
 * default, as Main reads it for routing.
 */
export function floorOf(meta: unknown): Floor {
  if (meta === null || typeof meta !== 'object') return DEFAULT_FLOOR;
  const raw = (meta as { floor?: unknown }).floor;
  if (raw === null || typeof raw !== 'object') return DEFAULT_FLOOR;
  const { policy, lead_participant_id: lead } = raw as { policy?: unknown; lead_participant_id?: unknown };
  if (policy !== FLOOR_POLICY.Lead) return DEFAULT_FLOOR;
  const leadParticipantId = idOrNone(lead);
  return leadParticipantId !== undefined ? { policy: FLOOR_POLICY.Lead, leadParticipantId } : DEFAULT_FLOOR;
}

/**
 * The conversation meta with its floor set. Updating a conversation replaces
 * its whole meta, so every other key is kept. `leadParticipantId` `undefined` clears the
 * lead (the default floor, written as no `floor` key at all).
 */
export function metaWithLead(meta: unknown, leadParticipantId: ParticipantId | undefined): Record<string, unknown> {
  const base: Record<string, unknown> = meta !== null && typeof meta === 'object' ? { ...(meta as Record<string, unknown>) } : {};
  const lead = idOrNone(leadParticipantId);
  if (lead === undefined) {
    delete base.floor;
    return base;
  }
  base.floor = { policy: FLOOR_POLICY.Lead, lead_participant_id: lead };
  return base;
}

/** An agent of the conversation a message can address. */
export interface AddressableAgent {
  readonly participantId: ParticipantId;
  /** The name the composer shows and a mention spells. */
  readonly name: string;
}

/**
 * The `addressed_to` of a message: the agents its text mentions (`@Name` or
 * `#Name`, a whole name), in the order the text first names them,
 * deduplicated and capped. It is read from the text alone, so a message that
 * waits in a queue keeps its own addressing, and a mention deleted again
 * addresses no one. An empty list addresses no one, and the request then
 * omits the field. Of two agents whose names overlap, the longer name wins
 * where both match.
 */
export function addressedTo(text: string, agents: readonly AddressableAgent[]): ParticipantId[] {
  const found: { at: number; id: ParticipantId }[] = [];
  const longestFirst = [...agents].sort((a, b) => b.name.length - a.name.length);
  const taken: [number, number][] = [];
  for (const agent of longestFirst) {
    const id = agent.participantId;
    if (id === '' || agent.name === '' || found.some((entry) => sameId(entry.id, id))) continue;
    const at = firstMention(text, agent.name, taken);
    if (at < 0) continue;
    taken.push([at, at + 1 + agent.name.length]);
    found.push({ at, id });
  }
  return found
    .sort((a, b) => a.at - b.at)
    .map((entry) => entry.id)
    .slice(0, MAX_ADDRESSED);
}

/**
 * Whether a message is for people alone, as Main decides it (`agentexecution.PeopleOnly`): it mentions at least one
 * person (an `@user`, or `@everyone`) and addresses no agent. Such a message is stored and notifies the people it
 * names; it starts no turn, so a client opens no stream and shows no pending answer. A client uses this only to know
 * what to render: Main decides from the same fields, whatever a client believes. Note that the picked or last-addressed
 * agent is NOT an address: a client that means an agent for a message with mentions sends it in `addressed_to`.
 */
export function isPeopleOnly(message: { readonly mentionedUserIds?: readonly unknown[] | undefined; readonly mentionsEveryone?: boolean | undefined; readonly addressedTo?: readonly unknown[] | undefined }): boolean {
  const people = (message.mentionedUserIds?.length ?? 0) > 0 || message.mentionsEveryone === true;
  return people && (message.addressedTo?.length ?? 0) === 0;
}

/**
 * Who answers a message first, as Main routes it (`turntaking.Route`): the first agent it addresses, else the lead
 * under policy `lead`, else `fallback` (the sticky or composer's target, if any). Only the conversation's `agents`
 * count: a lead no longer among them is no lead. The one copy of the rule the clients share (#1932). `undefined` when nobody
 * answers yet (the person has to pick).
 */
export function firstAnswerer(
  addressed: readonly ParticipantId[],
  floor: Floor,
  agents: readonly AddressableAgent[],
  fallback?: ParticipantId,
): ParticipantId | undefined {
  const known = (id: ParticipantId | undefined): boolean => agents.some((agent) => sameId(agent.participantId, id));
  const first = addressed[0];
  if (known(first)) return first;
  if (floor.policy === FLOOR_POLICY.Lead && known(floor.leadParticipantId)) return floor.leadParticipantId;
  return known(fallback) ? fallback : undefined;
}

/** Where the text first mentions `name` outside the `taken` spans; -1 when it does not. */
function firstMention(text: string, name: string, taken: readonly [number, number][]): number {
  let first = -1;
  for (const sigil of ['@', '#']) {
    for (let at = text.indexOf(sigil + name); at >= 0; at = text.indexOf(sigil + name, at + 1)) {
      const before = at === 0 ? '' : (text[at - 1] ?? '');
      const after = text[at + 1 + name.length] ?? '';
      const whole = (before === '' || !isWordChar(before)) && (after === '' || !isWordChar(after));
      const inside = taken.some(([from, to]) => at >= from && at < to);
      if (whole && !inside) {
        if (first < 0 || at < first) first = at;
        break;
      }
    }
  }
  return first;
}

function isWordChar(char: string): boolean {
  return /[\p{L}\p{N}_]/u.test(char);
}

/** A transcript row as far as side-talk folding needs it. */
export interface FoldableRow {
  readonly messageClass: MessageClass;
}

/** One entry of a folded transcript: a row as is, or a run of side talk. */
export type FoldedEntry<Row extends FoldableRow> =
  | { readonly kind: 'row'; readonly row: Row }
  | { readonly kind: 'side_talk'; readonly key: string; readonly rows: readonly Row[] };

/**
 * The transcript with each run of consecutive agent-to-agent rows folded into
 * one "side conversation (n)" entry (decision 7e). Rows keep their order; the
 * key of a run is the key of its first row, so it is stable while the run
 * grows.
 */
export function foldSideTalk<Row extends FoldableRow>(rows: readonly Row[], keyOf: (row: Row) => string): FoldedEntry<Row>[] {
  const out: FoldedEntry<Row>[] = [];
  let run: Row[] = [];
  const flush = () => {
    if (run.length > 0) out.push({ kind: 'side_talk', key: `side:${keyOf(run[0] as Row)}`, rows: run });
    run = [];
  };
  for (const row of rows) {
    if (row.messageClass === MESSAGE_CLASS.AgentToAgent) {
      run.push(row);
      continue;
    }
    flush();
    out.push({ kind: 'row', row });
  }
  flush();
  return out;
}

/**
 * The compact "A → B" label of a side-talk row: the author's name and the
 * names of the agents it is addressed to.
 */
export function sideTalkLabel(author: string, addressees: readonly string[]): string {
  const to = addressees.filter((name) => name !== '');
  return to.length === 0 ? author : `${author} → ${to.join(', ')}`;
}
