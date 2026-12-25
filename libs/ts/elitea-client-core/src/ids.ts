/**
 * The id of a project, chat, agent, agent version, toolkit, skill or skill version: a GUID in
 * its written form (ADR-0068). It is an opaque value: compare it with `===`, put it in a path or
 * a key, store it. Never count with it or sort by it. The platform no longer accepts the old
 * numbers, so nothing here turns a number into an id.
 */
export type ObjectId = string;

/** The id of "no project" in a path where the platform wants a segment but no project is meant. */
export const NIL_OBJECT_ID = "00000000-0000-0000-0000-000000000000";

/** A GUID in its written form. */
const GUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/** Whether a value is an id: a GUID string. */
export function isObjectId(value: unknown): value is ObjectId {
  return typeof value === "string" && GUID.test(value);
}

/** Reads an id from a GUID string (any case); null for anything else, an old number included. */
export function parseObjectId(value: unknown): ObjectId | null {
  return isObjectId(value) ? value.toLowerCase() : null;
}

/**
 * Whether a value is what an older version used as an id: a positive whole number, or text that
 * spells one. It is for a message that tells the person to choose again, never for sending.
 */
export function isOldNumberId(value: unknown): boolean {
  if (typeof value === "number") return Number.isSafeInteger(value) && value > 0;
  return typeof value === "string" && /^[1-9]\d{0,15}$/.test(value.trim());
}
