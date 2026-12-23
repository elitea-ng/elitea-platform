import { z } from 'zod';

/**
 * The id of a project, chat, agent, agent version, toolkit, skill or skill version. It is an
 * opaque value: compare it with `===`, put it in a path or a key, store it. Never count with it
 * or sort by it. Today the server sends a number; the switch release (ADR-0068) sends a GUID
 * string, and the app must work with both, also for state saved by an older version.
 */
export type ObjectId = string | number;

/** A GUID in its written form. */
const GUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
/** A number as text, the old form, as a link or a stored value spells it. */
const NUMBER_TEXT = /^[1-9]\d{0,15}$/;

/** Whether a value can be an id: a positive whole number (the old form) or a GUID string. It checks the shape only. */
export function isObjectId(value: unknown): value is ObjectId {
  return (typeof value === 'number' && Number.isSafeInteger(value) && value > 0) || (typeof value === 'string' && GUID.test(value));
}

/** Schema for an id read from the wire or from saved state: the old number or a GUID string. */
export const objectIdSchema = z.union([z.number().int().positive(), z.string().regex(GUID).transform((text) => text.toLowerCase())]);

/**
 * Reads an id from a value that came as a number, as text (a link, a stored string) or as a GUID.
 * Text that spells a number becomes that number, so an id has one form while the server still
 * sends numbers. Returns null for anything else.
 */
export function parseObjectId(value: unknown): ObjectId | null {
  if (typeof value === 'number') return isObjectId(value) ? value : null;
  if (typeof value !== 'string') return null;
  if (NUMBER_TEXT.test(value)) return Number.isSafeInteger(Number(value)) ? Number(value) : null;
  return GUID.test(value) ? value.toLowerCase() : null;
}

/**
 * Hands an id to the generated client, whose types still say `number`. The value is passed on
 * unchanged, so a GUID string goes through as it is. Remove it when the contract is regenerated.
 */
export function wireId(id: ObjectId): number {
  return id as number;
}
