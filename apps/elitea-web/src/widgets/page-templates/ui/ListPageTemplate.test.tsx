import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { ListPageTemplate } from '..';

const TABS = [
  { value: 'configured', label: 'Applications' },
  { value: 'catalog', label: 'App Catalog' },
];

describe('ListPageTemplate', () => {
  it('puts the zones in the order of a list page', () => {
    const { container } = renderWithTheme(
      <ListPageTemplate toolbar={{ summary: '3 agents' }} sidePanel={<p>Summary bar</p>} overlays={<p>Dialog</p>}>
        <p>Cards</p>
      </ListPageTemplate>,
    );
    expect(container.textContent).toBe('3 agentsSummary barCardsDialog');
  });

  it('draws no toolbar for a list whose controls are in the side panel', () => {
    renderWithTheme(
      <ListPageTemplate>
        <p>Cards</p>
      </ListPageTemplate>,
    );
    expect(screen.queryByTestId('page-toolbar')).toBeNull();
    expect(screen.queryByRole('tabpanel')).toBeNull();
  });

  it('makes the body the panel of the selected tab', () => {
    renderWithTheme(
      <ListPageTemplate toolbar={{ tabs: { items: TABS, selectedIndex: 1 } }}>
        <p>Cards</p>
      </ListPageTemplate>,
    );
    expect(screen.getByRole('tabpanel', { name: 'App Catalog' })).toHaveTextContent('Cards');
  });

  it.each([undefined, false, 7] as const)('draws no tab panel when the selected tab is %j', (selectedIndex) => {
    renderWithTheme(
      <ListPageTemplate toolbar={{ tabs: { items: TABS, ...(selectedIndex === undefined ? {} : { selectedIndex }) } }}>
        <p>Cards</p>
      </ListPageTemplate>,
    );
    expect(screen.getByText('Cards')).toBeInTheDocument();
    expect(screen.queryByRole('tabpanel')).toBeNull();
  });
});
