/**
 * The two views the legacy-YAML conversion (`./legacyPipelineYaml.ts`) walks
 * a pipeline through, and the ONE list of places a pipeline names a node.
 *
 * - The source view is a small tree built from js-yaml's parser events. Its
 *   scalars keep their offsets in the text, so a rename can rewrite exactly
 *   those characters and leave every comment and blank line where it was.
 * - The value view is the loaded document, the same value the runtime reads.
 *
 * Both go through `walkNodeReferences`, so the text edits and the value the
 * conversion verifies them against can never disagree about where a node id
 * is. The places are the Rust compiler's own identifier positions
 * (`services/elitea-worker-rust/src/agents/graph/compiler.rs`,
 * `PipelineIdentifierField`), plus the legacy inline `condition` and
 * `decision` blocks the web normalizer (`./pipelineNodeIdentifiers.ts`)
 * already reads.
 */
import { COLLECTION_STYLE, EVENT_ID, SCALAR_STYLE, getScalarValue, load } from 'js-yaml';
import type { Event, ScalarEvent } from 'js-yaml';

type Rec = Record<string, unknown>;

const isRecord = (value: unknown): value is Rec => value !== null && typeof value === 'object' && !Array.isArray(value);

interface Positioned {
  readonly start: number;
  readonly end: number;
}

export type SourceNode =
  | { readonly kind: 'scalar'; readonly value: unknown; readonly text: string; readonly style: number; readonly anchored: boolean; readonly range: Positioned | undefined }
  | { readonly kind: 'alias' }
  | { readonly kind: 'seq'; readonly items: SourceNode[] }
  | { readonly kind: 'map'; readonly start: number; readonly block: boolean; readonly pairs: [SourceNode, SourceNode][] };

/** A plain scalar's value as the core schema reads it (`1` is a number); a quoted one is its text. */
function plainValue(text: string): unknown {
  // An empty plain scalar (`entry_point:`) is null, which `load('')` does not say.
  if (text === '') return null;
  try {
    return load(text);
  } catch {
    return text;
  }
}

function scalarNode(source: string, event: ScalarEvent): SourceNode {
  const text = getScalarValue(source, event);
  const quoted = event.style === SCALAR_STYLE.SINGLE_QUOTED || event.style === SCALAR_STYLE.DOUBLE_QUOTED;
  const block = event.style === SCALAR_STYLE.LITERAL_BLOCK || event.style === SCALAR_STYLE.FOLDED_BLOCK;
  const tagged = event.tagStart !== -1;
  return {
    kind: 'scalar',
    value: quoted || block || tagged ? text : plainValue(text),
    text,
    style: event.style,
    anchored: event.anchorStart !== -1,
    // A block scalar's characters are not one token: it is never rewritten in place.
    range: block ? undefined : quoted ? { start: event.valueStart - 1, end: event.valueEnd + 1 } : { start: event.valueStart, end: event.valueEnd },
  };
}

type Container = Extract<SourceNode, { kind: 'seq' } | { kind: 'map' }>;

interface Frame {
  readonly node: Container;
  pendingKey: SourceNode | undefined;
}

function attach(stack: Frame[], roots: SourceNode[], node: SourceNode): void {
  const top = stack.at(-1);
  if (top === undefined) {
    roots.push(node);
    return;
  }
  if (top.node.kind === 'seq') {
    top.node.items.push(node);
    return;
  }
  if (top.pendingKey === undefined) {
    top.pendingKey = node;
    return;
  }
  top.node.pairs.push([top.pendingKey, node]);
  top.pendingKey = undefined;
}

/** The documents of `source` as source trees. The parser has already accepted `events`. */
export function buildSourceTrees(source: string, events: readonly Event[]): SourceNode[] {
  const roots: SourceNode[] = [];
  const stack: Frame[] = [];
  for (const event of events) {
    if (event.type === EVENT_ID.SCALAR) attach(stack, roots, scalarNode(source, event));
    else if (event.type === EVENT_ID.ALIAS) attach(stack, roots, { kind: 'alias' });
    else if (event.type === EVENT_ID.SEQUENCE || event.type === EVENT_ID.MAPPING) {
      const node: Container =
        event.type === EVENT_ID.SEQUENCE ? { kind: 'seq', items: [] } : { kind: 'map', start: event.start, block: event.style === COLLECTION_STYLE.BLOCK, pairs: [] };
      attach(stack, roots, node);
      stack.push({ node, pendingKey: undefined });
    } else if (event.type === EVENT_ID.POP) stack.pop();
  }
  return roots;
}

/** How the walker reads one view. `N` is a source node or a value slot. */
export interface TreeView<N> {
  readonly field: (node: N, key: string) => N | undefined;
  readonly items: (node: N) => readonly N[];
  readonly values: (node: N) => readonly N[];
  /** A scalar's value; `undefined` for a container or an alias. */
  readonly scalar: (node: N) => unknown;
}

export const sourceView: TreeView<SourceNode> = {
  field: (node, key) => (node.kind === 'map' ? node.pairs.find(([name]) => name.kind === 'scalar' && name.value === key)?.[1] : undefined),
  items: (node) => (node.kind === 'seq' ? node.items : []),
  values: (node) => (node.kind === 'map' ? node.pairs.map(([, value]) => value) : []),
  scalar: (node) => (node.kind === 'scalar' ? node.value : undefined),
};

/** A place in the loaded document that can be read and replaced. */
export interface ValueSlot {
  readonly value: unknown;
  readonly set: (next: unknown) => void;
}

export const valueView: TreeView<ValueSlot> = {
  field: (slot, key) => {
    const record = slot.value;
    if (!isRecord(record) || !Object.hasOwn(record, key)) return undefined;
    return { value: record[key], set: (next) => (record[key] = next) };
  },
  items: (slot) => {
    if (!Array.isArray(slot.value)) return [];
    const list: unknown[] = slot.value;
    return list.map((value, index) => ({ value, set: (next: unknown) => (list[index] = next) }));
  },
  values: (slot) => {
    const record = slot.value;
    return isRecord(record) ? Object.keys(record).map((key) => ({ value: record[key], set: (next: unknown) => (record[key] = next) })) : [];
  },
  scalar: (slot) => (slot.value !== null && typeof slot.value === 'object' ? undefined : slot.value),
};

/** `id` is a node's own id; `reference` is any place that names a node (a route target, the entry point, a pause). */
type ReferenceRole = 'id' | 'reference';

type Visit<N> = (node: N, role: ReferenceRole) => void;

function visitField<N>(view: TreeView<N>, node: N, key: string, visit: Visit<N>): void {
  const child = view.field(node, key);
  if (child !== undefined) visit(child, 'reference');
}

function visitList<N>(view: TreeView<N>, node: N | undefined, visit: Visit<N>): void {
  if (node === undefined) return;
  for (const item of view.items(node)) {
    // A legacy conditional output may be `{ node: <id> }` rather than the bare id.
    const named = view.field(item, 'node');
    visit(named ?? item, 'reference');
  }
}

/** The legacy inline `condition:` / `decision:` blocks a node could carry before Router and Decision nodes existed. */
function visitInlineBlocks<N>(view: TreeView<N>, node: N, visit: Visit<N>): void {
  const condition = view.field(node, 'condition');
  if (condition !== undefined && view.scalar(condition) === undefined) {
    visitList(view, view.field(condition, 'conditional_outputs'), visit);
    visitField(view, condition, 'default_output', visit);
  }
  const decision = view.field(node, 'decision');
  if (decision !== undefined) {
    visitList(view, view.field(decision, 'nodes'), visit);
    visitField(view, decision, 'default_output', visit);
  }
}

/** The family-owned positions (`compiler.rs` `normalize_family_identifiers`). */
function visitFamily<N>(view: TreeView<N>, node: N, visit: Visit<N>): void {
  const typeNode = view.field(node, 'type');
  const type = typeNode === undefined ? undefined : view.scalar(typeNode);
  if (type === 'decision') visitList(view, view.field(node, 'nodes'), visit);
  if (type === 'router') visitList(view, view.field(node, 'routes'), visit);
  if (type === 'hitl') {
    const routes = view.field(node, 'routes');
    for (const target of routes === undefined ? [] : view.values(routes)) visit(target, 'reference');
  }
  if (type === 'map') visitField(view, node, 'worker', visit);
  if (type === 'parallel') {
    const branches = view.field(node, 'branches');
    for (const branch of branches === undefined ? [] : view.items(branches)) visitField(view, branch, 'node', visit);
  }
}

function visitNode<N>(view: TreeView<N>, node: N, visit: Visit<N>): void {
  const id = view.field(node, 'id');
  if (id !== undefined) visit(id, 'id');
  visitField(view, node, 'transition', visit);
  visitField(view, node, 'default_output', visit);
  const settings = view.field(node, 'settings');
  if (settings !== undefined) visitField(view, settings, 'error_transition', visit);
  const recovery = view.field(node, 'recovery');
  const onFailure = recovery === undefined ? undefined : view.field(recovery, 'on_failure');
  if (onFailure !== undefined) visitField(view, onFailure, 'route', visit);
  visitInlineBlocks(view, node, visit);
  visitFamily(view, node, visit);
}

/** Calls `visit` on every place the pipeline document `root` names a node, in document order. */
export function walkNodeReferences<N>(view: TreeView<N>, root: N, visit: Visit<N>): void {
  visitField(view, root, 'entry_point', visit);
  visitList(view, view.field(root, 'interrupt_before'), visit);
  visitList(view, view.field(root, 'interrupt_after'), visit);
  const nodes = view.field(root, 'nodes');
  for (const node of nodes === undefined ? [] : view.items(nodes)) visitNode(view, node, visit);
}

/** The keys of a source mapping, in the order the text declares them. */
export function sourceKeys(node: SourceNode | undefined): readonly unknown[] {
  return node?.kind === 'map' ? node.pairs.map(([key]) => (key.kind === 'scalar' ? key.value : undefined)) : [];
}
