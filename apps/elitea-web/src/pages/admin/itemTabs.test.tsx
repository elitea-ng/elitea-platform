/**
 * Where the tab strip is drawn (issue 4788): under the page's own title when the
 * page claims it with `useItemTabs()`, and above a page that does not.
 */
import { useState, type ReactNode } from 'react';
import { describe, expect, it } from 'vitest';
import { render, screen } from '@testing-library/react';

import { ItemTabsSlotContext, useItemTabs } from './AdminItemTabs';

function Outlet({ page }: { readonly page: ReactNode }) {
  const [claimed, setClaimed] = useState(false);
  const strip = <div data-testid="strip">tabs</div>;
  return (
    <ItemTabsSlotContext value={{ claimed, setClaimed, strip }}>
      {claimed ? null : strip}
      {page}
    </ItemTabsSlotContext>
  );
}

function ClaimingPage() {
  const tabs = useItemTabs();
  return (
    <>
      <h1>Toolkits</h1>
      {tabs}
      <p>content</p>
    </>
  );
}

describe('the tab strip of an item', () => {
  it('is under the title, once, when the page claims it', () => {
    render(<Outlet page={<ClaimingPage />} />);
    const order = [...document.body.querySelectorAll('h1, [data-testid="strip"], p')].map((node) => node.tagName + ':' + node.textContent);
    expect(order).toEqual(['H1:Toolkits', 'DIV:tabs', 'P:content']);
  });

  it('stays above a page that does not claim it', () => {
    render(<Outlet page={<h1>Usage</h1>} />);
    const order = [...document.body.querySelectorAll('h1, [data-testid="strip"]')].map((node) => node.tagName);
    expect(order).toEqual(['DIV', 'H1']);
    expect(screen.getAllByTestId('strip')).toHaveLength(1);
  });
});
