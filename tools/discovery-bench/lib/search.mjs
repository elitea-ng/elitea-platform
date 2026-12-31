// A port of the search of Main as it is today: FilterAndRankCapabilities in
// services/elitea-main/internal/application/agentexecution/orchestrator.go,
// with the kind filter of searchableCapabilityKinds in front. The whole query
// must sit inside one field (name, a tag or the summary), as in the product.
// Main's test TestCapabilityIndexMatchesBenchGolden's sibling,
// TestCapabilitySearchMatchesBenchGolden, holds this port to the function.
import { normalizeEntry } from './render.mjs';

export const MAX_SEARCH_LIMIT = 15;
const VALID_KINDS = new Set(['agent', 'pipeline', 'skill', 'toolkit']);

/** The kinds a search covers: the valid kinds asked for without skill, all three when none valid is asked, none when only skills are. */
export function searchableKinds(asked = []) {
  const kinds = [];
  let askedSkill = false;
  for (const kind of asked) {
    if (kind === 'skill') askedSkill = true;
    else if (VALID_KINDS.has(kind)) kinds.push(kind);
  }
  if (kinds.length === 0 && !askedSkill) return ['agent', 'pipeline', 'toolkit'];
  return kinds;
}

const lower = (text) => text.toLowerCase();

function matchScore(entry, q) {
  const name = lower(entry.name);
  if (name === q) return 100;
  if (name.startsWith(q)) return 75;
  if (name.includes(q)) return 50;
  if ((entry.tags ?? []).some((tag) => lower(tag).includes(q))) return 35;
  if (lower(entry.summary ?? '').includes(q)) return 20;
  return 0;
}

const byBytes = (a, b) => Buffer.compare(Buffer.from(a), Buffer.from(b));

/** The rows of one search and the number of matches. */
export function searchCapabilities(entries, { query = '', kinds = [], tags = [], limit = MAX_SEARCH_LIMIT } = {}) {
  const kindFilter = new Set(searchableKinds(kinds));
  if (kindFilter.size === 0) return { rows: [], total: 0 }; // only skills asked: nothing is ranked
  const tagFilter = new Set(tags.map((t) => lower(t.trim())).filter((t) => t !== ''));
  const q = lower(query.trim());
  const matches = [];
  for (const entry of entries) {
    if (!VALID_KINDS.has(entry.kind) || !entry.id || entry.name === '') continue;
    if (kindFilter.size > 0 && !kindFilter.has(entry.kind)) continue;
    if (tagFilter.size > 0) {
      const present = new Set((entry.tags ?? []).map((t) => lower(t.trim())));
      if (![...tagFilter].every((t) => present.has(t))) continue;
    }
    let score = 1;
    if (q !== '') {
      score = matchScore(entry, q);
      if (score === 0) continue;
    }
    matches.push({ entry, score });
  }
  matches.sort((a, b) => b.score - a.score || byBytes(a.entry.kind, b.entry.kind) || byBytes(a.entry.name, b.entry.name) || (a.entry.id < b.entry.id ? -1 : a.entry.id > b.entry.id ? 1 : 0));
  const max = !Number.isInteger(limit) || limit <= 0 || limit > MAX_SEARCH_LIMIT ? MAX_SEARCH_LIMIT : limit;
  const rows = matches.slice(0, max).map(({ entry }) => normalizeEntry(entry));
  return { rows, total: matches.length };
}
