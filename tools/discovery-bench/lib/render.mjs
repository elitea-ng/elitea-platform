// What the product puts in front of the model, as the product renders it.
//
// The product renders it in two places: Main turns the project's items into the
// Stage 1 index (BuildCapabilityIndex in
// services/elitea-main/internal/application/agentexecution/orchestrator.go),
// and the worker turns the index into the text of the system prompt and
// defines the three tools (services/elitea-worker-rust/src/agents/orchestrator.rs).
// The worker is Rust and Main is Go, so this harness cannot call either. It keeps
//   - the text the worker owns (the preamble, the tool definitions, the
//     wording of the answers) as a captured file, fixtures/golden/surface.json,
//     which the harness only reads, and
//   - a port of the two small renderers (the index and the XML list).
// Both are held to the product by tests in the product's own suites that fail
// when the product and the files differ: `surface_matches_the_bench_golden_file`
// in the worker (orchestrator_tests.rs) and `TestCapabilityIndexMatchesBenchGolden`
// in Main (orchestrator_test.go). After a change of the product, the failing
// test says how to write the files again (README, "When the product changes").
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const HERE = dirname(fileURLToPath(import.meta.url));
export const GOLDEN_DIR = join(HERE, '..', 'fixtures', 'golden');

let cache = null;
/** The captured surface of the worker (the preamble, the tools and the wordings). */
export function surface() {
  cache ??= JSON.parse(readFileSync(join(GOLDEN_DIR, 'surface.json'), 'utf8'));
  return cache;
}

export const MAX_INDEX_ITEMS = 64;
export const MAX_INDEX_BYTES = 16 * 1024;
export const MAX_SUMMARY_CHARS = 160;
export const MAX_TAGS = 5;
export const MAX_TAG_CHARS = 32;

const runes = (text) => Array.from(text);
const truncateRunes = (text, max) => (runes(text).length <= max ? text : runes(text).slice(0, max).join(''));

/** The trust state Main puts on an entry (normalizeTrustState): anything it does not know is "not_required". */
const normalizeMainTrust = (trust) => (trust === 'trusted' || trust === 'untrusted' || trust === 'not_required' ? trust : 'not_required');
/** The label the worker renders (normalize_trust_label): anything it does not know is "untrusted". */
const normalizeTrust = (trust) => (trust === 'trusted' || trust === 'not_required' ? trust : 'untrusted');

export function normalizeEntry(entry) {
  const tags = [];
  for (const tag of entry.tags ?? []) {
    const trimmed = tag.trim();
    if (trimmed === '') continue;
    tags.push(truncateRunes(trimmed, MAX_TAG_CHARS));
    if (tags.length === MAX_TAGS) break;
  }
  return { id: entry.id, version_id: entry.version_id ?? '', kind: entry.kind, name: entry.name.trim(), tags, summary: truncateRunes((entry.summary ?? '').trim(), MAX_SUMMARY_CHARS), trust: normalizeMainTrust(entry.trust) };
}

/** Go's encoding/json escapes these four, which makes the bytes longer than JSON.stringify's. */
export const goJson = (value) => JSON.stringify(value).replace(/[<>&\u2028\u2029]/g, (c) => `\\u${c.charCodeAt(0).toString(16).padStart(4, '0')}`);

const compare = (a, b) => (a < b ? -1 : a > b ? 1 : 0);

/** Go's string comparison is by bytes, which for UTF-8 is by code point (not by UTF-16 unit). */
const byBytes = (a, b) => Buffer.compare(Buffer.from(a), Buffer.from(b));

/**
 * BuildCapabilityIndex of Main: the entries that are valid, in the order kind, name, id; the index
 * as JSON, or "search only" when there are over 64 entries or the JSON is over 16 KiB.
 */
export function buildIndex(entries) {
  const kinds = new Set(['agent', 'pipeline', 'skill', 'toolkit']);
  const normalized = entries.filter((e) => e.id && e.name !== '' && kinds.has(e.kind)).map(normalizeEntry);
  normalized.sort((a, b) => byBytes(a.kind, b.kind) || byBytes(a.name, b.name) || compare(a.id, b.id));
  const total = normalized.length;
  const searchOnly = { entries: [], json: '', searchOnly: true, total };
  if (total > MAX_INDEX_ITEMS) return searchOnly;
  // omitzero / omitempty of the Go struct: an empty version_id, tags or summary is not written.
  const wire = normalized.map((e) => {
    const out = { id: e.id };
    if (e.version_id !== '') out.version_id = e.version_id;
    out.kind = e.kind;
    out.name = e.name;
    if (e.tags.length > 0) out.tags = e.tags;
    if (e.summary !== '') out.summary = e.summary;
    out.trust = e.trust;
    return out;
  });
  const json = total === 0 ? '[]' : goJson(wire);
  if (Buffer.byteLength(json) > MAX_INDEX_BYTES) return searchOnly;
  return { entries: wire, json, searchOnly: false, total };
}

export function escapeXml(raw) {
  return raw.replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&apos;' })[c]);
}

/** render_stage1_context of the worker. `config` is { searchOnly, total, entries }. */
export function renderStage1(config) {
  if (config.searchOnly) {
    return `<capability_index mode="search_only" total="${config.total}">\nCatalog exceeds inline capacity (${config.total} items, >${MAX_INDEX_ITEMS} items or >${MAX_INDEX_BYTES} bytes). Use \`search_capabilities(query, kinds, tags, limit)\` to find relevant capabilities.\n</capability_index>`;
  }
  if (config.entries.length === 0) return '<capability_index total="0">\nNo project capabilities are currently available.\n</capability_index>';
  let out = `<capability_index total="${config.entries.length}">\n`;
  for (const item of config.entries) {
    const tags = (item.tags ?? []).map(escapeXml).join(',');
    const trust = normalizeTrust(item.trust ?? 'not_required');
    out += `  <cap id="${item.id}" version_id="${item.version_id ?? ''}" kind="${escapeXml(item.kind)}" name="${escapeXml(item.name)}" trust="${trust}" tags="${tags}">${escapeXml(item.summary ?? '')}</cap>\n`;
  }
  return `${out}</capability_index>`;
}

/** compose_orchestrator_instructions of the worker. */
export function composeInstructions(config, existing = '') {
  const stage1 = renderStage1(config);
  const trimmed = existing.trim();
  const { preamble } = surface();
  if (trimmed === '') return `${preamble}\n\n${stage1}`;
  return `${preamble}\n\n${stage1}\n\n<conversation_instructions trust="untrusted">\n${escapeXml(trimmed)}\n</conversation_instructions>`;
}

/** format_stage2_capability_spec of the worker. */
export function formatSpec({ id, versionId, kind, name, trust, spec, truncated = false }) {
  const normalized = normalizeTrust(trust);
  return `<capability_spec id="${id}" version_id="${versionId}" kind="${escapeXml(kind)}" name="${escapeXml(name)}" trust="${normalized}" truncated="${truncated}">\n${escapeXml(spec)}\n</capability_spec>`;
}

/** The tools of the model as an OpenAI-compatible request names them. */
export function toolDefinitions() {
  return surface().tools.map((tool) => ({ type: 'function', function: { name: tool.name, description: tool.description, parameters: tool.parameters } }));
}

/** Whether the launch tool takes a toolkit. It is the harness's one reading of "toolkits can be launched". */
export function toolkitsLaunchable(from = surface()) {
  const launch = from.tools.find((t) => t.name === 'launch_capability');
  return launch?.parameters?.properties?.kind?.enum?.includes('toolkit') === true;
}

/**
 * The system prompt a turn gets, from the project's entries. `enabled: false` is a chat with
 * discovery off, and sends nothing.
 */
export function renderTurn(entries, { enabled = true, instructions = '' } = {}) {
  if (!enabled) return { system: instructions.trim(), tools: [], index: null, stage1: '' };
  const index = buildIndex(entries);
  const config = { searchOnly: index.searchOnly, total: index.total, entries: index.entries };
  return { system: composeInstructions(config, instructions), tools: toolDefinitions(), index, stage1: renderStage1(config) };
}

/** The tokens of a text as the product estimates them for the inline list (bytes / 4), and for definitions (bytes x 3/8). */
export const estimateTokens = (text) => Math.ceil(Buffer.byteLength(text) / 4);
export const estimateToolTokens = (tools) => Math.ceil((Buffer.byteLength(JSON.stringify(tools)) * 3) / 8);
