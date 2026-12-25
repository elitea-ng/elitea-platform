import { z } from 'zod';

/**
 * The id of a project, chat, agent, agent version, toolkit, skill, skill version or team: a GUID in
 * lower case (ADR-0068). It is an opaque value: compare it with `===`, put it in a path or a key,
 * store it. Never count with it, sort by it or turn it into a number. Ids of users, messages,
 * message items, notifications and participants are not these ids and stay numbers.
 */
export type ObjectId = string;

/** A GUID in its written form, as a pattern body, to build the patterns of a path from. */
export const OBJECT_ID_PATTERN = '[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}';
const GUID = new RegExp(`^${OBJECT_ID_PATTERN}$`);

/** Whether a value is an id: a GUID string. A number, number text and anything else are not. */
export function isObjectId(value: unknown): value is ObjectId {
  return typeof value === 'string' && GUID.test(value);
}

/**
 * Reads an id from a link, a route, a saved file or an untyped payload: a GUID comes back in lower
 * case, anything else (a number, number text, an empty value) gives null.
 */
export function parseObjectId(value: unknown): ObjectId | null {
  return isObjectId(value) ? value.toLowerCase() : null;
}

/** Schema for an id read from the wire or from saved state: a GUID string, kept in lower case. */
export const objectIdSchema = z.string().regex(GUID).transform((text) => text.toLowerCase());

/**
 * Schema for the project of a row that the platform itself can own, such as a notification or a
 * security signal: null for the platform, a GUID for a project.
 */
export const projectOrPlatformIdSchema = z.union([z.null(), objectIdSchema]);

/**
 * The id a query function needs. A query runs only when its id is known (`enabled`), so a missing id
 * here is a bug in the caller, not a state to hide: it fails loudly instead of sending a made-up id.
 */
export function requireId(id: ObjectId | null | undefined): ObjectId {
  if (id === null || id === undefined) throw new Error('an id is required');
  return id;
}
