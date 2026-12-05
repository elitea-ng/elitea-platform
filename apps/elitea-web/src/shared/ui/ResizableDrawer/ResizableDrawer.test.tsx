import { fireEvent, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { remToPx, renderWithTheme } from '../lib/testTheme';
import { ResizableDrawer, ResizableDrawerBody, ResizableDrawerHeader } from '.';

describe('ResizableDrawer', () => {
  it('resizable: a separator with its bounds, moved by the arrow keys', () => {
    renderWithTheme(
      <ResizableDrawer open onClose={() => {}} initialWidth={480} minWidth={352} maxWidth={800} aria-label="Wiki chat" data-testid="d">
        <p>body</p>
      </ResizableDrawer>,
    );
    const handle = screen.getByRole('separator', { name: 'Wiki chat' });
    expect(handle).toHaveAttribute('aria-valuenow', '480');
    expect(handle).toHaveAttribute('aria-valuemin', '352');
    expect(handle).toHaveAttribute('aria-valuemax', '800');
    fireEvent.keyDown(handle, { key: 'ArrowLeft' });
    expect(handle).toHaveAttribute('aria-valuenow', '504');
    expect(getComputedStyle(screen.getByTestId('d')).width).toBe('504px');
  });

  it('fixed: the width it is given and no edge to drag', () => {
    renderWithTheme(
      <ResizableDrawer open onClose={() => {}} width="40rem" aria-label="Members" data-testid="d">
        <p>body</p>
      </ResizableDrawer>,
    );
    expect(screen.queryByRole('separator')).toBeNull();
    expect(getComputedStyle(screen.getByTestId('d')).width).toBe(remToPx('40rem'));
  });

  it('modal: a dialog named by its label, closed by Escape without the event', () => {
    const onClose = vi.fn();
    renderWithTheme(
      <ResizableDrawer open onClose={onClose} width="40rem" modal aria-label="User activity">
        <p>body</p>
      </ResizableDrawer>,
    );
    const dialog = screen.getByRole('dialog', { name: 'User activity' });
    fireEvent.keyDown(dialog, { key: 'Escape' });
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(onClose).toHaveBeenCalledWith();
  });

  it('not modal: beside the page, no dialog and no backdrop', () => {
    renderWithTheme(
      <ResizableDrawer open onClose={() => {}} width="40rem" aria-label="Wiki chat">
        <p>body</p>
      </ResizableDrawer>,
    );
    expect(screen.queryByRole('dialog')).toBeNull();
    // No modal root: MUI's Modal renders `role="presentation"` around a backdrop.
    expect(document.querySelector('[role="presentation"]')).toBeNull();
    expect(screen.getByText('body')).toBeVisible();
  });
});

describe('ResizableDrawerHeader', () => {
  it('the title as an h2, the subtitle in the muted role, the actions before Close', () => {
    const onClose = vi.fn();
    renderWithTheme(
      <ResizableDrawerHeader
        title="User activity"
        subtitle="Ann (ID: 7)"
        actions={<button type="button">Refresh</button>}
        onClose={onClose}
        data-testid="h"
      />,
    );
    expect(screen.getByRole('heading', { level: 2, name: 'User activity' })).toBeInTheDocument();
    // A real CSS colour, not a Typography `color` path that writes none.
    expect(getComputedStyle(screen.getByText('Ann (ID: 7)')).color).toBe('var(--el-palette-role-textMuted)');
    const buttons = screen.getAllByRole('button');
    expect(buttons.map((b) => b.getAttribute('aria-label') ?? b.textContent)).toEqual(['Refresh', 'Close']);
    fireEvent.click(screen.getByRole('button', { name: 'Close' }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('pads itself on the scale and draws its rule in the border role', () => {
    renderWithTheme(<ResizableDrawerHeader title="Devices" onClose={() => {}} data-testid="h" />);
    const header = getComputedStyle(screen.getByTestId('h'));
    // jsdom keeps the theme's calc(): steps 1.5, 2 and 3 of the scale (12, 16
    // and 24 px in comfortable density), the legacy node panel's padding.
    const step = (n: number) => `calc(${n} * var(--el-spacing))`;
    expect([header.paddingTop, header.paddingRight, header.paddingBottom, header.paddingLeft]).toEqual([
      step(1.5),
      step(2),
      step(1.5),
      step(3),
    ]);
    expect(header.borderBottomStyle).toBe('solid');
    expect(header.borderBottomColor).toBe('var(--el-palette-role-border)');
  });

  it.each([
    ['null', null],
    ['false', false],
    ['an empty string', ''],
  ])('renders no subtitle line and no actions when a conditional prop gives %s', (_, empty) => {
    renderWithTheme(<ResizableDrawerHeader title="Devices" subtitle={empty} actions={empty} onClose={() => {}} data-testid="h" />);
    const [text, actions] = Array.from(screen.getByTestId('h').children);
    expect(text?.childElementCount).toBe(1);
    expect(actions?.childElementCount).toBe(1);
    expect(screen.getAllByRole('button')).toHaveLength(1);
  });
});

describe('ResizableDrawerBody', () => {
  it('pads on the scale and scrolls only when it overflows', () => {
    renderWithTheme(
      <ResizableDrawerBody data-testid="b">
        <p>rows</p>
      </ResizableDrawerBody>,
    );
    const body = getComputedStyle(screen.getByTestId('b'));
    const step = (n: number) => `calc(${n} * var(--el-spacing))`;
    expect([body.paddingTop, body.paddingRight, body.paddingBottom, body.paddingLeft]).toEqual([
      step(2),
      step(3),
      step(2),
      step(3),
    ]);
    expect(body.overflow).toBe('auto');
    expect(body.minHeight).toBe('0px');
  });
});
