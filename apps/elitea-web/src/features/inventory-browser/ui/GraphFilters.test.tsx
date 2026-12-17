/**
 * The three facets that narrow the entity list. (The search box moved to the
 * workspace header, issue 3972: one search for the canvas and the list.)
 *
 * Each facet keeps an "Any …" choice, which is what CLEARS it. Without an
 * empty option a user who picks a type can never get back to the whole graph.
 * Each option carries its count from `get_stats` (issue 3971), so a reader
 * sees "class (3)" before choosing it.
 */
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithProviders } from '../__tests__/testUtils';
import { EMPTY_GRAPH_FILTER } from '../model/useGraphBrowser';
import { GraphFilters } from './GraphFilters';

function show(overrides: Partial<React.ComponentProps<typeof GraphFilters>> = {}) {
  const onChange = vi.fn();
  renderWithProviders(
    <GraphFilters
      filter={EMPTY_GRAPH_FILTER}
      types={[
        { name: 'class', count: 3 },
        { name: 'function', count: 1 },
      ]}
      layers={[{ name: 'application', count: 6 }]}
      sources={['code', 'docs']}
      onChange={onChange}
      {...overrides}
    />,
  );
  return onChange;
}

/** Open one facet's menu and click an option by its label. */
async function chooseFacet(
  user: ReturnType<typeof userEvent.setup>,
  testId: string,
  option: string,
): Promise<void> {
  const input = screen.getByTestId(testId);
  const combobox = input.parentElement?.querySelector('[role="combobox"]');
  await user.click(combobox as HTMLElement);
  const listbox = await screen.findByRole('listbox');
  await user.click(within(listbox).getByRole('option', { name: option }));
}

describe('GraphFilters', () => {
  it('raises a chosen type without disturbing the rest of the filter', async () => {
    const user = userEvent.setup();
    const filter = { ...EMPTY_GRAPH_FILTER, query: 'checkout', sourceToolkit: 'code' };
    const onChange = show({ filter });
    await chooseFacet(user, 'inventory-filter-type', 'class');
    expect(onChange).toHaveBeenCalledWith({ ...filter, entityType: 'class' });
  });

  it('raises a chosen layer and a chosen source', async () => {
    const user = userEvent.setup();
    const onChange = show();
    await chooseFacet(user, 'inventory-filter-layer', 'application');
    expect(onChange).toHaveBeenLastCalledWith({ ...EMPTY_GRAPH_FILTER, layer: 'application' });
    await chooseFacet(user, 'inventory-filter-source', 'docs');
    expect(onChange).toHaveBeenLastCalledWith({ ...EMPTY_GRAPH_FILTER, sourceToolkit: 'docs' });
  });

  it('offers an "Any …" choice, which is the only way to clear a facet', async () => {
    const user = userEvent.setup();
    const onChange = show({ filter: { ...EMPTY_GRAPH_FILTER, entityType: 'class' } });
    await chooseFacet(user, 'inventory-filter-type', 'Any type');
    expect(onChange).toHaveBeenCalledWith({ ...EMPTY_GRAPH_FILTER, entityType: '' });
  });

  it('renders a facet with no options rather than hiding it', async () => {
    // An empty select says "this graph holds no layers"; a control that
    // disappears says nothing and leaves the user hunting for it.
    const user = userEvent.setup();
    show({ layers: [] });
    expect(screen.getByTestId('inventory-filter-layer')).toBeInTheDocument();
    await chooseFacet(user, 'inventory-filter-layer', 'Any layer');
    expect(screen.queryByRole('listbox')).not.toBeInTheDocument();
  });

  it('shows each option with its count', async () => {
    const user = userEvent.setup();
    show();
    const combobox = screen.getByTestId('inventory-filter-type').parentElement?.querySelector('[role="combobox"]');
    await user.click(combobox as HTMLElement);
    const listbox = await screen.findByRole('listbox');
    expect(within(listbox).getByText('class (3)')).toBeInTheDocument();
  });
});
