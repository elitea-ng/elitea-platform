/**
 * Journey INV-013/014 (issues 3972, 3971): the Graph tab is a canvas, and the
 * Entities tab pages through the graph with its view in the URL.
 *
 * ## What this stack can and cannot prove
 *
 * The fixture runner answers `get_subgraph` and `get_entities_by_ids` from
 * the canned six-entity graph, through the facade, the mTLS hop and the poll
 * loop — so the canvas here draws a real read. What it cannot prove is how a
 * real inventory of thousands of nodes lays out; the bounds (500 by default,
 * 2,000 at most) are unit-tested.
 *
 * ## Why the assertions are shaped this way
 *
 * A canvas is pixels, and pixels are not asserted here: the canvas has a
 * text alternative, the Nodes list, and a live status line. Both are read for
 * DATA — the hub's name and the node count — that only a real walk produces.
 */
import { expect, test } from '@playwright/test';

import { STORAGE_STATE } from '../../../playwright.config';
import { entityRow, openInventory, openReadOnlyWorkspace, SEEDED } from './helpers';

const GRAPH = SEEDED.graph;

test.describe('Inventory canvas and paging', () => {
  test.use({ storageState: STORAGE_STATE.member });
  test.describe.configure({ timeout: 120_000 });

  test('INV-013: the workspace opens on the graph canvas, and the Nodes list walks it', async ({ page }) => {
    await openReadOnlyWorkspace(page);

    // The graph holds entities, so the workspace opens on Graph.
    const workspace = page.getByTestId('inventory-workspace');
    await expect(workspace).toHaveAttribute('data-tab', 'graph', { timeout: 60_000 });
    const canvas = page.getByTestId('inventory-graph-canvas');
    await expect(canvas).toHaveAttribute('data-ready', 'true', { timeout: 60_000 });
    await expect(page.getByTestId('inventory-graph-canvas-failed')).toHaveCount(0);

    // The status line describes what was drawn: every node of the canned graph.
    await expect(page.getByTestId('inventory-graph-counts')).toContainText(`${String(GRAPH.entityCount)} nodes`, {
      timeout: 60_000,
    });

    // The text alternative: the Nodes list holds the same nodes.
    await page.getByTestId('inventory-inspector-tab-nodes').click();
    const nodes = page.getByTestId('inventory-graph-node');
    await expect(nodes).toHaveCount(GRAPH.entityCount);
    const hub = page.locator(`[data-testid="inventory-graph-node"][data-entity-id="${GRAPH.hub.id}"]`);
    await expect(hub).toContainText(GRAPH.hub.name);

    // Selecting from the list is the canvas's selection, and the URL's.
    await hub.locator('[data-node-id]').click();
    await expect(page).toHaveURL(new RegExp(`[?&]entity=${encodeURIComponent(GRAPH.hub.id)}`));
    await page.getByTestId('inventory-inspector-tab-details').click();
    await expect(page.getByTestId('inventory-entity-id')).toHaveText(GRAPH.hub.id, { timeout: 60_000 });

    // The keyboard moves along the list.
    await page.getByTestId('inventory-inspector-tab-nodes').click();
    await hub.locator('[data-node-id]').focus();
    await page.keyboard.press('End');
    await expect(page).not.toHaveURL(new RegExp(`[?&]entity=${encodeURIComponent(GRAPH.hub.id)}`));

    // Expanding from a node keeps the canvas bounded and readable.
    await hub.getByTestId('inventory-graph-node-expand').click();
    await expect(page.getByTestId('inventory-graph-counts')).toContainText(`${String(GRAPH.entityCount)} nodes`, {
      timeout: 60_000,
    });
  });

  test('INV-014: the Entities tab pages the graph, and a reload keeps the page', async ({ page }) => {
    await openInventory(page, `/app/inventory/${SEEDED.readOnly.toolkitId}?tab=entities&size=25&sort=name`);
    await expect(page.getByTestId('inventory-workspace')).toHaveAttribute('data-tab', 'entities', { timeout: 60_000 });

    // The engine's TOTAL, not the rows on the page.
    const pager = page.getByTestId('inventory-entity-pagination');
    await expect(pager).toContainText(`1–${String(GRAPH.entityCount)} of ${String(GRAPH.entityCount)}`, {
      timeout: 60_000,
    });
    await expect(page.getByTestId('inventory-entity-row')).toHaveCount(GRAPH.entityCount);
    await expect(page.getByTestId('inventory-entities-column-header-name')).toHaveAttribute('aria-sort', 'ascending');

    // A row opens, and the URL holds it.
    await entityRow(page, GRAPH.hub.id).click();
    await expect(page).toHaveURL(new RegExp(`[?&]entity=${encodeURIComponent(GRAPH.hub.id)}`));

    // A reload restores the whole view from the URL.
    await page.reload();
    await expect(page.getByTestId('inventory-workspace')).toHaveAttribute('data-tab', 'entities', { timeout: 60_000 });
    await expect(page.getByTestId('inventory-entities-column-header-name')).toHaveAttribute('aria-sort', 'ascending', {
      timeout: 60_000,
    });
    await expect(page.getByTestId('inventory-entity-id')).toHaveText(GRAPH.hub.id, { timeout: 60_000 });

    // "Open in graph" seeds the canvas from the row.
    await entityRow(page, GRAPH.hub.id).getByTestId('inventory-entity-open-graph').click();
    await expect(page.getByTestId('inventory-workspace')).toHaveAttribute('data-tab', 'graph', { timeout: 30_000 });
    await expect(page).toHaveURL(new RegExp(`[?&]seed=${encodeURIComponent(GRAPH.hub.id)}`));
    await expect(page.getByTestId('inventory-graph-canvas')).toHaveAttribute('data-ready', 'true', { timeout: 60_000 });
  });
});
