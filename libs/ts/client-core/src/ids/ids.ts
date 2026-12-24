// Ids of projects, chats, agents, versions, toolkits, skills and teams, and of the objects of epic
// #4672: users, roles, messages, participants, configurations, releases, listings, buckets,
// notifications and folders.
//
// Each of these is a GUID in its written form (contract 2.0). A client never looks inside one: it
// does not parse it, count with it or sort by it. Where two ids are compared, use `sameId`. The
// names of the second set exist before the server sends those ids as GUIDs; a number that is a
// sequence or a count has no type here. Any other object (an evaluation run, a tag, a rule) uses
// `ObjectId`.

export type ProjectId = string;
export type ChatId = string;
export type AgentId = string;
export type VersionId = string;
export type ToolkitId = string;
export type SkillId = string;
export type TeamId = string;
export type UserId = string;
export type RoleId = string;
export type MessageId = string;
export type ParticipantId = string;
export type ConfigurationId = string;
export type ReleaseId = string;
export type ListingId = string;
export type BucketId = string;
export type NotificationId = string;
export type FolderId = string;
/** An agent, a skill or a team: the object a folder item or a pin points to. */
export type EntityId = AgentId | SkillId | TeamId;

/**
 * The id of any of the objects above: an opaque GUID. Compare it with `sameId`, put it in a path
 * or a key, store it. Never count with it or sort by it. Mobile, Pi and the CLI use this name for
 * a place that holds an id of any of those objects.
 */
export type ObjectId = string;

/** A GUID in its written form. */
const GUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/** Whether a value has the shape of an id: a GUID in its written form. */
export function isObjectId(value: unknown): value is ObjectId {
  return typeof value === 'string' && GUID.test(value);
}

/**
 * Reads an id from text that a person or a device can hold: a link, a route, a saved file. A GUID
 * comes back in lower case; anything else (an old number, empty text, another type) gives null, so
 * a value saved before contract 2.0 is dropped and never sent. Use it for every text that did not
 * come from the server in this session.
 */
export function parseObjectId(value: unknown): ObjectId | null {
  return isObjectId(value) ? value.toLowerCase() : null;
}

/**
 * idOrNone reads an id from a payload that nobody typed: text that is not empty comes back as it
 * is; everything else (missing, null, a number, empty text, an object) gives `undefined`. It does
 * not look inside the text. Text from a link, a route, a saved file or a form that a person can
 * edit is read with `parseObjectId`, which refuses text that is not a GUID.
 */
export function idOrNone(value: unknown): ObjectId | undefined {
  return typeof value === 'string' && value !== '' ? value : undefined;
}

/** hasId is true for an id that is set: any text that is not empty. */
export function hasId(id: string | null | undefined): id is string {
  return typeof id === 'string' && id !== '';
}

/** sameId compares two ids. A missing id or empty text is the same as nothing, and never equal. */
export function sameId(a: string | null | undefined, b: string | null | undefined): boolean {
  if (a === null || a === undefined || a === '' || b === null || b === undefined || b === '') return false;
  return a.toLowerCase() === b.toLowerCase();
}
