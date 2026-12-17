/**
 * How an entity is drawn: its FILL from its layer, its SHAPE from its type
 * (#3972, owner decision on #3968).
 *
 * NOT THE LEGACY'S SIXTY COLOURS. The legacy canvas gave every entity type a
 * hard-coded colour, so a graph of thirty types was thirty hues no legend
 * could hold and no theme could re-colour. Here the four layers take the four
 * brand chart series (`libs/ts/client-core/src/brand/tokens.json`, `chart`),
 * an unknown layer the muted text colour, and the type is read from the
 * shape — six families, each one table row, so the legend and the canvas
 * cannot disagree.
 *
 * COLOUR IS NEVER THE ONLY CUE (WCAG 1.4.1): the shape, the label and the
 * legend carry the same facts.
 */

/** Which chart series a layer takes, or null for a layer outside the four. */
export type LayerSlot = 0 | 1 | 2 | 3;

const LAYER_SLOTS: Readonly<Record<string, LayerSlot>> = {
  code: 0,
  service: 1,
  data: 2,
  product: 3,
  domain: 3,
};

/** The four layer groups the legend names, in series order. */
export const LAYER_GROUPS: readonly { readonly slot: LayerSlot; readonly layers: readonly string[] }[] = [
  { slot: 0, layers: ['code'] },
  { slot: 1, layers: ['service'] },
  { slot: 2, layers: ['data'] },
  { slot: 3, layers: ['product', 'domain'] },
];

/** The series a layer takes, or null when it is none of the four. */
export function layerSlot(layer: string): LayerSlot | null {
  return LAYER_SLOTS[layer.trim().toLowerCase()] ?? null;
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
