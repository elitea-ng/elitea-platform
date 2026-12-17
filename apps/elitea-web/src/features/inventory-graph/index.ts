/**
 * Public API — spec §3.3: named exports only, curated (§3.5 budget: ≤20).
 *
 * The graph canvas of an Inventory toolkit (#3972): the explored-graph model
 * and the controls around the canvas. The library (Cytoscape + fcose) is
 * loaded only by `GraphCanvas`, so nothing here pulls it into a chunk that
 * renders no canvas.
 */
export { GRAPH_LIMITS, type ExploredGraph } from './lib/exploredGraph';
export { type GraphLayoutName } from './lib/cyBridge';
export { rankLayers } from './lib/graphEncoding';
export {
  EMPTY_GRAPH_SCOPE,
  useGraphExplorer,
  type GraphExplorer,
  type GraphOrigin,
  type GraphScope,
} from './model/useGraphExplorer';
export { GraphCanvas, type GraphCanvasHandle } from './ui/GraphCanvas';
export { GraphToolbar } from './ui/GraphToolbar';
export { GraphStatusLine } from './ui/GraphStatusLine';
export { GraphLegend } from './ui/GraphLegend';
export { GraphNodeList } from './ui/GraphNodeList';
export { GraphContextMenu, type GraphMenuAnchor } from './ui/GraphContextMenu';
export { GraphFiltersPanel } from './ui/GraphFiltersPanel';
