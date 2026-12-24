// Ids of projects, chats, agents, versions, toolkits, skills and teams.
//
// A client never looks inside one of these ids. It does not parse it, count with
// it, compare it with zero or sort by it. Today the server sends numbers; later
// it sends text. One type per object accepts both, so the same code works before
// and after the switch. Where two ids are compared, use `sameId`; it gives the
// same answer for 7 and "7". Message item ids and the index of a memory seed are
// plain counters, not ids of these objects, so they may still be sorted.

export type ProjectId = string | number;
export type ChatId = string | number;
export type AgentId = string | number;
export type VersionId = string | number;
export type ToolkitId = string | number;
export type SkillId = string | number;
export type TeamId = string | number;
/** An agent, a skill or a team: the object a folder item or a pin points to. */
export type EntityId = AgentId | SkillId | TeamId;

/**
 * The id of any of the objects above: an opaque value. Compare it with `sameId`, put it in a path
 * or a key, store it. Never count with it or sort by it. Mobile, Pi and the CLI use this name for
 * a place that holds an id of any of those objects.
 */
export type ObjectId = string | number;
type AnyId = ObjectId;

/** A GUID in its written form. */
const GUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
/** A number as text, the old form, as a link or a stored value spells it. */
const NUMBER_TEXT = /^[1-9]\d{0,15}$/;

/** Whether a value has the shape of an id: a positive whole number (the old form) or a GUID. */
export function isObjectId(value: unknown): value is ObjectId {
  return (typeof value === 'number' && Number.isSafeInteger(value) && value > 0) || (typeof value === 'string' && GUID.test(value));
}

/**
 * Reads an id from a number, from text that spells a number, or from a GUID (kept in lower case).
 * Text that spells a number becomes that number, so an id has one form while the server still
 * sends numbers. Returns null for anything else. Use it for a link, a route or a saved file.
 */
export function parseObjectId(value: unknown): ObjectId | null {
  if (typeof value === 'number') return isObjectId(value) ? value : null;
  if (typeof value !== 'string') return null;
  if (NUMBER_TEXT.test(value)) return Number.isSafeInteger(Number(value)) ? Number(value) : null;
  return GUID.test(value) ? value.toLowerCase() : null;
}

/**
 * idOrNone reads an id from a payload that nobody typed: a number above zero, or text that is not
 * empty, comes back as it is; everything else (missing, 0, NaN, a fraction, a negative number,
 * empty text, an object) gives `undefined`. It does not look inside the text, so it accepts a
 * GUID and today's number alike. It replaces every check of the kind "is a positive integer".
 *
 * One rule per source: a value that the server wrote into a payload is read with `idOrNone`; text
 * from a link, a route, a saved file or a form that a person can edit is read with `parseObjectId`,
 * which refuses text that is neither a number nor a GUID.
 */
export function idOrNone(value: unknown): ObjectId | undefined {
  if (typeof value === 'number') return Number.isSafeInteger(value) && value > 0 ? value : undefined;
  return typeof value === 'string' && value !== '' ? value : undefined;
}

/**
 * hasId is true for an id that is set. Missing, empty text, 0 (which older code
 * used for "none"), NaN and a negative number are not set; any other text is.
 */
export function hasId(id: AnyId | null | undefined): id is AnyId {
  if (typeof id === 'number') return Number.isFinite(id) && id > 0;
  return typeof id === 'string' && id !== '';
}

/**
 * sameId compares two ids by their text form, so 7 and "7" are the same. A
 * missing id or empty text is the same as nothing. It does not read the value,
 * so the local negative ids of unsaved versions compare as before.
 */
export function sameId(a: AnyId | null | undefined, b: AnyId | null | undefined): boolean {
  if (a === null || a === undefined || a === '' || b === null || b === undefined || b === '') return false;
  return String(a) === String(b);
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
