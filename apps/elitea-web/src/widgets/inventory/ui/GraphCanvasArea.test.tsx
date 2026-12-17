/**
 * The canvas area (issue 3972): where the canvas's events meet the workspace.
 * Every control here is a one-line hand-off, and the defect class is the
 * hand-off going to the wrong place: a toolbar button that drives nothing, a
 * menu item that hides instead of expanding, a double-click that expands by
 * the wrong depth. Cytoscape is the recorder from `features/inventory-graph`.
 */
import { cytoscapeDouble } from '@/features/inventory-graph/lib/__mocks__/cytoscape.mock';

import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';

import type { InventoryEntity } from '@/entities/inventory';
import type { FakeCore } from '@/features/inventory-graph/__tests__/fakeCytoscape';
import { EMPTY_EXPLORED_GRAPH, type ExploredGraph } from '@/features/inventory-graph/lib/exploredGraph';
import type { GraphExplorer } from '@/features/inventory-graph';

import { renderWithProviders } from '../__tests__/testUtils';
import { GraphCanvasArea } from './GraphCanvasArea';

afterEach(() => {
  cytoscapeDouble.reset();
  vi.restoreAllMocks();
});

function node(id: string): InventoryEntity {
  return { id, name: id, type: 'class', layer: 'application', sourceToolkit: 'code', filePath: '' };
}

function explorerOf(graph: Partial<ExploredGraph>, overrides: Partial<GraphExplorer> = {}): GraphExplorer {
  return {
    graph: { ...EMPTY_EXPLORED_GRAPH, ...graph },
    pending: false,
    error: null,
    lastMs: null,
    focus: null,
    scope: { types: [], layers: [], relations: [], source: '' },
    relations: [],
    setScope: vi.fn(),
    expand: vi.fn(),
    showEntities: vi.fn(),
    hide: vi.fn(),
    clear: vi.fn(),
    refresh: vi.fn(),
    ...overrides,
  };
}

function show(explorer: GraphExplorer) {
  const actions = { onSelect: vi.fn(), onAsk: vi.fn(), onOpenInList: vi.fn() };
  renderWithProviders(
    <GraphCanvasArea
      explorer={explorer}
      depth={2}
      limit={500}
      selectedId={null}
      layers={[{ name: 'application', count: 1 }]}
      layerOrder={['application']}
      types={[{ name: 'class', count: 1 }]}
      actions={actions}
      exportName="checkout"
    />,
  );
  return actions;
}

/**
 * The instance once it has DRAWN the graph: every node `ids` names is on it,
 * as in `features/inventory-graph`'s canvas test.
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
    expect([...(cytoscapeDouble.created[0]?.elementsById.keys() ?? [])]).toEqual(expect.arrayContaining([...ids]));
  });
  const core = cytoscapeDouble.created[0];
  if (core === undefined) throw new Error('no instance');
  return core;
}

describe('GraphCanvasArea', () => {
  it('drives the canvas from the toolbar', async () => {
    const explorer = explorerOf({ nodes: [node('a')] });
    show(explorer);
    const core = await ready(['a']);
    const layoutsBefore = core.layouts.length;

    await userEvent.click(screen.getByTestId('inventory-graph-zoom-in'));
    expect(core.zoomLevel).toBeGreaterThan(1);
    const zoomed = core.zoomLevel;
    await userEvent.click(screen.getByTestId('inventory-graph-zoom-out'));
    expect(core.zoomLevel).toBeLessThan(zoomed);
    await userEvent.click(screen.getByTestId('inventory-graph-fit'));
    expect(core.fits).toBeGreaterThan(0);
    await userEvent.click(screen.getByTestId('inventory-graph-relayout'));
    expect(core.layouts.length).toBeGreaterThan(layoutsBefore);
    await userEvent.click(screen.getByTestId('inventory-graph-clear'));
    expect(explorer.clear).toHaveBeenCalledTimes(1);
  });

  it('exports the canvas as a PNG named after the inventory', async () => {
    const created = vi.fn().mockReturnValue('blob:graph');
    Object.defineProperty(URL, 'createObjectURL', { configurable: true, value: created });
    Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, value: vi.fn() });
    const names: string[] = [];
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
      names.push(this.download);
    });
    show(explorerOf({ nodes: [node('a')] }));
    await ready(['a']);

    await userEvent.click(screen.getByTestId('inventory-graph-export'));
    expect(created).toHaveBeenCalledWith(expect.any(Blob));
    expect(names).toEqual(['checkout-graph.png']);
  });

  it('expands a double-clicked node by the Filters depth', async () => {
    const explorer = explorerOf({ nodes: [node('a')] });
    show(explorer);
    const core = await ready(['a']);
    act(() => {
      core.emit('dbltap', 'a');
    });
    expect(explorer.expand).toHaveBeenCalledWith('a', 2);
  });

  it('opens the node menu on a right-click, and each item reaches its action for that node', async () => {
    const explorer = explorerOf({ nodes: [node('a')] });
    const actions = show(explorer);
    const core = await ready(['a']);
    const open = async () => {
      act(() => {
        core.emit('cxttap', 'a', { x: 5, y: 6 });
      });
      return screen.findByTestId('inventory-graph-menu');
    };

    await userEvent.click(within(await open()).getByTestId('inventory-graph-menu-expand-3'));
    expect(explorer.expand).toHaveBeenCalledWith('a', 3);
    await userEvent.click(within(await open()).getByTestId('inventory-graph-menu-hide'));
    expect(explorer.hide).toHaveBeenCalledWith('a');
    await userEvent.click(within(await open()).getByTestId('inventory-graph-menu-ask'));
    expect(actions.onAsk).toHaveBeenCalledWith('a');
    await userEvent.click(within(await open()).getByTestId('inventory-graph-menu-list'));
    expect(actions.onOpenInList).toHaveBeenCalledWith('a');

    // Escape closes the menu without acting.
    const menu = await open();
    fireEvent.keyDown(within(menu).getByRole('menu'), { key: 'Escape' });
    await waitFor(() => {
      expect(screen.queryByTestId('inventory-graph-menu-hide')).toBeNull();
    });
    expect(explorer.hide).toHaveBeenCalledTimes(1);
  });

  it('reports a node tapped on the canvas as the selection', async () => {
    const actions = show(explorerOf({ nodes: [node('a')] }));
    const core = await ready(['a']);
    act(() => {
      core.emit('tap', 'a');
    });
    expect(actions.onSelect).toHaveBeenCalledWith('a');
  });

  it('says the canvas mixes two versions of the graph, and refreshes it on request', async () => {
    const explorer = explorerOf({ nodes: [node('a')], revisionChanged: true });
    show(explorer);
    await userEvent.click(await screen.findByTestId('inventory-canvas-updated-refresh'));
    expect(explorer.refresh).toHaveBeenCalledTimes(1);
  });

  it('shows the read error, and an empty-canvas hint only when nothing is pending', async () => {
    show(explorerOf({}, { error: 'The graph could not be read.' }));
    expect(await screen.findByText('The graph could not be read.')).toBeVisible();
    expect(screen.getByTestId('inventory-canvas-empty')).toBeVisible();
    // An empty canvas offers no tool that needs a node.
    expect(screen.getByTestId('inventory-graph-zoom-in')).toBeDisabled();
  });

  it('shows no empty-canvas hint while the first read is pending', () => {
    show(explorerOf({}, { pending: true }));
    expect(screen.queryByTestId('inventory-canvas-empty')).toBeNull();
  });
});
