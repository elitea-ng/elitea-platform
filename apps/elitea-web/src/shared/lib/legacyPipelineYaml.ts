/**
 * Converts a pipeline written for the legacy platform into one the native
 * runtime runs, without changing what it does (issue 2930).
 *
 * Import and paste run it. A legacy export differs from a native pipeline in
 * two ways this module fixes, and a third it reports:
 *
 * 1. **Node ids the runtime refuses.** The legacy editor minted ids such as
 *    `LLM 1`; the runtime admits ASCII letters, digits and `_ - . :` only
 *    (`libs/rust/agent-runtime/src/graph/yaml.rs` `valid_graph_id`). An
 *    illegal id is renamed to the name the legacy runtime itself ran the node
 *    under: its `clean_string`, which drops every character outside
 *    `A-Z a-z 0-9 _ . -` and turns `.` into `_` (`LLM 1` -> `LLM1`). That is
 *    also exactly the label the native Router and Decision compare a rendered
 *    route against (`router.rs` `normalized_route_label`), so a condition
 *    template that prints `LLM 1` still selects the renamed node and no
 *    template text has to change. Every place that names a node is rewritten
 *    with it (see `./legacyPipelineYaml.tree.ts`), including a reference the
 *    legacy runtime resolved only after cleaning it.
 * 2. **No `entry_point`.** The first node becomes the entry point.
 * 3. **Reserved state keys** (`result`, `output`, ...). Templates read them by
 *    name, so renaming one would change the pipeline: they are reported, not
 *    renamed, and admission keeps refusing the save until the author renames
 *    them.
 *
 * The text is edited in place, so comments and layout survive. The edited
 * text is then loaded again and must equal the converted value; if it does
 * not, the value itself is written out instead, and if even that does not
 * load back to the same pipeline the conversion refuses. A rename that would
 * make two nodes one, an id with nothing legal in it, or an id over the
 * runtime's length bound is refused with the node named.
 *
 * Deterministic, and a fixed point: converting its own output changes nothing.
 */
import { SCALAR_STYLE, dump, load, parseEvents } from 'js-yaml';

import { buildSourceTrees, sourceKeys, sourceView, valueView, walkNodeReferences, type SourceNode, type ValueSlot } from './legacyPipelineYaml.tree';
import { normalizePipelineNodeIdentifiers } from './pipelineNodeIdentifiers';
import { isReservedStateKey } from './pipelineReservedStateKeys';

/** `yaml.rs` `MAX_NODE_ID_BYTES`. */
const MAX_NODE_ID_BYTES = 128;
const VALID_NODE_ID = /^[A-Za-z0-9_.:-]+$/;
const END = 'END';

export type LegacyPipelineChange =
  | { readonly kind: 'renamed'; readonly from: string; readonly to: string }
  | { readonly kind: 'referencesUpdated'; readonly count: number }
  | { readonly kind: 'entryPointAdded'; readonly to: string };

export interface LegacyPipelineWarning {
  readonly kind: 'reservedStateKey';
  readonly key: string;
}

export type LegacyPipelineRefusal =
  | { readonly kind: 'idCollision'; readonly ids: readonly string[]; readonly to: string }
  | { readonly kind: 'idEmpty'; readonly id: string }
  | { readonly kind: 'idTooLong'; readonly id: string }
  | { readonly kind: 'idIsEnd'; readonly id: string }
  | { readonly kind: 'unverifiable' };

export type LegacyPipelineConversion =
  /** Not one pipeline document (unparseable, several documents, no `nodes` list): left to the editor's own checks. */
  | { readonly status: 'notPipeline' }
  | { readonly status: 'unchanged'; readonly warnings: readonly LegacyPipelineWarning[] }
  | { readonly status: 'converted'; readonly yaml: string; readonly changes: readonly LegacyPipelineChange[]; readonly warnings: readonly LegacyPipelineWarning[] }
  | { readonly status: 'refused'; readonly refusal: LegacyPipelineRefusal; readonly warnings: readonly LegacyPipelineWarning[] };

type Rec = Record<string, unknown>;

const isRecord = (value: unknown): value is Rec => value !== null && typeof value === 'object' && !Array.isArray(value);

/** The legacy runtime's `clean_string` (`elitea_sdk/runtime/utils/utils.py`). */
export function legacyNodeName(id: string): string {
  return id.replace(/[^A-Za-z0-9_.-]/g, '').replace(/\./g, '_');
}

const isValidNodeId = (id: string): boolean => id.length <= MAX_NODE_ID_BYTES && VALID_NODE_ID.test(id);

interface Plan {
  /** Every node's id after the conversion, keyed by the id it had. */
  readonly finalIds: ReadonlyMap<string, string>;
  /** `legacyNodeName(final id)` -> final id, for the ids whose cleaned form is unambiguous. */
  readonly byLegacyName: ReadonlyMap<string, string>;
  readonly renames: readonly { readonly from: string; readonly to: string }[];
}

function nodeIds(document: Rec): string[] {
  const nodes = Array.isArray(document['nodes']) ? (document['nodes'] as unknown[]) : [];
  return nodes.flatMap((node) => (isRecord(node) && typeof node['id'] === 'string' ? [node['id']] : []));
}

function renameRefusal(id: string, to: string): LegacyPipelineRefusal | undefined {
  if (to === '') return { kind: 'idEmpty', id };
  if (to.length > MAX_NODE_ID_BYTES) return { kind: 'idTooLong', id };
  if (to === END) return { kind: 'idIsEnd', id };
  return undefined;
}

function legacyNameIndex(finals: Iterable<string>): Map<string, string> {
  const index = new Map<string, string>();
  const ambiguous = new Set<string>();
  for (const id of finals) {
    const name = legacyNodeName(id);
    if (index.has(name) && index.get(name) !== id) ambiguous.add(name);
    index.set(name, id);
  }
  for (const name of ambiguous) index.delete(name);
  return index;
}

function planRenames(document: Rec): Plan | LegacyPipelineRefusal {
  const finalIds = new Map<string, string>();
  const owners = new Map<string, string>();
  const renames: { from: string; to: string }[] = [];
  for (const id of nodeIds(document)) {
    if (finalIds.has(id)) continue;
    // An id the runtime refuses is either renamed or refused: one only too long cleans to itself and is refused.
    const valid = isValidNodeId(id);
    const to = valid ? id : legacyNodeName(id);
    const refused = valid ? undefined : renameRefusal(id, to);
    if (refused !== undefined) return refused;
    const owner = owners.get(to);
    if (owner !== undefined) return { kind: 'idCollision', ids: [owner, id], to };
    owners.set(to, id);
    finalIds.set(id, to);
    if (to !== id) renames.push({ from: id, to });
  }
  return { finalIds, byLegacyName: legacyNameIndex(finalIds.values()), renames };
}

/** What `reference` names after the conversion, or `undefined` to leave it as written. */
function resolveReference(plan: Plan, reference: unknown): string | undefined {
  if (typeof reference !== 'string' || reference === END) return undefined;
  const exact = plan.finalIds.get(reference);
  if (exact !== undefined) return exact === reference ? undefined : exact;
  // Not a node as written: the legacy runtime cleaned every reference before resolving it.
  const resolved = plan.byLegacyName.get(legacyNodeName(reference));
  return resolved === reference ? undefined : resolved;
}

/** The first node's id after the conversion, when the document has no entry point. */
function missingEntryPoint(document: Rec, plan: Plan): string | undefined {
  const entry = document['entry_point'];
  if (entry !== undefined && entry !== null && entry !== '') return undefined;
  const first = Array.isArray(document['nodes']) ? (document['nodes'] as unknown[])[0] : undefined;
  const id = isRecord(first) ? first['id'] : undefined;
  return typeof id === 'string' ? plan.finalIds.get(id) : undefined;
}

function reservedStateWarnings(document: Rec): LegacyPipelineWarning[] {
  const state = document['state'];
  if (!isRecord(state)) return [];
  return Object.keys(state)
    .filter((key) => isReservedStateKey(key))
    .map((key) => ({ kind: 'reservedStateKey', key }));
}

/* ── The converted value ───────────────────────────────────────────────── */

function convertValue(document: Rec, plan: Plan, entryPoint: string | undefined): { readonly value: Rec; readonly references: number } {
  const value = structuredClone(document);
  let references = 0;
  walkNodeReferences<ValueSlot>(valueView, { value, set: () => undefined }, (slot, role) => {
    const next = resolveReference(plan, slot.value);
    if (next === undefined) return;
    slot.set(next);
    if (role === 'reference') references += 1;
  });
  if (entryPoint !== undefined) value['entry_point'] = entryPoint;
  return { value, references };
}

/* ── The edited text ───────────────────────────────────────────────────── */

interface TextEdit {
  readonly start: number;
  readonly end: number;
  readonly text: string;
}

const PLAIN_SAFE = /^[A-Za-z_][A-Za-z0-9_-]*$/;
const PLAIN_WORDS = /^(true|false|null|yes|no|on|off|y|n)$/i;

/** `id` as a YAML scalar in the style it replaces; plain only where plain cannot read as anything but this string. */
function scalarText(id: string, style: number): string {
  if (style === SCALAR_STYLE.DOUBLE_QUOTED) return `"${id}"`;
  if (style === SCALAR_STYLE.PLAIN && PLAIN_SAFE.test(id) && !PLAIN_WORDS.test(id)) return id;
  return `'${id.replace(/'/g, "''")}'`;
}

/**
 * The in-place rewrites of every reference, or `undefined` when one cannot be
 * a plain text edit: an alias (its target may be read elsewhere too), an
 * anchored scalar (its aliases would change with it), or a block scalar.
 */
function referenceEdits(root: SourceNode, plan: Plan): TextEdit[] | undefined {
  const edits: TextEdit[] = [];
  let editable = true;
  walkNodeReferences(sourceView, root, (node) => {
    if (node.kind === 'alias') editable = false;
    if (node.kind !== 'scalar') return;
    const next = resolveReference(plan, node.value);
    if (next === undefined) return;
    if (node.range === undefined || node.anchored) editable = false;
    else edits.push({ start: node.range.start, end: node.range.end, text: scalarText(next, node.style) });
  });
  return editable ? edits : undefined;
}

/** The edit that gives the document its entry point, or `undefined` when only a rewrite of the whole text can. */
function entryPointEdit(source: string, root: SourceNode, entryPoint: string): TextEdit | undefined {
  const existing = sourceView.field(root, 'entry_point');
  // `entry_point: null` / `entry_point: ''`: replace the empty value where it stands.
  if (existing?.kind === 'scalar' && existing.range !== undefined && existing.range.start !== existing.range.end) {
    return { ...existing.range, text: scalarText(entryPoint, existing.style) };
  }
  if (existing !== undefined || root.kind !== 'map' || !root.block) return undefined;
  // Absent: a new first key, at the indentation the document's keys already use.
  const lineStart = source.lastIndexOf('\n', root.start - 1) + 1;
  return { start: lineStart, end: lineStart, text: `${' '.repeat(root.start - lineStart)}entry_point: ${scalarText(entryPoint, SCALAR_STYLE.PLAIN)}\n` };
}

function textEdits(source: string, root: SourceNode, plan: Plan, entryPoint: string | undefined): TextEdit[] | undefined {
  const edits = referenceEdits(root, plan);
  if (edits === undefined || entryPoint === undefined) return edits;
  const entry = entryPointEdit(source, root, entryPoint);
  return entry === undefined ? undefined : [...edits, entry];
}

function applyEdits(source: string, edits: readonly TextEdit[]): string {
  const ordered = [...edits].sort((left, right) => left.start - right.start);
  let out = '';
  let cursor = 0;
  for (const edit of ordered) {
    if (edit.start < cursor) return source;
    out += source.slice(cursor, edit.start) + edit.text;
    cursor = edit.end;
  }
  return out + source.slice(cursor);
}

/* ── Verification ──────────────────────────────────────────────────────── */

/** Key-order-insensitive identity of a loaded value. */
function canonical(value: unknown): string {
  if (Array.isArray(value)) return `[${value.map(canonical).join(',')}]`;
  if (isRecord(value)) {
    return `{${Object.keys(value)
      .sort()
      .map((key) => `${JSON.stringify(key)}:${canonical(value[key])}`)
      .join(',')}}`;
  }
  return JSON.stringify(value) ?? 'undefined';
}

interface Parsed {
  readonly root: SourceNode;
  readonly document: Rec;
}

function parsePipeline(source: string): Parsed | undefined {
  try {
    const roots = buildSourceTrees(source, parseEvents(source, {}));
    const loaded: unknown = normalizePipelineNodeIdentifiers(load(source));
    if (roots.length !== 1 || roots[0] === undefined || !isRecord(loaded) || !Array.isArray(loaded['nodes'])) return undefined;
    return { root: roots[0], document: loaded };
  } catch {
    return undefined;
  }
}

/** The state declaration order is part of the pipeline (the runtime reads it); the loaded value does not keep it for integer-like keys. */
const stateOrder = (root: SourceNode): string => JSON.stringify(sourceKeys(sourceView.field(root, 'state')));

function verifies(candidate: string, expected: Rec, original: Parsed): boolean {
  const parsed = parsePipeline(candidate);
  return parsed !== undefined && canonical(parsed.document) === canonical(expected) && stateOrder(parsed.root) === stateOrder(original.root);
}

function convertedText(source: string, parsed: Parsed, plan: Plan, entryPoint: string | undefined, expected: Rec): string | undefined {
  const edits = textEdits(source, parsed.root, plan, entryPoint);
  const edited = edits === undefined ? undefined : applyEdits(source, edits);
  if (edited !== undefined && verifies(edited, expected, parsed)) return edited;
  const written = dump(expected, { lineWidth: -1 });
  return verifies(written, expected, parsed) ? written : undefined;
}

function changesOf(plan: Plan, references: number, entryPoint: string | undefined): LegacyPipelineChange[] {
  const changes: LegacyPipelineChange[] = plan.renames.map(({ from, to }) => ({ kind: 'renamed', from, to }));
  if (references > 0) changes.push({ kind: 'referencesUpdated', count: references });
  if (entryPoint !== undefined) changes.push({ kind: 'entryPointAdded', to: entryPoint });
  return changes;
}

/** Converts the pipeline YAML `source` from the legacy format. See the module comment for what changes and what refuses. */
export function convertLegacyPipelineYaml(source: string): LegacyPipelineConversion {
  const parsed = parsePipeline(source);
  if (parsed === undefined) return { status: 'notPipeline' };
  const warnings = reservedStateWarnings(parsed.document);
  const plan = planRenames(parsed.document);
  if ('kind' in plan) return { status: 'refused', refusal: plan, warnings };
  const entryPoint = missingEntryPoint(parsed.document, plan);
  const { value, references } = convertValue(parsed.document, plan, entryPoint);
  if (plan.renames.length === 0 && references === 0 && entryPoint === undefined) return { status: 'unchanged', warnings };
  const yaml = convertedText(source, parsed, plan, entryPoint, value);
  if (yaml === undefined) return { status: 'refused', refusal: { kind: 'unverifiable' }, warnings };
  return { status: 'converted', yaml, changes: changesOf(plan, references, entryPoint), warnings };
}
