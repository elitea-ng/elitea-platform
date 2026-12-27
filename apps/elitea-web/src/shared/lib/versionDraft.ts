/**
 * The body of a new DRAFT version of an agent: a stored version, field for
 * field, with other instructions. Pure, so the carry-over rule is tested without
 * a server. Used by every screen that proposes an instruction fix and lets a
 * person save it (Enhance with AI on an evaluation run, Analyze with AI on real
 * traffic).
 */
import type { ApplicationVersionDetail, VersionWriteRequest } from '@/shared/api/generated/model';

/** Keys the server owns on a stored version: never sent back on a create. */
const SERVER_OWNED_KEYS = [
  'id',
  'application_id',
  'name',
  'status',
  'created_at',
  'author_id',
  'author',
  // Toolkit and tool bindings are copied by the server (`copy_tools_from_version_id`), not re-sent.
  'tools',
  'is_forked',
] as const;

/**
 * The pinned version, field for field, with the patched instructions: every
 * stored field the write contract accepts is carried (model settings, welcome
 * message, conversation starters, variables, tags, meta, pipeline settings,
 * soul, avatar pack and anything added later), and ONLY the instructions
 * differ. Skills and tool bindings come across by the server's copy-source
 * options. The result is a DRAFT: nothing here publishes it. Publishing stays
 * on the agent's release path, where a medium-risk-or-above agent needs a
 * change request and its release gate.
 */
export function draftVersionBody(base: ApplicationVersionDetail, instructions: string): Omit<VersionWriteRequest, 'name'> {
  const copy: Record<string, unknown> = { ...base };
  for (const key of SERVER_OWNED_KEYS) delete copy[key];
  for (const [key, value] of Object.entries(copy)) {
    // An absent or null field is "nothing stored": leave it off, so the new version stores the default.
    if (value === null || value === undefined) delete copy[key];
  }
  return { ...copy, instructions };
}
