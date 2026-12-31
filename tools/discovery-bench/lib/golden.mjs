// The cases of fixtures/golden/index-cases.json: lists of entries and the index
// Main builds from them. The expected values come from the port in render.mjs;
// Main's own test (TestCapabilityIndexMatchesBenchGolden) checks the file against
// BuildCapabilityIndex, so a port that differs from Main fails there.
import { buildIndex, MAX_INDEX_BYTES } from './render.mjs';
import { searchCapabilities } from './search.mjs';

const id = (n) => `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`;
const version = (n) => `00000000-0000-4000-8000-0000000a${String(n).padStart(4, '0')}`;

const agent = (n, over = {}) => ({ id: id(n), version_id: version(n), kind: 'agent', name: `Agent ${String(n).padStart(2, '0')}`, tags: [], summary: '', trust: 'not_required', ...over });

/** 64 entries whose index is `bytes` long: the summaries are `length` letters, the first `extra` of them one longer. */
function sized(bytes) {
  const make = (length, extra) => Array.from({ length: 64 }, (_, i) => agent(i + 1, { summary: 'a'.repeat(length + (i < extra ? 1 : 0)) }));
  // The size of the index as Go writes it, also when it is over the limit (then it is "search only" and has no JSON of its own).
  const size = (list) => Buffer.byteLength(JSON.stringify(list.map(({ id: i, version_id: v, kind, name, summary, trust }) => ({ id: i, version_id: v, kind, name, ...(summary === '' ? {} : { summary }), trust }))));
  let length = 0;
  while (length < 159 && size(make(length + 1, 0)) <= bytes) length++;
  const extra = bytes - size(make(length, 0));
  if (extra < 0 || extra >= 64) throw new Error(`no list of 64 entries has an index of ${bytes} bytes`);
  return make(length, extra);
}

const mixed = [
  { id: id(9), version_id: '', kind: 'toolkit', name: '  GitHub <docs> & more  ', tags: ['git', ' scm ', '', 'a', 'b', 'c', 'd', 'e'], summary: `${'x'.repeat(150)}<>&ééééééééééé`, trust: 'unknown' },
  agent(3, { name: 'Reviewer', tags: ['code'], summary: 'Code review helper', trust: 'untrusted' }),
  { id: id(4), version_id: version(4), kind: 'invalid_kind', name: 'BadKind', tags: [], summary: '', trust: 'not_required' },
  { id: id(5), version_id: version(5), kind: 'pipeline', name: 'Ünïcode Pipeline', tags: ['日本語'], summary: 'Строка кирилицею', trust: 'trusted' },
  { id: id(6), version_id: version(6), kind: 'agent', name: ' ', tags: [], summary: 'no name', trust: 'not_required' },
  agent(2, { name: 'Reviewer' }),
];

export function indexCases() {
  const cases = [
    { name: 'mixed_entries', entries: mixed },
    { name: 'no_entries', entries: [] },
    { name: 'sixty_four_items', entries: Array.from({ length: 64 }, (_, i) => agent(i + 1)) },
    { name: 'sixty_five_items', entries: Array.from({ length: 65 }, (_, i) => agent(i + 1)) },
    { name: 'sixteen_kib_exactly', entries: sized(MAX_INDEX_BYTES) },
    { name: 'sixteen_kib_and_one_byte', entries: sized(MAX_INDEX_BYTES + 1) },
  ];
  return {
    format: 1,
    note: 'Entries as Main hands them to BuildCapabilityIndex, and the index it builds. Written by tools/discovery-bench (bench.mjs golden --write); checked by TestCapabilityIndexMatchesBenchGolden.',
    cases: cases.map((c) => {
      const built = buildIndex(c.entries);
      return { name: c.name, entries: c.entries.map(dropEmptyVersion), expect: { search_only: built.searchOnly, total: built.total, json: built.json } };
    }),
  };
}

const dropEmptyVersion = (entry) => {
  const { version_id: versionId, ...rest } = entry;
  return versionId === '' ? rest : { ...rest, version_id: versionId };
};

// ---------------------------------------------------------------- search


const found = (n, name, over = {}) => ({ id: id(n), version_id: version(n), kind: 'agent', name, tags: [], summary: '', trust: 'not_required', ...over });

const SEARCH_ENTRIES = [
  found(1, 'Refund Desk', { summary: 'Handles customer refund requests.', tags: ['refunds', 'Orders'] }),
  found(2, 'Refund Policy Writer', { summary: 'Writes the refund policy page.', tags: ['policy'] }),
  found(3, 'Invoice Checker', { summary: 'Compares an invoice with its purchase order.' }),
  found(4, 'invoice', { kind: 'pipeline', summary: 'refund of invoice' }),
  found(5, 'Support Jira', { kind: 'toolkit', version_id: '', summary: 'Jira project SUP: create tickets.' }),
  found(6, 'Weekly Report Builder', { kind: 'pipeline', tags: ['reports', 'orders'] }),
  found(7, 'Notizen Übersetzer', { summary: 'Übersetzt Notizen.' }),
  found(8, 'Skill Writer', { kind: 'skill', summary: 'A skill.' }),
];

const SEARCH_REQUESTS = [
  { name: 'name_prefix_beats_summary', request: { query: 'refund' } },
  { name: 'exact_name', request: { query: 'Invoice' } },
  { name: 'whole_phrase_in_one_field', request: { query: 'customer refund requests' } },
  { name: 'words_in_different_fields_do_not_match', request: { query: 'refund desk invoice' } },
  { name: 'tags_all_required', request: { tags: ['orders', 'reports'] } },
  { name: 'kinds_toolkit', request: { kinds: ['toolkit'] } },
  { name: 'only_skill_asked', request: { kinds: ['skill'] } },
  { name: 'limit_two', request: { query: 'e', limit: 2 } },
  { name: 'limit_over_maximum', request: { limit: 99 } },
  { name: 'no_query_lists_in_order', request: {} },
  { name: 'non_ascii', request: { query: 'übersetzer' } },
];

export function searchCases() {
  return {
    format: 1,
    note: 'Entries and requests of the search, and the ids it returns in order. Written by tools/discovery-bench (bench.mjs golden --write); checked by TestCapabilitySearchMatchesBenchGolden.',
    entries: SEARCH_ENTRIES.map(dropEmptyVersion),
    cases: SEARCH_REQUESTS.map((c) => {
      const out = searchCapabilities(SEARCH_ENTRIES, c.request);
      return { name: c.name, request: c.request, expect: { ids: out.rows.map((r) => r.id), total: out.total } };
    }),
  };
}
