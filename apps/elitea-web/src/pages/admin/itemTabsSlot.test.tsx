/**
 * Where the tab strip is drawn (issue 4788): under the page's own title when the
 * page draws the slot, and a page that does not draw it is left to the outlet.
 */
import { useState, type ReactNode } from 'react';
import { describe, expect, it } from 'vitest';
import { render, screen } from '@testing-library/react';

import { ItemTabsSlot, ItemTabsSlotProvider } from './itemTabsSlot';

function Outlet({ page }: { readonly page: ReactNode }) {
  const [claimed, setClaimed] = useState(false);
  const strip = <div data-testid="strip">tabs</div>;
  return (
    <ItemTabsSlotProvider value={{ strip, claim: setClaimed }}>
      {claimed ? null : strip}
      {page}
    </ItemTabsSlotProvider>
  );
}

describe('the tab strip of an item', () => {
  it('is under the title, once, when the page draws the slot', () => {
    render(
      <Outlet
        page={
          <>
            <h1>Toolkits</h1>
            <ItemTabsSlot />
            <p>content</p>
          </>
        }
      />,
    );
    const order = [...document.body.querySelectorAll('h1, [data-testid="strip"], p')].map((node) => node.tagName + ':' + node.textContent);
    expect(order).toEqual(['H1:Toolkits', 'DIV:tabs', 'P:content']);
  });

  it('stays above a page that does not draw the slot', () => {
    render(<Outlet page={<h1>Usage</h1>} />);
    const order = [...document.body.querySelectorAll('h1, [data-testid="strip"]')].map((node) => node.tagName);
    expect(order).toEqual(['DIV', 'H1']);
    expect(screen.getAllByTestId('strip')).toHaveLength(1);
  });
});
