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
    // The edge has its own name, not the panel's.
    expect(screen.getByRole('region', { name: 'Wiki chat' })).toBe(screen.getByTestId('d'));
    const handle = screen.getByRole('separator', { name: 'Resize Wiki chat' });
    expect(handle).toHaveAttribute('aria-valuenow', '480');
    expect(handle).toHaveAttribute('aria-valuemin', '352');
    expect(handle).toHaveAttribute('aria-valuemax', '800');
    fireEvent.keyDown(handle, { key: 'ArrowLeft' });
    expect(handle).toHaveAttribute('aria-valuenow', '504');
    expect(getComputedStyle(screen.getByTestId('d')).width).toBe('504px');
  });

  it('resizable: reports the width the user leaves it at', () => {
    const onWidthChange = vi.fn();
    renderWithTheme(
      <ResizableDrawer open onClose={() => {}} initialWidth={480} minWidth={352} maxWidth={800} onWidthChange={onWidthChange} aria-label="Chat">
        <p>body</p>
      </ResizableDrawer>,
    );
    expect(onWidthChange).toHaveBeenLastCalledWith(480);
    fireEvent.keyDown(screen.getByRole('separator', { name: 'Resize Chat' }), { key: 'ArrowRight' });
    expect(onWidthChange).toHaveBeenLastCalledWith(456);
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

  it('fixed by default: a width still undefined and no bounds is not the resizable form', () => {
    // A computed width that is undefined at runtime, though the type asks for one.
    const width = undefined as unknown as string;
    renderWithTheme(
      <ResizableDrawer open onClose={() => {}} width={width} aria-label="Members" data-testid="d">
        <p>body</p>
      </ResizableDrawer>,
    );
    expect(screen.queryByRole('separator')).toBeNull();
    expect(screen.getByTestId('d').style.width).not.toContain('NaN');
  });

  it('modal: a dialog named by its label, closed by Escape with the reason and not the event', () => {
    const onClose = vi.fn();
    renderWithTheme(
      <ResizableDrawer open onClose={onClose} width="40rem" modal aria-label="User activity">
        <p>body</p>
      </ResizableDrawer>,
    );
    const dialog = screen.getByRole('dialog', { name: 'User activity' });
    expect(dialog).not.toHaveAttribute('role', 'region');
    fireEvent.keyDown(dialog, { key: 'Escape' });
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(onClose).toHaveBeenCalledWith('escapeKeyDown');
  });

  it('modal: a backdrop click closes with its own reason, so a screen can ignore it', () => {
    const onClose = vi.fn();
    renderWithTheme(
      <ResizableDrawer open onClose={onClose} width="40rem" modal aria-label="User activity">
        <p>body</p>
      </ResizableDrawer>,
    );
    // MUI's Modal root is `role="presentation"`; its first child is the backdrop, hidden from the tree.
    const backdrop = screen.getByRole('presentation', { hidden: true }).firstElementChild;
    expect(backdrop).toHaveAttribute('aria-hidden', 'true');
    fireEvent.click(backdrop as Element);
    expect(onClose).toHaveBeenCalledWith('backdropClick');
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
