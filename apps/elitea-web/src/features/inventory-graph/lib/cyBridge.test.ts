/**
 * Keeping a Cytoscape instance in step with the explored graph (#3972).
 *
 * An expansion must not re-lay the whole canvas: what the user already looked
 * at stays where it is, so `syncElements` removes only what left and adds
 * only what is new. A ringed node dims the rest. Edge labels show from zoom
 * 0.8 up. And a layout that runs too long falls back to a grid rather than
 * leaving a frozen tab.
 */
import { afterEach, describe, expect, it, vi } from 'vitest';

import type { InventoryEntity } from '@/entities/inventory';

import { FakeCore } from '../__tests__/fakeCytoscape';
import {
  applyState,
  applyStyle,
  layoutOptions,
  runLayout,
  syncElements,
  toElements,
  updateEdgeLabels,
} from './cyBridge';
import { EMPTY_EXPLORED_GRAPH, type ExploredGraph } from './exploredGraph';

function node(id: string, layer = 'code', type = 'class'): InventoryEntity {
  return { id, name: `Name ${id}`, type, layer, sourceToolkit: 'code', filePath: '' };
}

function graph(ids: readonly string[], edges: readonly [string, string][] = []): ExploredGraph {
  return {
    ...EMPTY_EXPLORED_GRAPH,
    nodes: ids.map((id) => node(id)),
    edges: edges.map(([source, target]) => ({ source, target, type: 'calls' })),
  };
}

afterEach(() => {
  vi.useRealTimers();
});

describe('toElements', () => {
  it('carries the label, the layer and the shape on each node', () => {
    const [element] = toElements({ ...EMPTY_EXPLORED_GRAPH, nodes: [node('a', 'service', 'endpoint')] });
    expect(element?.data).toMatchObject({ id: 'a', label: 'Name a', layer: 'service', shape: 'diamond' });
  });

  it('normalises the layer, as the stylesheet selectors name it', () => {
    const [element] = toElements({ ...EMPTY_EXPLORED_GRAPH, nodes: [node('a', ' Application ')] });
    expect(element?.data['layer']).toBe('application');
  });

  it('labels an edge with its relation', () => {
    const elements = toElements(graph(['a', 'b'], [['a', 'b']]));
    expect(elements.find((element) => element.group === 'edges')?.data).toMatchObject({
      source: 'a',
      target: 'b',
      label: 'calls',
    });
  });
});

describe('syncElements', () => {
  it('adds only what is new and removes only what left', () => {
    const cy = new FakeCore();
    expect(syncElements(cy.asCore(), graph(['a', 'b'], [['a', 'b']]))).toBe(2);
    const kept = cy.elementsById.get('a');
    expect(syncElements(cy.asCore(), graph(['a', 'c']))).toBe(1);
    expect([...cy.elementsById.keys()].sort()).toEqual(['a', 'c']);
    // The same element object: an expansion does not re-create, so does not move, a node.
    expect(cy.elementsById.get('a')).toBe(kept);
  });
});

describe('applyState', () => {
  it('selects one node and rings the highlighted, dimming the rest', () => {
    const cy = new FakeCore();
    syncElements(cy.asCore(), graph(['a', 'b', 'c'], [['a', 'b'], ['b', 'c']]));
    applyState(cy.asCore(), 'a', new Set(['b']));
    const a = cy.elementsById.get('a');
    const b = cy.elementsById.get('b');
    expect(a?.selectedFlag).toBe(true);
    expect(b?.classes.has('highlighted')).toBe(true);
    expect(b?.classes.has('dimmed')).toBe(false);
    expect(a?.classes.has('dimmed')).toBe(true);
    // An edge touching a ringed node stays lit.
    const edges = [...cy.elementsById.values()].filter((element) => !element.isNode());
    expect(edges.every((edge) => !edge.classes.has('dimmed'))).toBe(true);
  });

  it('dims nothing without a highlight', () => {
    const cy = new FakeCore();
    syncElements(cy.asCore(), graph(['a', 'b']));
    applyState(cy.asCore(), 'a', new Set(['b']));
    applyState(cy.asCore(), null, new Set());
    expect([...cy.elementsById.values()].some((element) => element.classes.has('dimmed'))).toBe(false);
    expect(cy.elementsById.get('a')?.selectedFlag).toBe(false);
  });
});

describe('applyStyle and updateEdgeLabels', () => {
  it('hands the stylesheet to Cytoscape as plain blocks', () => {
    const cy = new FakeCore();
    applyStyle(cy.asCore(), [{ selector: 'node', style: { width: 24 } }]);
    expect(cy.styleSheet).toEqual([{ selector: 'node', style: { width: 24 } }]);
  });

  it('labels edges from zoom 0.8 up', () => {
    const cy = new FakeCore();
    syncElements(cy.asCore(), graph(['a', 'b'], [['a', 'b']]));
    const edge = [...cy.elementsById.values()].find((element) => !element.isNode());
    cy.zoomLevel = 0.5;
    updateEdgeLabels(cy.asCore());
    expect(edge?.classes.has('labelled')).toBe(false);
    cy.zoomLevel = 0.8;
    updateEdgeLabels(cy.asCore());
    expect(edge?.classes.has('labelled')).toBe(true);
  });
});

describe('layoutOptions', () => {
  it('randomises fcose only on a fresh canvas, so an expansion keeps positions', () => {
    expect(layoutOptions('fcose', true, true)).toMatchObject({ name: 'fcose', randomize: true, animate: true });
    expect(layoutOptions('fcose', false, false)).toMatchObject({ randomize: false, animate: false });
  });

  it('offers concentric and hierarchical layouts', () => {
    expect(layoutOptions('concentric', false, true).name).toBe('concentric');
    expect(layoutOptions('breadthfirst', false, true)).toMatchObject({ name: 'breadthfirst', directed: true });
  });
});

describe('runLayout', () => {
  it('reports a layout that finished', () => {
    const cy = new FakeCore();
    const onDone = vi.fn();
    runLayout(cy.asCore(), layoutOptions('fcose', false, true), onDone, 1000);
    cy.layouts[0]?.settle();
    expect(onDone).toHaveBeenCalledExactlyOnceWith(false);
  });

  it('reports a layout that ended inside run(), and its cancel is then a no-op', () => {
    const cy = new FakeCore();
    cy.settleOnRun = true;
    const onDone = vi.fn();
    const cancel = runLayout(cy.asCore(), layoutOptions('fcose', false, true), onDone, 1000);
    expect(onDone).toHaveBeenCalledExactlyOnceWith(false);
    cancel();
    expect(cy.layouts[0]?.stopped).toBe(false);
  });

  it('falls back to a grid when the layout runs past its time', () => {
    vi.useFakeTimers();
    const cy = new FakeCore();
    const onDone = vi.fn();
    runLayout(cy.asCore(), layoutOptions('fcose', false, true), onDone, 1000);
    vi.advanceTimersByTime(1000);
    expect(cy.layouts[0]?.stopped).toBe(true);
    expect(cy.layouts[1]?.options.name).toBe('grid');
    expect(cy.fits).toBe(1);
    expect(onDone).toHaveBeenCalledExactlyOnceWith(true);
    // A late finish of the abandoned layout is not reported again.
    cy.layouts[0]?.settle();
    expect(onDone).toHaveBeenCalledTimes(1);
  });

  it('reports nothing once abandoned', () => {
    vi.useFakeTimers();
    const cy = new FakeCore();
    const onDone = vi.fn();
    const abandon = runLayout(cy.asCore(), layoutOptions('fcose', false, true), onDone, 1000);
    abandon();
    vi.advanceTimersByTime(2000);
    cy.layouts[0]?.settle();
    expect(onDone).not.toHaveBeenCalled();
  });
});
