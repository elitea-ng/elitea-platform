import { render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { ItemTabsSlotContext, useItemTabs } from './AdminItemTabs';

function Page() {
  const tabs = useItemTabs();
  return (
    <div>
      <h1>Title</h1>
      {tabs}
      <p>content</p>
    </div>
  );
}

describe('useItemTabs', () => {
  it('claims the strip and draws it between the title and the content', () => {
    const setClaimed = vi.fn();
    render(
      <ItemTabsSlotContext value={{ claimed: true, setClaimed, strip: <nav>strip</nav> }}>
        <Page />
      </ItemTabsSlotContext>,
    );
    expect(setClaimed).toHaveBeenCalledWith(true);
    const order = [...document.body.querySelectorAll('h1, nav, p')].map((node) => node.tagName);
    expect(order).toEqual(['H1', 'NAV', 'P']);
  });

  it('draws nothing of its own until the outlet has been told, and releases the claim on leaving', () => {
    const setClaimed = vi.fn();
    const view = render(
      <ItemTabsSlotContext value={{ claimed: false, setClaimed, strip: <nav>strip</nav> }}>
        <Page />
      </ItemTabsSlotContext>,
    );
    expect(screen.queryByText('strip')).not.toBeInTheDocument();
    view.unmount();
    expect(setClaimed).toHaveBeenLastCalledWith(false);
  });

  it('is nothing on a page that has no strip', () => {
    render(<Page />);
    expect(screen.getByText('content')).toBeInTheDocument();
    expect(document.querySelector('nav')).toBeNull();
  });
});
