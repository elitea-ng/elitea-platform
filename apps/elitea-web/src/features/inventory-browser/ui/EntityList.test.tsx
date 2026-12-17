/**
 * The entities a filter matched, and which one is open.
 *
 * The SELECTED row is the one the detail pane shows, not the one that was
 * clicked. After a filter changes the two differ — the open entity may not be
 * in the new list — and a list that highlighted the click would show nothing
 * selected while the pane still described something. The `selected` assertion
 * below is what holds that.
 *
 * A column no row on the page fills is not shown: a node an older ingestion
 * left half-described should read as incompletely recorded, not as a table of
 * dashes.
 *
 * PAGED AND SORTABLE (#3971). The pager reports the engine's TOTAL ("1–50 of
 * 1,234"), not the rows on the page, and the sortable headers say which order
 * is on through `aria-sort`. Against the old list these fail: it had no pager,
 * no total and no sortable header.
 */
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import type { InventoryEntity } from '@/entities/inventory';

import type { GraphPaging } from '../model/useGraphBrowser';

import { renderWithProviders } from '../__tests__/testUtils';
import { EntityList } from './EntityList';

function entity(overrides: Partial<InventoryEntity> = {}): InventoryEntity {
  return {
    id: 'code:checkout-service',
    name: 'CheckoutService',
    type: 'class',
    layer: 'application',
    sourceToolkit: 'code',
    filePath: 'src/checkout/service.py',
    ...overrides,
  };
}

const FIRST: GraphPaging = { page: 1, size: 50 };

function show(overrides: Partial<React.ComponentProps<typeof EntityList>> = {}) {
  const onSelect = vi.fn();
  renderWithProviders(
    <EntityList
      entities={[entity()]}
      total={1}
      paging={FIRST}
      sort=""
      selectedId={null}
      isPending={false}
      error={null}
      onSelect={onSelect}
      onPaging={vi.fn()}
      onSort={vi.fn()}
      {...overrides}
    />,
  );
  return onSelect;
}

describe('EntityList', () => {
  it('says it is reading rather than showing an empty graph', () => {
    show({ isPending: true, entities: [] });
    expect(screen.getByTestId('inventory-entities-pending')).toBeInTheDocument();
    expect(screen.queryByTestId('inventory-entities-empty')).not.toBeInTheDocument();
  });

  it('shows the provider own sentence instead of the list when a read failed', () => {
    show({ error: 'No graph has been built for bucket graphs.' });
    expect(screen.getByTestId('inventory-entities-error')).toHaveTextContent(
      'No graph has been built for bucket graphs.',
    );
    expect(screen.queryByTestId('inventory-entity-list')).not.toBeInTheDocument();
  });

  it('names the FILTER as the thing to change on an empty result', () => {
    show({ entities: [] });
    expect(screen.getByTestId('inventory-entities-empty')).toHaveTextContent(/matches the current filter/);
  });

  it('drops a column no row on the page fills', () => {
    show({ entities: [entity({ layer: '', filePath: '' })] });
    const row = screen.getByTestId('inventory-entity-row');
    expect(within(row).getByText('CheckoutService')).toBeInTheDocument();
    expect(within(row).getByText('class')).toBeInTheDocument();
    expect(screen.queryByRole('columnheader', { name: 'Layer' })).not.toBeInTheDocument();
    expect(screen.queryByRole('columnheader', { name: 'File' })).not.toBeInTheDocument();
    expect(screen.getByRole('columnheader', { name: 'Source' })).toBeInTheDocument();
  });

  it('highlights the OPEN entity, not the one that was clicked', async () => {
    const user = userEvent.setup();
    const onSelect = show({
      entities: [entity(), entity({ id: 'code:place-order', name: 'placeOrder' })],
      selectedId: 'code:checkout-service',
    });
    const rows = screen.getAllByTestId('inventory-entity-row');
    expect(rows[0]).toHaveAttribute('aria-selected', 'true');
    expect(rows[1]).toHaveAttribute('aria-selected', 'false');

    // Clicking raises the choice; it does not move the highlight on its own.
    await user.click(rows[1] as HTMLElement);
    expect(onSelect).toHaveBeenCalledWith(expect.objectContaining({ id: 'code:place-order' }));
    expect(screen.getAllByTestId('inventory-entity-row')[0]).toHaveAttribute('aria-selected', 'true');
  });

  it('addresses each row by its entity id', () => {
    show();
    expect(screen.getByTestId('inventory-entity-row')).toHaveAttribute('data-row-key', 'code:checkout-service');
  });
});

describe('EntityList paging and sorting (issue 3971)', () => {
  it('reports the engine total, not the rows on the page', () => {
    show({ total: 1234 });
    expect(screen.getByTestId('inventory-entity-pagination')).toHaveTextContent('1–50 of 1,234');
  });

  it('raises the next page with the same size', async () => {
    const user = userEvent.setup();
    const onPaging = vi.fn();
    show({ total: 1234, onPaging });
    await user.click(screen.getByRole('button', { name: 'Next page' }));
    expect(onPaging).toHaveBeenCalledWith({ page: 2, size: 50 });
  });

  it('goes back to page 1 when the page size changes', async () => {
    const user = userEvent.setup();
    const onPaging = vi.fn();
    show({ total: 1234, paging: { page: 3, size: 50 }, onPaging });
    await user.click(within(screen.getByTestId('inventory-entity-pagination')).getByRole('combobox'));
    await user.click(within(await screen.findByRole('listbox')).getByRole('option', { name: '100' }));
    expect(onPaging).toHaveBeenCalledWith({ page: 1, size: 100 });
  });

  it('shows the edge count when the engine reports one, sorted most-connected first', () => {
    show({ entities: [entity({ degree: 1200 })], sort: 'degree' });
    const header = screen.getByTestId('inventory-entities-column-header-degree');
    expect(header).toHaveTextContent('Edges');
    // The engine's one direction for degree is descending.
    expect(header).toHaveAttribute('aria-sort', 'descending');
    expect(screen.getByTestId('inventory-entity-row')).toHaveTextContent((1200).toLocaleString());
  });

  it('drops the edge column when no row on the page reports a degree', () => {
    show({ entities: [entity()] });
    expect(screen.queryByTestId('inventory-entities-column-header-degree')).toBeNull();
  });

  it('keeps the previous and next arrows in one row (the theme makes icon buttons block level)', () => {
    show({ total: 1234 });
    const previous = screen.getByRole('button', { name: 'Previous page' });
    const next = screen.getByRole('button', { name: 'Next page' });
    const actions = previous.parentElement;
    expect(actions).toBe(next.parentElement);
    expect(actions === null ? '' : getComputedStyle(actions).display).toBe('flex');
  });

  it('walks on while the total is unknown, and says no "of"', () => {
    show({ total: null });
    const pager = screen.getByTestId('inventory-entity-pagination');
    expect(pager).not.toHaveTextContent(/of/);
    expect(screen.getByRole('button', { name: 'Next page' })).toBeEnabled();
  });

  it('marks the active sort on its header for assistive technology', () => {
    show({ sort: 'name' });
    expect(screen.getByTestId('inventory-entities-column-header-name')).toHaveAttribute('aria-sort', 'ascending');
    expect(screen.getByTestId('inventory-entities-column-header-type')).toHaveAttribute('aria-sort', 'none');
    // A column the engine cannot sort by says nothing about order.
    expect(screen.getByTestId('inventory-entities-column-header-source')).not.toHaveAttribute('aria-sort');
  });

  it('sorts by a header, and a second click returns to the tool order', async () => {
    const user = userEvent.setup();
    const onSort = vi.fn();
    show({ sort: 'type', onSort });
    await user.click(within(screen.getByTestId('inventory-entities-column-header-name')).getByRole('button'));
    expect(onSort).toHaveBeenLastCalledWith('name');
    await user.click(within(screen.getByTestId('inventory-entities-column-header-type')).getByRole('button'));
    expect(onSort).toHaveBeenLastCalledWith('');
  });

  it('selects a row from the keyboard', async () => {
    const user = userEvent.setup();
    const onSelect = show();
    screen.getByTestId('inventory-entity-row').focus();
    await user.keyboard('{Enter}');
    expect(onSelect).toHaveBeenCalledWith(expect.objectContaining({ id: 'code:checkout-service' }));
  });

  it('offers Ask and Open in graph per row without selecting the row', async () => {
    const user = userEvent.setup();
    const onAsk = vi.fn();
    const onOpenInGraph = vi.fn();
    const onSelect = show({ actions: { onAsk, onOpenInGraph } });
    await user.click(screen.getByTestId('inventory-entity-ask'));
    await user.click(screen.getByTestId('inventory-entity-open-graph'));
    expect(onAsk).toHaveBeenCalledWith(expect.objectContaining({ name: 'CheckoutService' }));
    expect(onOpenInGraph).toHaveBeenCalledWith(expect.objectContaining({ id: 'code:checkout-service' }));
    expect(onSelect).not.toHaveBeenCalled();
  });
});
