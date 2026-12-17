/**
 * The workspace WITH a canvas (issue 3972), on the layouts the jsdom default
 * never reaches: the desktop three panes with the docked Ask panel, and the
 * tablet's inspector drawer. Cytoscape is the recorder from
 * `features/inventory-graph`, so the Graph tab draws, and the canvas's
 * events reach the workspace the way a click on a node would.
 *
 * What this proves is the wiring across the panes: "Ask about this" on a node
 * opens the docked Ask panel with the question filled in; the inspector folds
 * to a rail beside the Ask panel when the screen cannot hold both, and a rail
 * button unfolds it on its own tab; the Nodes list expands a node by the
 * Filters depth.
 */
import { cytoscapeDouble } from '@/features/inventory-graph/lib/__mocks__/cytoscape.mock';

import { act, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';

import { BASE, ENTITY, SETTINGS, TOOLKIT, WIDTHS, atWidth, renderWorkspace, serveInventory } from '../__tests__/workspaceHarness';

const SUBGRAPH = {
  get_subgraph: { nodes: [ENTITY], edges: [], truncated: false, revision: 1 },
};

let restore: () => void = () => undefined;

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  window.sessionStorage.clear();
});
afterEach(() => {
  restore();
  cytoscapeDouble.reset();
  resetGeneratedClient();
});

/** The workspace on the Graph tab, once the canvas holds the walked entity. */
async function onGraph(width: number, bodies: Array<Record<string, unknown>> = []) {
  restore = atWidth(width);
  serveInventory(SUBGRAPH, bodies);
  renderWorkspace(TOOLKIT, SETTINGS, { tab: 'graph' });
  await waitFor(
    () => {
      expect(cytoscapeDouble.created[0]?.elementsById.has(ENTITY.id)).toBe(true);
    },
    { timeout: 10_000 },
  );
  const core = cytoscapeDouble.created[0];
  if (core === undefined) throw new Error('no canvas');
  return core;
}

describe('InventoryWorkspace with a canvas', () => {
  it('on a desktop, "Ask about this" opens the docked Ask panel with the question filled in', async () => {
    const core = await onGraph(WIDTHS.desktop);
    expect(screen.getByTestId('inventory-graph-tab')).toHaveAttribute('data-layout', 'desktop');

    act(() => {
      core.emit('cxttap', ENTITY.id, { x: 5, y: 6 });
    });
    await userEvent.click(await screen.findByTestId('inventory-graph-menu-ask'));

    const input = await screen.findByTestId('inventory-ask-input');
    expect(input).toHaveValue(`What is ${ENTITY.name}, and what does it connect to?`);
    // Docked, not a modal drawer: the canvas stays on screen beside it.
    expect(screen.getByTestId('inventory-graph-canvas')).toBeVisible();

    // Beside the Ask panel the inspector is folded; closing Ask unfolds it.
    expect(screen.getByTestId('inventory-graph-inspector-rail')).toBeVisible();
    await userEvent.click(screen.getByTestId('inventory-ask-close'));
    expect(await screen.findByTestId('inventory-graph-inspector')).toBeVisible();
    expect(screen.queryByTestId('inventory-graph-inspector-rail')).toBeNull();
  });

  it('folds the inspector to a rail beside the Ask panel, and a rail button unfolds it on that tab', async () => {
    await onGraph(WIDTHS.desktop);
    expect(screen.getByTestId('inventory-graph-inspector')).toBeVisible();

    await userEvent.click(screen.getByTestId('inventory-open-ask'));
    // 1,250 px holds the canvas and ONE side panel: the inspector folds.
    expect(await screen.findByTestId('inventory-graph-inspector-rail')).toBeVisible();
    expect(screen.queryByTestId('inventory-graph-inspector')).toBeNull();

    await userEvent.click(screen.getByTestId('inventory-inspector-rail-filters'));
    expect(await screen.findByTestId('inventory-graph-filters-panel')).toBeVisible();
    expect(screen.getByTestId('inventory-inspector-tab-filters')).toHaveAttribute('aria-selected', 'true');
  });

  it('keeps both panels open on a screen wide enough for them', async () => {
    await onGraph(WIDTHS.wide);
    await userEvent.click(screen.getByTestId('inventory-open-ask'));
    await screen.findByTestId('inventory-ask-input');
    expect(screen.getByTestId('inventory-graph-inspector')).toBeVisible();
    expect(screen.queryByTestId('inventory-graph-inspector-rail')).toBeNull();
  });

  it('expands a node from the Nodes list by the Filters depth (1 unless the URL names one)', async () => {
    const bodies: Array<Record<string, unknown>> = [];
    await onGraph(WIDTHS.desktop, bodies);

    await userEvent.click(screen.getByTestId('inventory-inspector-tab-nodes'));
    const row = await screen.findByTestId('inventory-graph-node');
    bodies.length = 0;
    await userEvent.click(within(row).getByTestId('inventory-graph-node-expand'));
    await waitFor(() => {
      expect(bodies.find((body) => body['tool'] === 'get_subgraph')).toMatchObject({ seeds: [ENTITY.id], depth: 1 });
    });
  });

  it('on a tablet, opens the inspector as a drawer and closes it again', async () => {
    await onGraph(WIDTHS.tablet);
    expect(screen.getByTestId('inventory-graph-tab')).toHaveAttribute('data-layout', 'tablet');
    expect(screen.queryByTestId('inventory-graph-inspector')).toBeNull();

    await userEvent.click(screen.getByTestId('inventory-graph-open-inspector'));
    expect(await screen.findByTestId('inventory-graph-inspector')).toBeVisible();
    await userEvent.keyboard('{Escape}');
    await waitFor(() => {
      expect(screen.queryByTestId('inventory-graph-inspector')).toBeNull();
    });
  });

  it('on a phone, toggles between the list and the canvas', async () => {
    await onGraphPhone();
    const toggle = screen.getByTestId('inventory-graph-show-canvas');
    expect(toggle).toHaveAttribute('aria-pressed', 'true');
    await userEvent.click(toggle);
    expect(await screen.findByTestId('inventory-entity-list')).toBeVisible();
    expect(screen.getByTestId('inventory-graph-show-canvas')).toHaveAttribute('aria-pressed', 'false');
  });
});

/** The phone layout with the canvas already shown. */
async function onGraphPhone(): Promise<void> {
  restore = atWidth(WIDTHS.phone);
  serveInventory(SUBGRAPH);
  renderWorkspace(TOOLKIT, SETTINGS, { tab: 'graph' });
  await userEvent.click(await screen.findByTestId('inventory-graph-show-canvas', undefined, { timeout: 10_000 }));
  await waitFor(
    () => {
      expect(cytoscapeDouble.created[0]?.elementsById.has(ENTITY.id)).toBe(true);
    },
    { timeout: 10_000 },
  );
}
