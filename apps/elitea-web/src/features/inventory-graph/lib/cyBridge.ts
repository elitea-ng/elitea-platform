/**
 * Everything the canvas does to a Cytoscape instance, as plain functions over
 * it — so the rules are tested against a stub instance, without a canvas
 * (jsdom has none).
 *
 * The canvas component owns the instance and its lifecycle; this module owns
 * what is drawn: which elements, which classes, which layout.
 */
import type { Core, ElementDefinition, LayoutOptions } from 'cytoscape';

import { edgeKey, type ExploredGraph } from './exploredGraph';
import { normaliseLayer, shapeFamily } from './graphEncoding';
import type { StyleBlock } from './graphStyle';

/** The layouts the toolbar offers. */
export type GraphLayoutName = 'fcose' | 'concentric' | 'breadthfirst';

export const GRAPH_LAYOUTS: readonly GraphLayoutName[] = ['fcose', 'concentric', 'breadthfirst'];

/** Edge labels show from this zoom up (or on hover). */
const EDGE_LABEL_ZOOM = 0.8;

/** How long fcose may take before the canvas falls back to a grid. */
const LAYOUT_TIMEOUT_MS = 5000;

/** The graph as Cytoscape element definitions. */
export function toElements(graph: ExploredGraph): ElementDefinition[] {
  const nodes: ElementDefinition[] = graph.nodes.map((node) => ({
    group: 'nodes',
    data: {
      id: node.id,
      label: node.name,
      type: node.type,
      // Normalised, as the stylesheet's layer selectors name it.
      layer: normaliseLayer(node.layer),
      shape: shapeFamily(node.type).shape,
    },
  }));
  const edges: ElementDefinition[] = graph.edges.map((edge) => ({
    group: 'edges',
    data: { id: edgeKey(edge), source: edge.source, target: edge.target, label: edge.type },
  }));
  return [...nodes, ...edges];
}

/**
 * Make the instance hold exactly `graph`: remove what left it, add what is
 * new, keep the rest where it is (so an expansion does not move what the user
 * already placed). Answers how many nodes were added.
 */
export function syncElements(cy: Core, graph: ExploredGraph): number {
  const wanted = toElements(graph);
  const wantedIds = new Set(wanted.map((element) => String(element.data.id)));
  cy.batch(() => {
    cy.elements().forEach((element) => {
      if (!wantedIds.has(element.id())) element.remove();
    });
  });
  const missing = wanted.filter((element) => cy.getElementById(String(element.data.id)).empty());
  if (missing.length > 0) cy.add(missing);
  return missing.filter((element) => element.group === 'nodes').length;
}

/** Mirror the selection and the highlight set onto the elements. */
export function applyState(cy: Core, selectedId: string | null, highlighted: ReadonlySet<string>): void {
  cy.batch(() => {
    cy.nodes().forEach((node) => {
      const id = node.id();
      if (id === selectedId) node.select();
      else node.unselect();
      if (highlighted.has(id)) node.addClass('highlighted');
      else node.removeClass('highlighted');
    });
    // Dim everything else while a highlight is shown, so the ring reads.
    const dim = highlighted.size > 0;
    cy.elements().forEach((element) => {
      // A node is lit by its own id, an edge by either end.
      const lit =
        highlighted.has(element.id()) ||
        highlighted.has(String(element.data('source'))) ||
        highlighted.has(String(element.data('target')));
      if (dim && !lit) element.addClass('dimmed');
      else element.removeClass('dimmed');
    });
  });
}

/** Apply a stylesheet built from resolved tokens. */
export function applyStyle(cy: Core, stylesheet: readonly StyleBlock[]): void {
  cy.style(stylesheet.map((block) => ({ selector: block.selector, style: { ...block.style } })));
}

/** Show edge labels from `EDGE_LABEL_ZOOM` up. */
export function updateEdgeLabels(cy: Core): void {
  const show = cy.zoom() >= EDGE_LABEL_ZOOM;
  cy.batch(() => {
    cy.edges().forEach((edge) => {
      if (show) edge.addClass('labelled');
      else edge.removeClass('labelled');
    });
  });
}

/** The options for one layout run. `fresh` lays every node out from scratch. */
export function layoutOptions(name: GraphLayoutName, animate: boolean, fresh: boolean): LayoutOptions {
  if (name === 'fcose') {
    return {
      name: 'fcose',
      animate,
      randomize: fresh,
      fit: true,
      padding: 24,
      nodeDimensionsIncludeLabels: true,
    } as LayoutOptions;
  }
  if (name === 'concentric') {
    return { name: 'concentric', animate, fit: true, padding: 24, minNodeSpacing: 16 };
  }
  return { name: 'breadthfirst', animate, fit: true, padding: 24, directed: true, spacingFactor: 1.2 };
}

/**
 * Run a layout. If it has not finished after `LAYOUT_TIMEOUT_MS`, stop it
 * and fall back to a grid, then fit. `onDone(fellBack)` is called once.
 * Answers a function that abandons the run (for an unmount).
 */
export function runLayout(
  cy: Core,
  options: LayoutOptions,
  onDone: (fellBack: boolean) => void,
  timeoutMs: number = LAYOUT_TIMEOUT_MS,
): () => void {
  let settled = false;
  const layout = cy.layout(options);
  const timer = setTimeout(() => {
    if (settled) return;
    settled = true;
    layout.stop();
    cy.layout({ name: 'grid', fit: true, animate: false }).run();
    cy.fit();
    onDone(true);
  }, timeoutMs);
  layout.one('layoutstop', () => {
    if (settled) return;
    settled = true;
    clearTimeout(timer);
    onDone(false);
  });
  layout.run();
  // Cancel: stop the layout and its fallback. `onDone` is not called — the
  // caller cancels because it starts another layout or goes away.
  return () => {
    if (settled) return;
    settled = true;
    clearTimeout(timer);
    layout.stop();
  };
}
