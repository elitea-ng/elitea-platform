/**
 * How an entity is drawn: its FILL from its layer, its SHAPE from its type
 * (#3972, owner decision on #3968).
 *
 * NOT THE LEGACY'S SIXTY COLOURS. The legacy canvas gave every entity type a
 * hard-coded colour, so a graph of thirty types was thirty hues no legend
 * could hold and no theme could re-colour. Here the layers take the theme's
 * categorical colours and the type is read from the shape — six families,
 * each one table row, so the legend and the canvas cannot disagree.
 *
 * THE LAYERS ARE THE GRAPH'S OWN, NOT A FIXED LIST. The engine names a layer
 * from its type table (`libs/rust/inventory-core/src/graph.rs`: code,
 * service, data, product, domain, documentation, configuration, testing,
 * tooling, knowledge, structure), and an extractor may write any other
 * (`application`, `infrastructure`). A fixed list matched almost none of a
 * real graph's layers and drew every node in the "other" grey. So the
 * colours go to the layers the graph holds, most entities first
 * (`get_stats`'s layer counts), and only a layer past the palette's size is
 * "other".
 *
 * COLOUR IS NEVER THE ONLY CUE (WCAG 1.4.1): the shape, the label and the
 * legend carry the same facts, and "other" is drawn hollow rather than in a
 * grey a series colour could equal.
 */

/** How many layers take a colour of their own: the size of the categorical set. */
export const LAYER_PALETTE_SIZE = 4;

/** A layer as the canvas compares it: trimmed, lower case. */
export function normaliseLayer(layer: string): string {
  return layer.trim().toLowerCase();
}

/**
 * Every layer, in colour order: the graph's layers by entity count (most
 * first), ties by name, then any layer on the canvas the counts do not name
 * (counts not read yet, or a graph that changed), by name. The first
 * `LAYER_PALETTE_SIZE` take the palette in this order.
 *
 * Stable for one graph: the counts are the whole graph's, so expanding the
 * canvas never moves a layer to another colour.
 */
export function rankLayers(
  graphLayers: readonly { readonly name: string; readonly count: number }[],
  canvasLayers: readonly string[],
): readonly string[] {
  const counted = new Map<string, number>();
  for (const entry of graphLayers) {
    const name = normaliseLayer(entry.name);
    if (name !== '') counted.set(name, (counted.get(name) ?? 0) + entry.count);
  }
  const ranked = [...counted.entries()]
    .sort(([nameA, countA], [nameB, countB]) => countB - countA || nameA.localeCompare(nameB))
    .map(([name]) => name);
  const extra = [...new Set(canvasLayers.map(normaliseLayer))]
    .filter((name) => name !== '' && !counted.has(name))
    .sort((nameA, nameB) => nameA.localeCompare(nameB));
  return [...ranked, ...extra];
}

/** The palette index a layer takes in `order`, or null when it is "other". */
export function layerIndex(order: readonly string[], layer: string): number | null {
  const index = order.indexOf(normaliseLayer(layer));
  return index === -1 || index >= LAYER_PALETTE_SIZE ? null : index;
}

/** A Cytoscape node shape this module uses. */
export type NodeShape = 'ellipse' | 'round-rectangle' | 'diamond' | 'barrel' | 'hexagon' | 'tag' | 'octagon';

/** One type family: its shape and the entity types it covers. */
export interface ShapeFamily {
  readonly family: 'symbol' | 'file' | 'service' | 'data' | 'product' | 'knowledge' | 'other';
  readonly shape: NodeShape;
  readonly types: readonly string[];
}

/** THE table. The legend renders it; `shapeFamily` reads it. */
export const SHAPE_FAMILIES: readonly ShapeFamily[] = [
  {
    family: 'symbol',
    shape: 'ellipse',
    types: ['class', 'function', 'method', 'interface', 'struct', 'enum', 'trait', 'variable', 'constant', 'type'],
  },
  { family: 'file', shape: 'round-rectangle', types: ['file', 'module', 'package', 'namespace', 'directory', 'folder'] },
  { family: 'service', shape: 'diamond', types: ['service', 'api', 'endpoint', 'route', 'microservice', 'controller'] },
  { family: 'data', shape: 'barrel', types: ['table', 'schema', 'topic', 'database', 'queue', 'collection', 'column'] },
  { family: 'product', shape: 'hexagon', types: ['product', 'domain', 'feature', 'capability', 'epic', 'requirement'] },
  {
    family: 'knowledge',
    shape: 'tag',
    types: ['document', 'documentation', 'knowledge', 'doc', 'page', 'guide', 'concept', 'decision'],
  },
];

/** Every type no family names: the legend's last entry. */
export const OTHER_FAMILY: ShapeFamily = { family: 'other', shape: 'octagon', types: [] };

/**
 * The family an entity type belongs to: an exact match first, then any word
 * of a compound type (`api_endpoint`, `DataTable`) — so a type the table
 * does not list by name still lands in its family.
 */
export function shapeFamily(type: string): ShapeFamily {
  const lowered = type.trim().toLowerCase();
  const exact = SHAPE_FAMILIES.find((family) => family.types.includes(lowered));
  if (exact !== undefined) return exact;
  const words = type
    .replace(/([a-z])([A-Z])/g, '$1 $2')
    .toLowerCase()
    .split(/[^a-z]+/)
    .filter((word) => word !== '');
  return SHAPE_FAMILIES.find((family) => words.some((word) => family.types.includes(word))) ?? OTHER_FAMILY;
}
