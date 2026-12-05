import { fireEvent, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { remToPx, renderWithTheme } from '../lib/testTheme';
import { ResizableDrawer } from '.';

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
