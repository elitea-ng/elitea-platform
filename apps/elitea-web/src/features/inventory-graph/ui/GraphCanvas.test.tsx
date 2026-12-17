/**
 * The canvas component (#3972), with Cytoscape replaced by a fake: jsdom has
 * no canvas, and what this component owns is the wiring — create once,
 * destroy on unmount, draw the explored graph, lay out only when nodes were
 * added, report node clicks, offer the keyboard zoom, and say so when the
 * library could not load. Cytoscape is replaced at the library boundary
 * (`lib/__mocks__/cytoscape.mock.ts`).
 */
import { cytoscapeDouble } from '../lib/__mocks__/cytoscape.mock';

import { createRef } from 'react';
import { act, fireEvent, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import type { InventoryEntity } from '@/entities/inventory';

import type { FakeCore } from '../__tests__/fakeCytoscape';
import { renderWithProviders } from '../__tests__/testUtils';
import { EMPTY_EXPLORED_GRAPH, type ExploredGraph } from '../lib/exploredGraph';
import { GraphCanvas, type GraphCanvasHandle } from './GraphCanvas';

const created = cytoscapeDouble.created;

afterEach(() => {
  cytoscapeDouble.reset();
});

function node(id: string): InventoryEntity {
  return { id, name: id, type: 'class', layer: 'code', sourceToolkit: 'code', filePath: '' };
}

function graphOf(ids: readonly string[]): ExploredGraph {
  return { ...EMPTY_EXPLORED_GRAPH, nodes: ids.map(node) };
}

function show(graph: ExploredGraph, overrides: Partial<React.ComponentProps<typeof GraphCanvas>> = {}) {
  const props = {
    graph,
    layerOrder: ['code'] as readonly string[],
    selectedId: null,
    layout: 'fcose' as const,
    focus: null,
    describedBy: 'status',
    onSelect: vi.fn(),
    onExpand: vi.fn(),
    onContextMenu: vi.fn(),
    ...overrides,
  };
  const view = renderWithProviders(<GraphCanvas {...props} />);
  return { ...view, props };
}

/**
 * The instance once it has DRAWN the graph: every node `ids` names is on it.
 *
 * `data-ready` is not enough. It flips when the instance exists (its events
 * are bound by then), but the nodes, the first layout and the stylesheet come
 * in the passive effects after that commit. A busy runner's Scheduler yields
 * between the two, `waitFor`'s MutationObserver sees `data-ready` first, and a
 * tap on node `a` then finds no node `a` (issue 4025).
 */
async function ready(ids: readonly string[]): Promise<FakeCore> {
  await waitFor(() => {
    expect(screen.getByTestId('inventory-graph-canvas')).toHaveAttribute('data-ready', 'true');
    expect([...(created[0]?.elementsById.keys() ?? [])]).toEqual(expect.arrayContaining([...ids]));
  });
  const core = created[0];
  if (core === undefined) throw new Error('no instance');
  return core;
}

describe('GraphCanvas', () => {
  it('is a labelled, focusable region described by the status line', () => {
    show(EMPTY_EXPLORED_GRAPH);
    const canvas = screen.getByTestId('inventory-graph-canvas');
    expect(canvas).toHaveAttribute('role', 'application');
    expect(canvas).toHaveAttribute('tabindex', '0');
    expect(canvas).toHaveAccessibleName('Knowledge graph canvas');
    expect(canvas).toHaveAttribute('aria-describedby', 'status');
  });

  it('draws the graph, lays it out, and clears the overlay when the layout settles', async () => {
    show(graphOf(['a', 'b']));
    const core = await ready(['a', 'b']);
    expect([...core.elementsById.keys()].sort()).toEqual(['a', 'b']);
    expect(core.layouts[0]?.options).toMatchObject({ name: 'fcose', randomize: true });
    expect(await screen.findByTestId('inventory-graph-laying-out')).toHaveTextContent('Calculating layout');
    act(() => {
      core.layouts[0]?.settle();
    });
    expect(screen.queryByTestId('inventory-graph-laying-out')).not.toBeInTheDocument();
  });

  it('lays out again only when nodes were added, keeping positions', async () => {
    const view = show(graphOf(['a']));
    const core = await ready(['a']);
    act(() => {
      core.layouts[0]?.settle();
    });
    view.rerender(<GraphCanvas {...view.props} graph={graphOf(['a'])} selectedId="a" />);
    expect(core.layouts).toHaveLength(1);
    view.rerender(<GraphCanvas {...view.props} graph={graphOf(['a', 'b'])} />);
    expect(core.layouts).toHaveLength(2);
    expect(core.layouts[1]?.options).toMatchObject({ randomize: false });
  });

  it('draws a graph whose layout ends inside run(), as a non-animated layout does (issue 3972 regression)', async () => {
    // A first load with no prior layout: Cytoscape fires `layoutstop` before
    // `run()` returns. The callback read the run's handle before it was
    // assigned, threw "Cannot access … before initialization" in the built
    // bundle, and the error boundary took down the whole workspace (the
    // canvas and the Ask panel with it).
    cytoscapeDouble.settleOnRun = true;
    show(graphOf(['a', 'b']));
    const core = await ready(['a', 'b']);
    expect(core.layouts).toHaveLength(1);
    expect(screen.queryByTestId('inventory-graph-laying-out')).not.toBeInTheDocument();
    expect([...core.elementsById.keys()].sort()).toEqual(['a', 'b']);
  });

  it('clears the overlay when a running layout ends, though the graph changed meanwhile without new nodes (issue 3972 review)', async () => {
    const view = show(graphOf(['a', 'b']));
    const core = await ready(['a', 'b']);
    expect(await screen.findByTestId('inventory-graph-laying-out')).toBeInTheDocument();
    // A highlight fading or a node hidden: a new graph object, no new node.
    view.rerender(<GraphCanvas {...view.props} graph={graphOf(['a', 'b'])} />);
    expect(core.layouts).toHaveLength(1);
    expect(core.layouts[0]?.stopped).toBe(false);
    act(() => {
      core.layouts[0]?.settle();
    });
    expect(screen.queryByTestId('inventory-graph-laying-out')).not.toBeInTheDocument();
  });

  it('stops the layout it replaces, and the one running when it unmounts', async () => {
    const ref = createRef<GraphCanvasHandle>();
    const view = show(graphOf(['a']), { ref });
    const core = await ready(['a']);
    act(() => {
      ref.current?.relayout();
    });
    expect(core.layouts[0]?.stopped).toBe(true);
    expect(core.layouts[1]?.stopped).toBe(false);
    view.unmount();
    expect(core.layouts[1]?.stopped).toBe(true);
  });

  it('reports a tapped node, a tapped background, a double tap and a context menu', async () => {
    const { props } = show(graphOf(['a']));
    const core = await ready(['a']);
    core.emit('tap', 'a');
    expect(props.onSelect).toHaveBeenLastCalledWith('a');
    core.emit('tap', null);
    expect(props.onSelect).toHaveBeenLastCalledWith(null);
    core.emit('dbltap', 'a');
    expect(props.onExpand).toHaveBeenCalledWith('a');
    core.emit('cxttap', 'a', { x: 5, y: 6 });
    expect(props.onContextMenu).toHaveBeenCalledWith('a', 5, 6);
  });

  it('mirrors the selection onto the instance', async () => {
    const view = show(graphOf(['a', 'b']));
    const core = await ready(['a', 'b']);
    view.rerender(<GraphCanvas {...view.props} selectedId="b" />);
    expect(core.elementsById.get('b')?.selectedFlag).toBe(true);
    expect(core.elementsById.get('a')?.selectedFlag).toBe(false);
  });

  it('paints with a stylesheet whose layer blocks follow the layer order, and repaints when it changes', async () => {
    const view = show(graphOf(['a']));
    const core = await ready(['a']);
    const layerSelectors = () =>
      ((core.styleSheet ?? []) as { selector: string }[]).map((block) => block.selector).filter((selector) => selector.startsWith('node[layer'));
    await waitFor(() => {
      expect(layerSelectors()).toEqual(['node[layer = "code"]']);
    });
    view.rerender(<GraphCanvas {...view.props} layerOrder={['application', 'domain']} />);
    await waitFor(() => {
      expect(layerSelectors()).toEqual(['node[layer = "application"]', 'node[layer = "domain"]']);
    });
  });

  it('zooms and fits from the keyboard', async () => {
    show(graphOf(['a']));
    const core = await ready(['a']);
    const canvas = screen.getByTestId('inventory-graph-canvas');
    fireEvent.keyDown(canvas, { key: '+' });
    expect(core.zoomLevel).toBeGreaterThan(1);
    fireEvent.keyDown(canvas, { key: '-' });
    fireEvent.keyDown(canvas, { key: '-' });
    expect(core.zoomLevel).toBeLessThan(1);
    fireEvent.keyDown(canvas, { key: '0' });
    expect(core.fits).toBe(1);
  });

  it('offers fit, zoom, centre and export through its handle', async () => {
    const ref = createRef<GraphCanvasHandle>();
    show(graphOf(['a']), { ref });
    const core = await ready(['a']);
    act(() => {
      ref.current?.fit();
      ref.current?.zoomIn();
      ref.current?.center('a');
      ref.current?.center('missing');
    });
    expect(core.fits).toBe(1);
    expect(core.zoomLevel).toBeGreaterThan(1);
    expect(core.animations.length + core.centred.length).toBe(1);
    expect(ref.current?.exportPng()).toBeInstanceOf(Blob);
  });

  it('destroys the instance on unmount', async () => {
    const view = show(graphOf(['a']));
    const core = await ready(['a']);
    view.unmount();
    expect(core.destroyed).toBe(true);
  });

  it('says the canvas could not load instead of an empty box', async () => {
    cytoscapeDouble.failCreate = true;
    show(graphOf(['a']));
    expect(await screen.findByTestId('inventory-graph-canvas-failed')).toHaveTextContent(/could not be loaded/);
  });
});
