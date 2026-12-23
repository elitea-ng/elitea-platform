/**
 * The id of a project, chat, agent, agent version, toolkit, skill or skill version. It is an
 * opaque value: compare it with `===`, put it in a path or a key, store it. Never count with it
 * or sort by it. Today the server sends a number; the switch release (ADR-0068) sends a GUID
 * string, so a client must accept both.
 */
export type ObjectId = string | number;
