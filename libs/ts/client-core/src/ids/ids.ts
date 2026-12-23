// Ids of projects, chats, agents, versions, toolkits, skills and teams.
//
// A client never looks inside one of these ids. It does not parse it, count with
// it, compare it with zero or sort by it. Today the server sends numbers; later
// it sends text. One type per object accepts both, so the same code works before
// and after the switch. Where two ids are compared or used as a key, use
// `sameId`, `idKey` and `compareIds`; they give the same answer for 7 and "7".

export type ProjectId = string | number;
export type ChatId = string | number;
export type AgentId = string | number;
export type VersionId = string | number;
export type ToolkitId = string | number;
export type SkillId = string | number;
export type TeamId = string | number;
/** An agent, a skill or a team: the object a folder item or a pin points to. */
export type EntityId = AgentId | SkillId | TeamId;

type AnyId = string | number;

/** idKey is the text form of an id: for map keys, query keys and routes. */
export function idKey(id: AnyId): string {
  return String(id);
}

/**
 * hasId is true for an id that is set. Missing, empty text and the number 0,
 * which older code used for "none", are not set. It reads nothing else.
 */
export function hasId(id: AnyId | null | undefined): id is AnyId {
  return id !== null && id !== undefined && id !== '' && id !== 0;
}

/** sameId compares two ids by their text form, so 7 and "7" are the same. */
export function sameId(a: AnyId | null | undefined, b: AnyId | null | undefined): boolean {
  return hasId(a) && hasId(b) && String(a) === String(b);
}

/** compareIds orders two ids as text. Use it only to break a tie after a date. */
export function compareIds(a: AnyId, b: AnyId): number {
  const left = String(a);
  const right = String(b);
  if (left === right) return 0;
  return left < right ? -1 : 1;
}

/**
 * wireId hands an id to a generated API function that still says `number`.
 *
 * The generated models stay as they are until the switch, and the server still
 * takes and sends numbers. A route or storage key holds an id as text, so a
 * text of digits becomes the number the server expects; every other value
 * passes unchanged. It is the one place that knows today's wire format: when
 * the models are generated with text ids, delete this function and the
 * compiler lists every use.
 */
export function wireId(id: AnyId): number;
export function wireId(id: AnyId | null): number | null;
export function wireId(id: AnyId | undefined): number | undefined;
export function wireId(id: AnyId | null | undefined): number | null | undefined;
export function wireId(id: AnyId | null | undefined): number | null | undefined {
  if (typeof id === 'string' && /^[0-9]+$/.test(id)) return Number(id);
  return id as number | null | undefined;
}

/**
 * wireIdOrNone is wireId for a place that must first know whether the id has
 * the form the server takes today: a whole number above zero, or its text. A
 * chat that is known only by its text key, or an id that is not set, gives
 * `undefined`. Delete it together with wireId.
 */
export function wireIdOrNone(id: unknown): number | undefined {
  if (typeof id === 'string') return /^[1-9][0-9]*$/.test(id) && Number.isSafeInteger(Number(id)) ? Number(id) : undefined;
  return typeof id === 'number' && Number.isSafeInteger(id) && id > 0 ? id : undefined;
}
