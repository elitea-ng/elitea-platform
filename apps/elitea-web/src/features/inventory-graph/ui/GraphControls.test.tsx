/**
 * The controls around the canvas (#3972) — the Nodes list, the toolbar, the
 * status line, the legend, the node menu and the Filters tab.
 *
 * The Nodes list is the canvas's TEXT ALTERNATIVE: a keyboard or
 * screen-reader user reaches every node on the canvas through it, selects
 * with the arrow keys and expands with the row's button. The status line is
 * the canvas's live description ("12 nodes / 17 edges · Limit 500"), and
 * says so when the limit stopped an expansion.
 */
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import type { InventoryEntity } from '@/entities/inventory';

import { renderWithProviders } from '../__tests__/testUtils';
import { EMPTY_EXPLORED_GRAPH, type ExploredGraph } from '../lib/exploredGraph';
import { EMPTY_GRAPH_SCOPE } from '../model/useGraphExplorer';
import { GraphContextMenu } from './GraphContextMenu';
import { GraphFiltersPanel } from './GraphFiltersPanel';
import { GraphLegend } from './GraphLegend';
import { GraphNodeList, nextNode } from './GraphNodeList';
import { GraphStatusLine } from './GraphStatusLine';
import { GraphToolbar } from './GraphToolbar';

function node(id: string, name = id, type = 'class'): InventoryEntity {
  return { id, name, type, layer: 'code', sourceToolkit: 'code', filePath: '' };
}

const NODES = [node('c', 'Cart'), node('a', 'Alpha'), node('b', 'Billing', 'service')];

describe('nextNode', () => {
  it('moves down, up, home and end, and stays at the ends', () => {
    expect(nextNode(NODES, null, 'ArrowDown')?.id).toBe('c');
    expect(nextNode(NODES, 'c', 'ArrowDown')?.id).toBe('a');
    expect(nextNode(NODES, 'b', 'ArrowDown')?.id).toBe('b');
    expect(nextNode(NODES, 'c', 'ArrowUp')?.id).toBe('c');
    expect(nextNode(NODES, 'a', 'Home')?.id).toBe('c');
    expect(nextNode(NODES, 'c', 'End')?.id).toBe('b');
    expect(nextNode(NODES, 'c', 'x')).toBeNull();
    expect(nextNode([], null, 'ArrowDown')).toBeNull();
  });
});

describe('GraphNodeList', () => {
  function show(selectedId: string | null = null) {
    const onSelect = vi.fn();
    const onExpand = vi.fn();
    renderWithProviders(
      <GraphNodeList nodes={NODES} layerOrder={['code']} selectedId={selectedId} onSelect={onSelect} onExpand={onExpand} />,
    );
    return { onSelect, onExpand };
  }

  it('lists every node on the canvas by name', () => {
    show();
    const rows = screen.getAllByTestId('inventory-graph-node');
    expect(rows.map((row) => row.getAttribute('data-entity-id'))).toEqual(['a', 'b', 'c']);
  });

  it("draws each node's glyph in its layer's colour, and a layer past the palette hollow", async () => {
    const layered = [{ ...node('a', 'Alpha'), layer: 'Application' }, { ...node('z', 'Zed'), layer: 'tooling' }];
    renderWithProviders(
      <GraphNodeList
        nodes={layered}
        layerOrder={['application', 'b', 'c', 'd', 'tooling']}
        selectedId={null}
        onSelect={vi.fn()}
        onExpand={vi.fn()}
      />,
    );
    const glyph = (id: string) =>
      screen.getAllByTestId('inventory-graph-node').find((row) => row.getAttribute('data-entity-id') === id)?.querySelector('path');
    await waitFor(() => {
      expect(glyph('a')?.getAttribute('fill')).not.toBe('currentColor');
    });
    expect(glyph('a')?.getAttribute('stroke-dasharray')).toBeNull();
    expect(glyph('z')?.getAttribute('stroke-dasharray')).not.toBeNull();
  });

  it('has one tab stop, the selected row', () => {
    show('b');
    const buttons = screen.getAllByRole('button', { pressed: false }).concat(screen.getAllByRole('button', { pressed: true }));
    const stops = buttons.filter((button) => button.getAttribute('tabindex') === '0');
    expect(stops).toHaveLength(1);
    expect(stops[0]).toHaveAttribute('aria-pressed', 'true');
  });

  it('selects with the arrow keys, moving the focus along', async () => {
    const user = userEvent.setup();
    const { onSelect } = show('a');
    screen.getByRole('button', { pressed: true }).focus();
    await user.keyboard('{ArrowDown}');
    expect(onSelect).toHaveBeenLastCalledWith('b');
    expect(document.activeElement).toHaveAttribute('data-node-id', 'b');
    await user.keyboard('{End}');
    expect(onSelect).toHaveBeenLastCalledWith('c');
  });

  it('selects with Enter and expands with the row button', async () => {
    const user = userEvent.setup();
    const { onSelect, onExpand } = show('a');
    screen.getByRole('button', { pressed: true }).focus();
    await user.keyboard('{Enter}');
    expect(onSelect).toHaveBeenLastCalledWith('a');
    await user.tab();
    expect(document.activeElement).toHaveAccessibleName('Expand one hop: Alpha');
    await user.keyboard('{Enter}');
    expect(onExpand).toHaveBeenCalledWith('a');
  });

  it('filters by name, type or layer, and says when nothing matches', async () => {
    const user = userEvent.setup();
    show();
    await user.type(screen.getByTestId('inventory-graph-nodes-filter'), 'service');
    expect(screen.getAllByTestId('inventory-graph-node').map((row) => row.getAttribute('data-entity-id'))).toEqual(['b']);
    await user.type(screen.getByTestId('inventory-graph-nodes-filter'), 'zzz');
    expect(screen.getByTestId('inventory-graph-nodes-empty')).toBeInTheDocument();
  });
});

describe('GraphStatusLine', () => {
  const graph: ExploredGraph = {
    ...EMPTY_EXPLORED_GRAPH,
    nodes: NODES,
    edges: [{ source: 'a', target: 'b', type: 'calls' }],
    truncated: true,
    limitReached: true,
  };

  it('describes the canvas: counts, limit, time and truncation', () => {
    renderWithProviders(<GraphStatusLine id="s" graph={graph} limit={500} lastMs={42} pending={false} />);
    expect(screen.getByTestId('inventory-graph-counts')).toHaveTextContent('3 nodes / 1 edges · Limit 500 · 42 ms · truncated');
    expect(screen.getByTestId('inventory-graph-limit-reached')).toHaveTextContent('Limit reached (500)');
    expect(screen.getByTestId('inventory-graph-status')).toHaveAttribute('aria-live', 'polite');
  });

  it('says it is reading while a walk runs', () => {
    renderWithProviders(<GraphStatusLine id="s" graph={EMPTY_EXPLORED_GRAPH} limit={500} lastMs={null} pending />);
    expect(screen.getByTestId('inventory-graph-counts')).toHaveTextContent('Reading the graph');
  });
});

describe('GraphToolbar', () => {
  it('runs each tool, and offers none on an empty canvas', async () => {
    const user = userEvent.setup();
    const actions = {
      onZoomIn: vi.fn(),
      onZoomOut: vi.fn(),
      onFit: vi.fn(),
      onRelayout: vi.fn(),
      onClear: vi.fn(),
      onExport: vi.fn(),
    };
    const { unmount } = renderWithProviders(<GraphToolbar actions={actions} layout="fcose" onLayout={vi.fn()} disabled={false} />);
    expect(screen.getByRole('toolbar')).toHaveAccessibleName('Graph tools');
    for (const id of ['zoom-in', 'zoom-out', 'fit', 'relayout', 'clear', 'export']) {
      await user.click(screen.getByTestId(`inventory-graph-${id}`));
    }
    for (const action of Object.values(actions)) expect(action).toHaveBeenCalledOnce();
    unmount();
    renderWithProviders(<GraphToolbar actions={actions} layout="fcose" onLayout={vi.fn()} disabled />);
    expect(screen.getByTestId('inventory-graph-fit')).toBeDisabled();
  });
});

describe('GraphLegend', () => {
  it('names each layer and shape family with its count, and collapses', async () => {
    const user = userEvent.setup();
    renderWithProviders(
      <GraphLegend
        layers={[{ name: 'code', count: 7 }]}
        layerOrder={['code']}
        types={[
          { name: 'class', count: 3 },
          { name: 'widget', count: 2 },
        ]}
      />,
    );
    const legend = screen.getByTestId('inventory-graph-legend');
    expect(within(legend).getByText('code (7)')).toBeInTheDocument();
    // One layer, so no "other layers" entry.
    expect(within(legend).queryByTestId('inventory-graph-legend-other')).toBeNull();
    expect(within(legend).getByText('Code symbol (3)')).toBeInTheDocument();
    expect(within(legend).getByText('Other (2)')).toBeInTheDocument();
    const toggle = screen.getByTestId('inventory-graph-legend-toggle');
    expect(toggle).toHaveAttribute('aria-expanded', 'true');
    await user.click(toggle);
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
  });
});

describe('GraphLegend layers', () => {
  it("names the graph's own layers, not a fixed list, and sums the rest as other layers", () => {
    const layers = [
      { name: 'application', count: 5 },
      { name: 'domain', count: 4 },
      { name: 'infrastructure', count: 3 },
      { name: 'documentation', count: 2 },
      { name: 'testing', count: 1 },
      { name: 'tooling', count: 1 },
    ];
    renderWithProviders(
      <GraphLegend
        layers={layers}
        layerOrder={['application', 'domain', 'infrastructure', 'documentation', 'testing', 'tooling']}
        types={[]}
      />,
    );
    const chips = screen.getAllByTestId('inventory-graph-legend-layer');
    expect(chips.map((chip) => chip.getAttribute('data-layer'))).toEqual(['application', 'domain', 'infrastructure', 'documentation']);
    expect(screen.getByText('application (5)')).toBeInTheDocument();
    expect(screen.getByTestId('inventory-graph-legend-other')).toHaveTextContent('other layers (2)');
  });
});

describe('GraphContextMenu', () => {
  it('acts on the node it was opened for, and closes', async () => {
    const user = userEvent.setup();
    const actions = { onExpand: vi.fn(), onHide: vi.fn(), onAsk: vi.fn(), onOpenInList: vi.fn() };
    const onClose = vi.fn();
    renderWithProviders(<GraphContextMenu anchor={{ id: 'a', x: 1, y: 2 }} actions={actions} onClose={onClose} />);
    await user.click(screen.getByTestId('inventory-graph-menu-expand-2'));
    expect(actions.onExpand).toHaveBeenCalledWith('a', 2);
    await user.click(screen.getByTestId('inventory-graph-menu-hide'));
    await user.click(screen.getByTestId('inventory-graph-menu-ask'));
    await user.click(screen.getByTestId('inventory-graph-menu-list'));
    expect(actions.onHide).toHaveBeenCalledWith('a');
    expect(actions.onAsk).toHaveBeenCalledWith('a');
    expect(actions.onOpenInList).toHaveBeenCalledWith('a');
    expect(onClose).toHaveBeenCalledTimes(4);
  });
});

describe('GraphFiltersPanel', () => {
  it('raises a layer or relation toggle into the scope', async () => {
    const user = userEvent.setup();
    const onScope = vi.fn();
    renderWithProviders(
      <GraphFiltersPanel
        depth={1}
        limit={500}
        onBounds={vi.fn()}
        scope={{ ...EMPTY_GRAPH_SCOPE, layers: ['code'] }}
        onScope={onScope}
        layers={[
          { name: 'code', count: 4 },
          { name: 'data', count: 1 },
        ]}
        types={[]}
        relations={['calls']}
        sources={['repo']}
      />,
    );
    await user.click(within(screen.getByTestId('inventory-graph-filter-layers')).getByRole('checkbox', { name: 'data (1)' }));
    expect(onScope).toHaveBeenLastCalledWith({ ...EMPTY_GRAPH_SCOPE, layers: ['code', 'data'] });
    await user.click(within(screen.getByTestId('inventory-graph-filter-layers')).getByRole('checkbox', { name: 'code (4)' }));
    expect(onScope).toHaveBeenLastCalledWith({ ...EMPTY_GRAPH_SCOPE, layers: [] });
    await user.click(within(screen.getByTestId('inventory-graph-filter-relations')).getByRole('checkbox', { name: 'calls' }));
    expect(onScope).toHaveBeenLastCalledWith({ ...EMPTY_GRAPH_SCOPE, layers: ['code'], relations: ['calls'] });
  });

  it('raises a new depth with the limit kept', async () => {
    const user = userEvent.setup();
    const onBounds = vi.fn();
    renderWithProviders(
      <GraphFiltersPanel
        depth={1}
        limit={1000}
        onBounds={onBounds}
        scope={EMPTY_GRAPH_SCOPE}
        onScope={vi.fn()}
        layers={[]}
        types={[]}
        relations={[]}
        sources={[]}
      />,
    );
    const combobox = screen.getByTestId('inventory-graph-depth').parentElement?.querySelector('[role="combobox"]');
    await user.click(combobox as HTMLElement);
    await user.click(within(await screen.findByRole('listbox')).getByRole('option', { name: '3' }));
    expect(onBounds).toHaveBeenCalledWith({ depth: 3, limit: 1000 });
  });
});
