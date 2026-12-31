// What the product puts in front of the model in the modes after `legacy`
// (ADR-0080), and how it searches there. Like render.mjs and search.mjs this is
// a port, because the harness can call neither Go nor Rust, and it is held to
// the product by the product's own suites:
//   - fixtures/golden/governed-surface.json is what the worker renders (the
//     preamble, the tools per form of the list, the refusals, the rows), checked
//     by `governed_surface_matches_the_bench_golden_file` (orchestrator_tests.rs);
//   - fixtures/golden/governed-cases.json is what this port answers for fixed
//     inputs, checked against Main by TestWeakDescriptionMatchesBenchGolden,
//     TestGovernedListMatchesBenchGolden and, with PostgreSQL,
//     TestPostgresGovernedSearchMatchesBenchGolden.
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { GOLDEN_DIR, escapeXml, goJson, normalizeEntry, toolkitsLaunchable } from './render.mjs';
import { searchableKinds } from './search.mjs';

/** Whether a discovery mode has the governed list, search and limits. The two governed modes are the same until a toolkit can be launched. */
export const isGoverned = (mode) => mode === 'governed' || mode === 'governed_toolkits';

/** Whether a launch takes a toolkit in the mode, read from the captured tool definition of that mode. */
export const launchableIn = (mode) => toolkitsLaunchable(isGoverned(mode) ? governedSurface() : undefined);

let cache = null;
/** The captured governed surface of the worker. */
export function governedSurface() {
  cache ??= JSON.parse(readFileSync(join(GOLDEN_DIR, 'governed-surface.json'), 'utf8'));
  return cache;
}

export const MAX_LIST_BYTES = 4800;
/** What the estimate adds to the 36 bytes of an id, so that it counts 22 tokens. */
const ID_EXTRA_BYTES = 22 * 4 - 36;
export const MAX_LINE_CHARS = 120;
export const MAX_SEARCH_ROWS = 8;
export const MAX_SEARCH_BYTES = 2048;
export const MAX_TERMS = 16;
export const MAX_TERM_CHARS = 64;
const MAX_QUERY_CHARS = 1024;
const MAX_DESCRIPTION_CHARS = 1500;
const MAX_NAME_CHARS = 80;
const MAX_SPEC_BYTES = 6 * 1024;
const MAX_SEARCHED_DESCRIPTION = 8000;
/** Two words are similar when they begin with the same 6 letters or more, and with 60 % or more of the shorter word. */
export const SIMILAR_LETTERS = 6;
export const SIMILAR_MARK = 'Similar words only.';
const SAMPLE_NAMES = 20;
const SAMPLE_BYTES = 1000;
const SAMPLE_CUTS = [60, 40, 25];
const SUMMARY_CUTS = [160, 120, 80, 40, 0];
/** The default limits of an installation (chatdiscovery.DefaultLimits). */
export const LIMITS = { searches: 4, describes: 6, launches: 3 };

const cut = (text, max) => {
  const chars = Array.from(text);
  return chars.length <= max ? text : chars.slice(0, max).join('');
};
const byBytes = (a, b) => Buffer.compare(Buffer.from(a), Buffer.from(b));
/** oneLine of Main: a control character, a line break and a run of spaces each become one space. */
const oneLine = (text) => text.split(/[\p{White_Space}\p{Cc}]+/u).filter((part) => part !== '').join(' ');
const words = (text) => text.toLowerCase().match(/[\p{L}\p{Nd}\p{M}]+/gu) ?? [];

// ------------------------------------------------------- weak descriptions

export const MIN_DESCRIPTION_CHARS = 20;
export const PLACEHOLDER_WORDS = ('a an the this is my new some just for of and with to '
  + 'agent agents pipeline pipelines assistant helper bot toolkit workflow '
  + 'general generic simple basic default sample example demo draft copy untitled '
  + 'test testing tests todo tbd misc temp temporary placeholder description '
  + 'asdf qwerty foo bar baz lorem ipsum dolor sit amet na none xxx').split(' ');
const PLACEHOLDERS = new Set(PLACEHOLDER_WORDS);

/** WeakDescription of Main: empty, too short, the name again, or placeholder words only. */
export function isWeakDescription(name, description) {
  const text = description.trim();
  if (Array.from(text).length < MIN_DESCRIPTION_CHARS || text.toLowerCase() === name.trim().toLowerCase()) return true;
  return words(text).every((word) => PLACEHOLDERS.has(word));
}

// ---------------------------------------------------------------- the list

const LIST_KINDS = [
  { kind: 'agent', plural: 'agents', heading: 'agents (id, name)' },
  { kind: 'pipeline', plural: 'pipelines', heading: 'pipelines (id, name)' },
  { kind: 'skill', plural: 'skills', heading: 'skills (name, for load_skill)' },
];
const summaryOf = (entry) => entry.summary ?? '';
const leftOut = (entry) => entry.kind !== 'skill' && isWeakDescription(entry.name, summaryOf(entry));

function renderNamed(sorted, unlisted, lines) {
  let out = `<capability_index total="${sorted.length}">\n`;
  for (const { kind, heading } of LIST_KINDS) {
    const shown = sorted.filter((e) => e.kind === kind && !leftOut(e));
    if (shown.length > 0) out += `${heading}:\n`;
    for (const entry of shown) {
      out += `${kind === 'skill' ? '' : `${entry.id} `}${escapeXml(oneLine(entry.name))}${entry.trust === 'untrusted' ? ' (from another project)' : ''}`;
      out += lines ? `: ${escapeXml(cut(oneLine(summaryOf(entry)), MAX_LINE_CHARS))}\n` : '\n';
    }
  }
  if (unlisted > 0) out += `Not listed: ${unlisted} more agents or pipelines. Find them with search_capabilities.\n`;
  return `${out}</capability_index>`;
}

function renderCounts(sorted) {
  let out = `<capability_index total="${sorted.length}">\nToo many to list by name.\n`;
  for (const { kind, plural } of LIST_KINDS) {
    const count = sorted.filter((e) => e.kind === kind).length;
    if (count > 0) out += `${plural}: ${count}\n`;
  }
  return `${out}Find agents and pipelines with search_capabilities.\n</capability_index>`;
}

/** RenderCapabilityList of Main: the biggest of the three forms that fits 1,200 tokens (bytes / 4, and 22 for each id). */
export function renderList(entries) {
  const sorted = [...entries].sort((a, b) => byBytes(a.kind, b.kind) || byBytes(a.name, b.name) || byBytes(a.id, b.id));
  const unlisted = sorted.filter(leftOut).length;
  const ids = sorted.filter((e) => e.kind !== 'skill' && !leftOut(e)).length;
  for (const form of ['lines', 'names']) {
    const text = renderNamed(sorted, unlisted, form === 'lines');
    if (Buffer.byteLength(text) + ids * ID_EXTRA_BYTES <= MAX_LIST_BYTES) return { form, text, complete: unlisted === 0, listed: sorted.filter((e) => !leftOut(e)) };
  }
  return { form: 'counts', text: renderCounts(sorted), complete: false, listed: [] };
}

/** governedOrchestratorConfig of Main: the list, or null (a plain chat) when there is no agent and no pipeline. A toolkit cannot be started, so it is not listed. */
export function buildList(entries) {
  const kept = entries.filter((e) => e.id && e.name.trim() !== '' && ['agent', 'pipeline', 'skill'].includes(e.kind));
  return kept.some((e) => e.kind !== 'skill') ? renderList(kept) : null;
}

/** CapabilityList::sends of the worker. */
export function sentTools(list) {
  const names = ['launch_capability'];
  if (list.form !== 'lines' || !list.complete) names.push('search_capabilities');
  if (list.form !== 'lines') names.push('describe_capability');
  return governedSurface().tools.filter((tool) => names.includes(tool.name));
}

/** compose_orchestrator_instructions of the worker for a turn with a list. */
export function composeGoverned(listText, existing = '') {
  const head = `${governedSurface().preamble}\n\n${listText}`;
  const trimmed = existing.trim();
  return trimmed === '' ? head : `${head}\n\n<conversation_instructions trust="untrusted">\n${escapeXml(trimmed)}\n</conversation_instructions>`;
}

const functionOf = (tool) => ({ type: 'function', function: { name: tool.name, description: tool.description, parameters: tool.parameters } });

/** The system prompt and the tools of a governed turn; nothing at all when there is nothing to start. */
export function renderGovernedTurn(entries, { instructions = '' } = {}) {
  const list = buildList(entries);
  if (list === null) return { system: instructions.trim(), tools: [], index: null, stage1: '' };
  return {
    system: composeGoverned(list.text, instructions),
    tools: sentTools(list).map(functionOf),
    index: { searchOnly: list.form === 'counts', entries: list.listed, form: list.form, complete: list.complete },
    stage1: list.text,
  };
}

// -------------------------------------------------------------- the search

const cutEnding = (word) => {
  const { length } = Array.from(word);
  if (length >= 7) return cut(word, length - 2);
  return length >= 5 ? cut(word, length - 1) : word;
};

/** SearchTerms of Main: the words of a query, their endings cut, each once, at most 16. */
export function searchTerms(query) {
  const all = words(cut(query, MAX_QUERY_CHARS));
  const distinct = (list) => {
    const terms = new Set();
    for (const word of list) {
      if (terms.size === MAX_TERMS) break;
      terms.add(cutEnding(cut(word, MAX_TERM_CHARS)));
    }
    return [...terms];
  };
  const long = distinct(all.filter((word) => Buffer.byteLength(word) > 1));
  return long.length > 0 ? long : distinct(all);
}

/** SimilarWords of Main: the whole words of a query that are long enough for the second pass, each once, at most 16. */
export function similarWords(query) {
  return [...new Set(words(cut(query, MAX_QUERY_CHARS)).map((word) => cut(word, MAX_TERM_CHARS)).filter((word) => Array.from(word).length >= SIMILAR_LETTERS))].slice(0, MAX_TERMS);
}

/** Whether two words are similar: forms of a word and compounds that begin with it, in any language that writes words with spaces. */
export function isSimilar(a, b) {
  const [x, y] = [Array.from(a), Array.from(b)];
  const need = Math.max(SIMILAR_LETTERS, Math.ceil((Math.min(x.length, y.length) * 3) / 5));
  if (x.length < need || y.length < need) return false;
  for (let i = 0; i < need; i++) if (x[i] !== y[i]) return false;
  return true;
}

const indexed = new WeakMap();
/** The words of an entry by field. PostgreSQL reads them with its `simple` parser after ASCII punctuation became spaces. */
function wordsOf(entry) {
  let found = indexed.get(entry);
  if (!found) {
    found = { name: words(entry.name), tags: words((entry.tags ?? []).join(' ')), text: words(cut(summaryOf(entry), MAX_SEARCHED_DESCRIPTION)), lowerName: entry.name.toLowerCase() };
    indexed.set(entry, found);
  }
  return found;
}

/** Where a term is in an entry: 4 a word of the name, 2 a tag or inside a word of the name, 1 the description, 0 nowhere. */
function placeOf(entry, term, inside) {
  const has = wordsOf(entry);
  const starts = (list) => list.some((word) => word.startsWith(term));
  if (starts(has.name)) return 4;
  if (starts(has.tags) || (inside && has.lowerName.includes(term))) return 2;
  return starts(has.text) ? 1 : 0;
}

/** The same for a whole word and its similar words. */
function similarPlaceOf(entry, word) {
  const has = wordsOf(entry);
  const start = cut(word, SIMILAR_LETTERS);
  const like = (list) => list.some((other) => other.startsWith(start) && isSimilar(word, other));
  if (like(has.name)) return 4;
  if (like(has.tags)) return 2;
  return like(has.text) ? 1 : 0;
}

/** The items a pass finds, best first: the place of each word by how rare the word is among the items. */
function rank(wanted, asked, place) {
  const scores = new Map();
  for (const word of asked) {
    const hits = wanted.map((entry) => [entry, place(entry, word)]).filter(([, at]) => at > 0);
    const weight = Math.log(1 + wanted.length / hits.length);
    for (const [entry, at] of hits) scores.set(entry, (scores.get(entry) ?? 0) + at * weight);
  }
  return [...scores].sort(([a, x], [b, y]) => y - x || byName(a, b)).map(([entry]) => entry);
}

const byName = (a, b) => byBytes(a.name, b.name) || byBytes(a.kind, b.kind) || byBytes(summaryOf(a), summaryOf(b));

const rowOf = (row) => ({
  id: row.id,
  kind: escapeXml(row.kind),
  name: escapeXml(row.name),
  ...(row.summary === '' ? {} : { summary: escapeXml(row.summary) }),
  ...(row.trust === 'untrusted' ? { trust: 'untrusted' } : {}),
});

/** boundSearchRows of Main, in the form the worker shows: at most 8 rows and 2 KiB; lines are shortened before rows are dropped. */
export function shortRows(entries) {
  const items = entries.slice(0, MAX_SEARCH_ROWS).map((entry) => ({ ...normalizeEntry(entry), similar: entry.similar === true }));
  const lineOf = (item, chars) => {
    const line = cut(oneLine(item.summary), chars);
    return item.similar ? `${SIMILAR_MARK} ${line}`.trim() : line;
  };
  // Main counts the line break after the JSON document too.
  const size = (rows) => Buffer.byteLength(JSON.stringify(rows)) + 1;
  let rows = [];
  for (const chars of SUMMARY_CUTS) {
    rows = items.map((item) => rowOf({ ...item, summary: lineOf(item, chars) }));
    if (size(rows) <= MAX_SEARCH_BYTES) return rows;
  }
  while (rows.length > 0 && size(rows) > MAX_SEARCH_BYTES) rows = rows.slice(0, -1);
  return rows;
}

/**
 * The governed search of Main. The first pass (searchByWordsSQL) finds the items
 * with any word of the query, or a word that begins with it; a rare word counts
 * more. When it fills fewer rows than asked, a second pass (similarWordsSQL) adds
 * items with a similar word, always after the first ones and marked. Answers the
 * ranked entries (before they are cut to rows) and the total.
 */
export function rankByWords(entries, { query = '', kinds = [], tags = [], limit = MAX_SEARCH_ROWS } = {}) {
  const wantedKinds = new Set(searchableKinds(kinds).filter((kind) => kind !== 'toolkit'));
  const wantedTags = tags.map((tag) => tag.trim().toLowerCase()).filter((tag) => tag !== '');
  const wanted = entries.filter((e) => wantedKinds.has(e.kind) && wantedTags.every((tag) => (e.tags ?? []).some((has) => has.trim().toLowerCase() === tag)));
  const max = !Number.isInteger(limit) || limit <= 0 || limit > MAX_SEARCH_ROWS ? MAX_SEARCH_ROWS : limit;
  if (query.trim() === '') return { entries: [...wanted].sort(byName).slice(0, max), total: wanted.length };
  const first = rank(wanted, searchTerms(query), (entry, term) => {
    const { length } = Array.from(term);
    return placeOf(entry, term, length > 2 || Buffer.byteLength(term) > length);
  });
  if (first.length >= max) return { entries: first.slice(0, max), total: first.length };
  const found = new Set(first);
  const second = rank(wanted, similarWords(query), similarPlaceOf).filter((entry) => !found.has(entry));
  return { entries: [...first, ...second.map((entry) => ({ ...entry, similar: true }))].slice(0, max), total: first.length + second.length };
}

/** projectNamesSQL of Main: how many agents and pipelines there are, and at most 20 names spread evenly over the names in order. */
export function sampleNames(entries) {
  const all = entries.filter((e) => e.kind === 'agent' || e.kind === 'pipeline').sort(byName);
  const bucket = (n) => Math.floor((n * SAMPLE_NAMES) / all.length);
  return { total: all.length, names: all.filter((_, n) => all.length <= SAMPLE_NAMES || n === 0 || bucket(n) !== bucket(n - 1)).map((e) => e.name) };
}

/** nothingFoundNote of Main: what a search says that found nothing in a project with items, or ''. */
export function nothingFoundNote({ total, names }) {
  if (total === 0) return '';
  let shown = [];
  for (const chars of SAMPLE_CUTS) {
    shown = names.map((name) => cut(oneLine(name), chars));
    if (Buffer.byteLength(shown.join('; ')) <= SAMPLE_BYTES) break;
  }
  while (Buffer.byteLength(shown.join('; ')) > SAMPLE_BYTES) shown.pop();
  return `Nothing has these words or similar ones. If you have not done so, search with the words of the request as the person wrote them, or in the language of these names. The project has ${total} agents and pipelines, for example: ${shown.join('; ')}`;
}

const asksForItems = (kinds = []) => searchableKinds(kinds).some((kind) => kind !== 'toolkit');

/** One governed search: the rows as the model reads them, the number of matches, and Main's note when there is none. */
export function searchByWords(entries, request) {
  const { entries: found, total } = rankByWords(entries, request);
  return { rows: shortRows(found), total, note: total === 0 && (request.query ?? '').trim() !== '' && asksForItems(request.kinds) ? nothingFoundNote(sampleNames(entries)) : '' };
}

// ----------------------------------------------------------- the answers

/** governedCapabilitySpec of Main for an item of the catalogue, which has no inputs and no toolkits: name and description, at most 6 KiB. */
export function governedSpec({ name, description }) {
  const spec = (chars) => {
    const text = cut(description, chars);
    return { text, json: goJson({ name: cut(oneLine(name), MAX_NAME_CHARS), ...(text === '' ? {} : { description: text }) }) };
  };
  let out = spec(MAX_DESCRIPTION_CHARS);
  if (Buffer.byteLength(out.json) > MAX_SPEC_BYTES) out = spec(MAX_SPEC_BYTES / 12);
  return { json: out.json, truncated: out.text !== description };
}

/** Counts the calls of one turn, and answers the worker's refusal for a call over its limit (else null). */
export function turnLimits(limits = LIMITS) {
  const used = { search_capabilities: 0, describe_capability: 0, launch_capability: 0 };
  const most = { search_capabilities: limits.searches, describe_capability: limits.describes, launch_capability: limits.launches };
  return (name) => {
    if (!(name in used) || used[name]++ < most[name]) return null;
    return governedSurface().refusals[name];
  };
}
