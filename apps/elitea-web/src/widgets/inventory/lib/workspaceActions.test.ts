/**
 * What each workspace control writes (#3971, #3972). Nearly every action is
 * a URL change — so Back undoes it and a link reproduces it — and a
 * selection REPLACES the history entry, so Back walks through the filters a
 * user set rather than every row they clicked.
 */
import { describe, expect, it, vi } from 'vitest';

import type { InventoryEntity } from '@/entities/inventory';
import { EMPTY_GRAPH_FILTER } from '@/features/inventory-browser';

import { workspaceActions, type WorkspaceActionsInput } from './workspaceActions';

function entity(id: string, name = id): InventoryEntity {
  return { id, name, type: 'class', layer: 'code', sourceToolkit: 'code', filePath: '' };
}

function setup(onCanvas: readonly string[] = []) {
  const input = {
    onSearchChange: vi.fn(),
    explorer: {
      graph: { nodes: onCanvas.map((id) => entity(id, `Name ${id}`)) },
      refresh: vi.fn(),
      showEntities: vi.fn(),
    },
    browser: { acknowledgeRevision: vi.fn() },
    invalidateGraph: vi.fn(),
    askAbout: vi.fn(),
  };
  return { input, actions: workspaceActions(input as unknown as WorkspaceActionsInput) };
}

const PUSH = { replace: false };
const REPLACE = { replace: true };

describe('workspaceActions', () => {
  it('pushes a tab, a search (from its hits, not an old seed) and a filter', () => {
    const { input, actions } = setup();
    actions.setTab('stats');
    expect(input.onSearchChange).toHaveBeenLastCalledWith({ tab: 'stats' }, PUSH);
    actions.search('checkout');
    expect(input.onSearchChange).toHaveBeenLastCalledWith({ q: 'checkout', seed: '', page: '' }, PUSH);
    actions.setFilter({ ...EMPTY_GRAPH_FILTER, entityType: 'class' });
    expect(input.onSearchChange).toHaveBeenLastCalledWith(expect.objectContaining({ type: 'class', page: '' }), PUSH);
    actions.setPaging({ page: 2, size: 50 });
    expect(input.onSearchChange).toHaveBeenLastCalledWith({ page: '2', size: '50' }, PUSH);
  });

  it('replaces the history entry for a selection', () => {
    const { input, actions } = setup();
    actions.select('code:a');
    expect(input.onSearchChange).toHaveBeenLastCalledWith({ entity: 'code:a' }, REPLACE);
    actions.canvas.onSelect(null);
    expect(input.onSearchChange).toHaveBeenLastCalledWith({ entity: '' }, REPLACE);
  });

  it('writes depth and limit, leaving defaults out of the URL', () => {
    const { input, actions } = setup();
    actions.setBounds({ depth: 1, limit: 500 });
    expect(input.onSearchChange).toHaveBeenLastCalledWith({ depth: '', limit: '' }, PUSH);
    actions.setBounds({ depth: 3, limit: 2000 });
    expect(input.onSearchChange).toHaveBeenLastCalledWith({ depth: '3', limit: '2000' }, PUSH);
  });

  it('refreshes the reads, and restarts the list at page 1 after "Graph updated"', () => {
    const { input, actions } = setup();
    actions.refresh();
    expect(input.invalidateGraph).toHaveBeenCalledOnce();
    expect(input.explorer.refresh).toHaveBeenCalledOnce();
    actions.restartList();
    expect(input.browser.acknowledgeRevision).toHaveBeenCalledOnce();
    expect(input.onSearchChange).toHaveBeenLastCalledWith({ page: '' }, PUSH);
  });

  it('opens a row in the graph seeded on it, and asks about it by name', () => {
    const { input, actions } = setup(['code:a']);
    actions.rowActions.onOpenInGraph(entity('code:b'));
    expect(input.onSearchChange).toHaveBeenLastCalledWith({ tab: 'graph', seed: 'code:b', entity: 'code:b' }, PUSH);
    actions.rowActions.onAsk(entity('code:b', 'Billing'));
    expect(input.askAbout).toHaveBeenLastCalledWith('Billing');
    actions.canvas.onAsk('code:a');
    expect(input.askAbout).toHaveBeenLastCalledWith('Name code:a');
    actions.canvas.onOpenInList('code:a');
    expect(input.onSearchChange).toHaveBeenLastCalledWith({ tab: 'entities', entity: 'code:a' }, PUSH);
  });

  it('opens a citation where the user is looking', () => {
    const { input, actions } = setup(['code:a']);
    // On the canvas already: select it, read nothing.
    actions.openCited('code:a', 'graph');
    expect(input.onSearchChange).toHaveBeenLastCalledWith({ entity: 'code:a' }, REPLACE);
    expect(input.explorer.showEntities).not.toHaveBeenCalled();
    // Not on the canvas: bring it in beside what is there.
    actions.openCited('code:z', 'graph');
    expect(input.explorer.showEntities).toHaveBeenCalledWith(['code:z']);
    // On the list: select the row.
    actions.openCited('code:y', 'entities');
    expect(input.onSearchChange).toHaveBeenLastCalledWith({ entity: 'code:y' }, REPLACE);
    // Elsewhere: open the graph on it.
    actions.openCited('code:x', 'sources');
    expect(input.onSearchChange).toHaveBeenLastCalledWith({ tab: 'graph', seed: 'code:x', entity: 'code:x' }, PUSH);
  });
});
