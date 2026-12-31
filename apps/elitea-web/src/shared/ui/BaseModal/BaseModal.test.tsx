import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '../lib/testTheme';
import { BaseModal } from '.';

// MUI's `Dialog` renders through a portal to `document.body`. RTL's
// `render()` defaults `baseElement` to `document.body`, so the bound
// queries below (`getByRole`, `queryByText`, …) already see portaled
// content — no custom DOM traversal needed.

describe('BaseModal', () => {
  it('renders nothing to the DOM when closed', () => {
    const { queryByText } = renderWithTheme(
      <BaseModal
        open={false}
        title="Hidden"
        content="content"
      />,
    );
    expect(queryByText('Hidden')).not.toBeInTheDocument();
  });

  it('the close button has the narrow side padding of an icon, so it stays a circle', () => {
    const { getByRole } = renderWithTheme(<BaseModal open title="T" content="c" onClose={vi.fn()} />);
    const close = getComputedStyle(getByRole('button', { name: 'Close' }));
    expect(close.paddingLeft).toMatch(/^calc\(0\.5 \* var\(--el-spacing\b/);
    expect(close.paddingRight).toBe(close.paddingLeft);
  });

  it('gives the content a tab stop and a name only when it scrolls', () => {
    const heights = vi.spyOn(HTMLElement.prototype, 'scrollHeight', 'get');
    const client = vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get');
    try {
      heights.mockReturnValue(100);
      client.mockReturnValue(100);
      const fits = renderWithTheme(<BaseModal open title="Fits" content="short" />);
      expect(fits.queryByRole('region', { name: 'Fits' })).not.toBeInTheDocument();
      fits.unmount();

      heights.mockReturnValue(900);
      const scrolls = renderWithTheme(<BaseModal open title="Long" content="tall" />);
      const region = scrolls.getByRole('region', { name: 'Long' });
      expect(region).toHaveAttribute('tabindex', '0');
    } finally {
      heights.mockRestore();
      client.mockRestore();
    }
  });

  it('draws the focus ring of the scrolling content inside it, where the paper cannot clip it', () => {
    const heights = vi.spyOn(HTMLElement.prototype, 'scrollHeight', 'get').mockReturnValue(900);
    const client = vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(100);
    try {
      const view = renderWithTheme(<BaseModal open title="Long" content="tall" />);
      const region = view.getByRole('region', { name: 'Long' });
      const offsets = Array.from(document.styleSheets)
        .flatMap((sheet) => Array.from(sheet.cssRules))
        .filter((rule): rule is CSSStyleRule => rule instanceof CSSStyleRule && /^\.[\w-]+:focus-visible$/.test(rule.selectorText))
        .filter((rule) => region.matches(rule.selectorText.replace(/:focus-visible$/, '')))
        .map((rule) => rule.style.getPropertyValue('outline-offset'))
        .filter((offset) => offset !== '');
      expect(offsets).toContain('-2px');
    } finally {
      heights.mockRestore();
      client.mockRestore();
    }
  });

  it('gives the tab stop when an open dialog swaps in content that scrolls', async () => {
    const heights = vi.spyOn(HTMLElement.prototype, 'scrollHeight', 'get');
    const client = vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get');
    try {
      heights.mockReturnValue(100);
      client.mockReturnValue(100);
      const view = renderWithTheme(<BaseModal open title="Restore" content={<p key="preview">preview</p>} />);
      expect(view.queryByRole('region', { name: 'Restore' })).not.toBeInTheDocument();

      heights.mockReturnValue(900);
      view.rerender(<BaseModal open title="Restore" content={<ul key="result"><li>result</li></ul>} />);
      expect(await view.findByRole('region', { name: 'Restore' })).toHaveAttribute('tabindex', '0');
    } finally {
      heights.mockRestore();
      client.mockRestore();
    }
  });

  it('a wide complex modal is wider than the default one (#2097)', () => {
    const widthOf = (wide: boolean): number => {
      const { getByRole, unmount } = renderWithTheme(
        <BaseModal
          open
          title="T"
          content="c"
          fullscreen={wide ? 'wide' : false}
        />,
      );
      const width = Number.parseFloat(getComputedStyle(getByRole('dialog')).width);
      unmount();
      return width;
    };
    expect(widthOf(true)).toBeGreaterThan(widthOf(false));
  });

  it('a medium modal is between the default one and the wide one', () => {
    const widthOf = (fullscreen: false | 'medium' | 'wide'): number => {
      const { unmount } = renderWithTheme(<BaseModal open title="Releases" fullscreen={fullscreen} content="x" onClose={vi.fn()} />);
      const paper = screen.getByRole('dialog', { name: 'Releases' });
      const width = Number.parseFloat(getComputedStyle(paper).width);
      unmount();
      return width;
    };
    expect(widthOf('medium')).toBeGreaterThan(widthOf(false));
    expect(widthOf('medium')).toBeLessThan(widthOf('wide'));
  });

  it('the full size has no action bar, so its content keeps the space under it', () => {
    renderWithTheme(<BaseModal open title="Instructions" fullscreen content="text" onClose={vi.fn()} onConfirm={vi.fn()} />);
    expect(screen.queryByRole('button', { name: 'Confirm' })).toBeNull();
    expect(getComputedStyle(screen.getByText('text')).paddingBottom).toBe('calc(3 * var(--el-spacing))');
  });

  it('tells the caller when it has opened, and names the text that describes it', async () => {
    const onOpened = vi.fn();
    renderWithTheme(
      <BaseModal
        open
        title="Rename"
        header={{ describedBy: 'why', onOpened }}
        content={<p id="why">The link stays the same.</p>}
        onClose={vi.fn()}
      />,
    );
    expect(screen.getByRole('dialog', { name: 'Rename' })).toHaveAccessibleDescription('The link stays the same.');
    await waitFor(() => expect(onOpened).toHaveBeenCalledTimes(1));
  });

  it('renders the title and content when open', () => {
    const { getByText } = renderWithTheme(
      <BaseModal
        open
        title="Delete agent"
        content="Are you sure?"
      />,
    );
    expect(getByText('Delete agent')).toBeInTheDocument();
    expect(getByText('Are you sure?')).toBeInTheDocument();
  });

  it('names its h2 heading and the dialog by the title alone, not "title Close"', () => {
    const { getByRole } = renderWithTheme(
      <BaseModal
        open
        title="Delete node?"
        content="c"
        onClose={() => {}}
      />,
    );
    expect(getByRole('heading', { level: 2, name: 'Delete node?' })).toBeInTheDocument();
    expect(getByRole('dialog', { name: 'Delete node?' })).toBeInTheDocument();
  });

  it('wraps a string title with a long unbroken token instead of letting it run past the paper', () => {
    const { getByRole } = renderWithTheme(
      <BaseModal
        open
        title="Allow /Users/me/a-very-long-folder-name-without-any-break-at-all?"
        content="c"
      />,
    );
    expect(getByRole('heading', { level: 2 })).toHaveStyle({ overflowWrap: 'anywhere' });
  });

  it('renders a node title as-is (bypassing the Typography wrapper)', () => {
    const { getByTestId } = renderWithTheme(
      <BaseModal
        open
        title={<span data-testid="custom-title">Custom</span>}
        content="content"
      />,
    );
    expect(getByTestId('custom-title')).toBeInTheDocument();
  });

  it('renders Cancel + Confirm by default when both onClose and onConfirm are given', () => {
    const { getByRole } = renderWithTheme(
      <BaseModal
        open
        title="t"
        content="c"
        onClose={() => {}}
        onConfirm={() => {}}
      />,
    );
    expect(getByRole('button', { name: 'Cancel' })).toBeInTheDocument();
    expect(getByRole('button', { name: 'Confirm' })).toBeInTheDocument();
  });

  it('omits the action bar entirely when there is no onConfirm and no actions override', () => {
    const { queryByRole } = renderWithTheme(
      <BaseModal
        open
        title="t"
        content="c"
        onClose={() => {}}
      />,
    );
    expect(queryByRole('button', { name: 'Cancel' })).not.toBeInTheDocument();
    expect(queryByRole('button', { name: 'Confirm' })).not.toBeInTheDocument();
  });

  it('calls onClose when the close button is clicked', async () => {
    const user = userEvent.setup();
    const onClose = vi.fn();
    const { getByTestId } = renderWithTheme(
      <BaseModal
        open
        title="t"
        content="c"
        onClose={onClose}
        header={{ closeButtonDataTestId: 'close-btn' }}
      />,
    );
    await user.click(getByTestId('close-btn'));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('calls onClose on Escape exactly once (not double-fired by Dialog + a manual handler)', async () => {
    const user = userEvent.setup();
    const onClose = vi.fn();
    renderWithTheme(
      <BaseModal
        open
        title="t"
        content="c"
        onClose={onClose}
      />,
    );
    await user.keyboard('{Escape}');
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('calls onConfirm when Confirm is clicked, and disables it while confirming', async () => {
    const user = userEvent.setup();
    const onConfirm = vi.fn();
    const { getByRole, rerender } = renderWithTheme(
      <BaseModal
        open
        title="t"
        content="c"
        onClose={() => {}}
        onConfirm={onConfirm}
      />,
    );
    await user.click(getByRole('button', { name: 'Confirm' }));
    expect(onConfirm).toHaveBeenCalledTimes(1);

    rerender(
      <BaseModal
        open
        title="t"
        content="c"
        onClose={() => {}}
        onConfirm={onConfirm}
        actions={{ confirming: true }}
      />,
    );
    expect(getByRole('button', { name: 'Confirm' })).toBeDisabled();
  });

  it('activates Confirm on Enter when focused (keyboard path)', async () => {
    const user = userEvent.setup();
    const onConfirm = vi.fn();
    const { getByRole } = renderWithTheme(
      <BaseModal
        open
        title="t"
        content="c"
        onClose={() => {}}
        onConfirm={onConfirm}
      />,
    );
    getByRole('button', { name: 'Confirm' }).focus();
    await user.keyboard('{Enter}');
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  it('uses the supplied confirm/cancel button text', () => {
    const { getByRole } = renderWithTheme(
      <BaseModal
        open
        title="t"
        content="c"
        onClose={() => {}}
        onConfirm={() => {}}
        actions={{ confirmText: 'Delete', cancelText: 'Keep' }}
      />,
    );
    expect(getByRole('button', { name: 'Delete' })).toBeInTheDocument();
    expect(getByRole('button', { name: 'Keep' })).toBeInTheDocument();
  });

  it('renders a fully custom actions node instead of Cancel/Confirm', () => {
    const { getByTestId, queryByRole } = renderWithTheme(
      <BaseModal
        open
        title="t"
        content="c"
        actions={{ node: <span data-testid="custom-actions">custom</span> }}
      />,
    );
    expect(getByTestId('custom-actions')).toBeInTheDocument();
    expect(queryByRole('button', { name: 'Confirm' })).not.toBeInTheDocument();
  });

  it('suppresses the action bar in fullscreen complex variant even with onConfirm', () => {
    const { queryByRole } = renderWithTheme(
      <BaseModal
        open
        title="t"
        content="c"
        onClose={() => {}}
        onConfirm={() => {}}
        variant="complex"
        fullscreen
      />,
    );
    expect(queryByRole('button', { name: 'Confirm' })).not.toBeInTheDocument();
  });

  it('renders the footer node outside the content area when supplied', () => {
    const { getByTestId } = renderWithTheme(
      <BaseModal
        open
        title="t"
        content="c"
        footer={<div data-testid="modal-footer">footer</div>}
      />,
    );
    expect(getByTestId('modal-footer')).toBeInTheDocument();
  });

  it('forwards data-testid to the dialog root', () => {
    const { getByTestId } = renderWithTheme(
      <BaseModal
        open
        title="t"
        content="c"
        data-testid="my-modal"
      />,
    );
    expect(getByTestId('my-modal')).toBeInTheDocument();
  });

  it('names each dialog by its own title when two are open', () => {
    const { getAllByRole } = renderWithTheme(
      <>
        <BaseModal open title="First title" content="a" />
        <BaseModal open title="Second title" content="b" />
      </>,
    );
    const names = getAllByRole('dialog', { hidden: true }).map((dialog) => {
      const id = dialog.getAttribute('aria-labelledby') ?? '';
      return document.getElementById(id)?.textContent;
    });
    expect(names).toEqual(['First title', 'Second title']);
  });

  it('shows the confirm of a destructive action in its own colour, not the brand colour', () => {
    const fillOf = (alarm: boolean): string => {
      const { getByRole, unmount } = renderWithTheme(
        <BaseModal open title="T" content="c" onConfirm={vi.fn()} actions={{ alarm, confirmText: 'Go' }} />,
      );
      const fill = getComputedStyle(getByRole('button', { name: 'Go' })).backgroundColor;
      unmount();
      return fill;
    };
    expect(fillOf(true)).not.toBe(fillOf(false));
  });
});
