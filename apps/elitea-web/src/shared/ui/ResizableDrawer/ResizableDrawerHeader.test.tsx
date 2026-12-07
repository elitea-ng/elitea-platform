import { fireEvent, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '../lib/testTheme';
import { ResizableDrawerBody, ResizableDrawerHeader } from '.';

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
    // Not the click event: the drawer's `onClose` reads its first parameter as a reason.
    expect(onClose).toHaveBeenCalledWith();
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
    // The containing block of visually hidden text inside, so the paper gets no second scrollbar.
    expect(body.position).toBe('relative');
  });
});
