import { z } from 'zod';

import { isObjectId, parseObjectId, wireId, type ObjectId } from '@elitea/client-core/ids';

// The id helpers are shared with the other clients (libs/ts/client-core/src/ids). Only the saved-state
// schema stays here, because it needs zod.
export { isObjectId, parseObjectId, wireId, type ObjectId };

/** A GUID in its written form. */
const GUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/** Schema for an id read from the wire or from saved state: the old number or a GUID string. */
export const objectIdSchema = z.union([z.number().int().positive(), z.string().regex(GUID).transform((text) => text.toLowerCase())]);

/**
 * Schema for the project of a row that the platform itself can own, such as a notification or a
 * security signal: 0 today, null once ids are GUIDs. Both read as 0, which no project has.
 */
export const projectOrPlatformIdSchema = z.union([z.literal(0), z.null().transform(() => 0 as const), objectIdSchema]);
