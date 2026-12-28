import type { Tag } from './types';
import { shortId } from '@/shared/ui/IdText';

/**
 * A tag that has no row yet: a person typed its name, or a control adds it. The server matches tags by
 * name when it stores them, so only the id of a stored tag (a GUID) is sent; `new:<name>` is a key for
 * the lists of this client and never looks like a server id.
 */
export function newTag(name: string): Tag {
  return { id: `new:${name}`, name, data: null };
}

/**
 * Alphabetical name sort, case-insensitive.
 * apps/elitea-ui/src/hooks/useSearch.jsx:45;
 * apps/elitea-ui/src/pages/Common/Components/TagEditor.jsx:44 —
 * `a.name.toLowerCase().localeCompare(b.name.toLowerCase())`.
 */
export function sortTagsByName(tags: readonly Tag[]): Tag[] {
  return [...tags].sort((a, b) => a.name.toLowerCase().localeCompare(b.name.toLowerCase()));
}

/**
 * Id-keyed dedupe — apps/elitea-ui/src/common/utils.jsx:661-673
 * `removeDuplicateObjects`, used for the canonical `tagList` cache
 * (apps/elitea-ui/src/slices/tags.js:59). Distinct from
 * `dedupeTagsByName` below — both behaviours are real and used for
 * different caches in the old app; do not collapse them into one.
 */
export function dedupeTagsById(tags: readonly Tag[]): Tag[] {
  const seen = new Set<string>();
  const result: Tag[] = [];
  for (const tag of tags) {
    if (seen.has(tag.id)) continue;
    seen.add(tag.id);
    result.push(tag);
  }
  return result;
}

/**
 * Name-keyed dedupe — apps/elitea-ui/src/common/tagUtils.js:13-22
 * `uniqueTagsByName`, used for the entity-card-derived `tagsOnVisibleCards`
 * cache (apps/elitea-ui/src/slices/tags.js:64-71).
 */
export function dedupeTagsByName(tags: readonly Tag[]): Tag[] {
  const seen = new Set<string>();
  const result: Tag[] = [];
  for (const tag of tags) {
    if (seen.has(tag.name)) continue;
    seen.add(tag.name);
    result.push(tag);
  }
  return result;
}

/** Case-insensitive substring filter over tag names. */
export function filterTagsByQuery(tags: readonly Tag[], query: string): Tag[] {
  const needle = query.trim().toLowerCase();
  if (needle === '') return [...tags];
  return tags.filter((tag) => tag.name.toLowerCase().includes(needle));
}

/** Display label — a tag always has a `name`, but guards a blank string with the id. */
export function tagLabel(tag: Tag): string {
  return tag.name.trim() !== '' ? tag.name : `#${shortId(tag.id)}`;
}
